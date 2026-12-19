package control

import (
	"context"
	"errors"
	"homelab/ufi-router/internal/platform"
	"time"
)

type TravelProvider interface {
	Available() bool
	Explain(context.Context, ConnectionReport) (string, error)
	SendSMS(context.Context, string, string, string) error
}

var ErrCheckChanged = errors.New("connection_check_changed")
var ErrTelnyxUnavailable = errors.New("telnyx_unavailable")

func (s *Service) hasTelnyx() bool { return s.options.Telnyx != nil && s.options.Telnyx.Available() }

// Connection observations have their own single worker. A slow cloud response
// cannot hold the modem/settings queue, and polling status never starts a probe.
func (s *Service) submitConnection(a Action) (Operation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || !s.started {
		return Operation{}, errors.New("service_unavailable")
	}
	if s.connectionOp.State == "queued" || s.connectionOp.State == "running" {
		return Operation{}, ErrBusy
	}
	var report ConnectionReport
	if a.Kind == "connection_explain" {
		if s.connectionReport == nil || s.connectionReport.ID != a.CheckID {
			return Operation{}, ErrCheckChanged
		}
		if !s.hasTelnyx() {
			return Operation{}, ErrTelnyxUnavailable
		}
		report = *s.connectionReport
	}
	op, err := newOperation(a.Kind)
	if err != nil {
		return Operation{}, err
	}
	if a.Kind == "connection_explain" && report.Explanation != "" {
		op.State = "completed"
		s.connectionOp = op
		return op, nil
	}
	s.connectionOp = op
	snap := s.snapshot.WithAge(s.options.Now())
	s.wg.Add(1)
	go s.runConnection(op, snap, report)
	return op, nil
}
func (s *Service) runConnection(op Operation, snap platform.Snapshot, report ConnectionReport) {
	defer s.wg.Done()
	s.mu.Lock()
	s.connectionOp.State = "running"
	s.mu.Unlock()
	ctx, cancel := context.WithTimeout(s.ctx, 35*time.Second)
	defer cancel()
	op.State = "completed"
	if op.Kind == "connection_check" {
		report = s.options.Probe(ctx, snap)
		report.ID = op.ID
	} else {
		explanation, err := s.options.Telnyx.Explain(ctx, report)
		report.ExplainError = ""
		if err != nil {
			op.State = "failed"
			op.ErrorCode = "connection_explain_failed"
			report.ExplainError = op.ErrorCode
		} else {
			report.Explanation = explanation
		}
	}
	s.mu.Lock()
	s.connectionReport = &report
	s.connectionOp = op
	s.mu.Unlock()
}

func (s *Service) wakeAlerts() {
	if s.alertWake == nil {
		return
	}
	select {
	case s.alertWake <- struct{}{}:
	default:
	}
}
func (s *Service) deliverAlerts() {
	defer s.wg.Done()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-s.alertWake:
			now := s.options.Now()
			s.mu.RLock()
			snap := s.snapshot.WithAge(now)
			s.mu.RUnlock()
			if snap.Stale || !snap.ClockSynced {
				continue
			}
			var send func(context.Context, string, string, string) error
			if s.hasTelnyx() {
				send = s.options.Telnyx.SendSMS
			}
			ctx, cancel := context.WithTimeout(s.ctx, 18*time.Second)
			s.options.Allowance.DispatchAlert(ctx, now, send)
			cancel()
		}
	}
}
