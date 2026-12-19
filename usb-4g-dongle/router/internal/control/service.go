package control

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"regexp"
	"strings"
	"sync"
	"time"

	"homelab/ufi-router/internal/platform"
)

type ObservationSource interface {
	Collect(context.Context) platform.Snapshot
}
type HostServices interface {
	ReadLogs(context.Context) ([]byte, error)
	ScheduleReboot(context.Context) error
}
type ServiceOptions struct {
	Backend   Backend
	Runner    Commander
	Source    ObservationSource
	Manager   *Manager
	Now       func() time.Time
	Services  HostServices
	Allowance *AllowanceTracker
	Probe     func(context.Context, platform.Snapshot) ConnectionReport
	Telnyx    TravelProvider
}
type Service struct {
	options               ServiceOptions
	mu                    sync.RWMutex
	snapshot              platform.Snapshot
	history               []MetricPoint
	operations            []Operation
	busy, closed, started bool
	ctx                   context.Context
	cancel                context.CancelFunc
	wg                    sync.WaitGroup
	connectionOp          Operation
	connectionReport      *ConnectionReport
	alertWake             chan struct{}
}

var ErrInvalidAction = errors.New("invalid_action")

func ValidateAction(a Action) error {
	if (a.Kind != "alert_settings" && a.Alert != nil) || (a.Kind != "connection_explain" && a.CheckID != "") {
		return ErrInvalidAction
	}
	switch a.Kind {
	case "alert_settings":
		if a.Alert == nil || a.Alert.Validate() != nil || a.Config != nil || a.TransactionID != "" {
			return ErrInvalidAction
		}
	case "connection_explain":
		if !validID.MatchString(a.CheckID) || a.Config != nil || a.TransactionID != "" {
			return ErrInvalidAction
		}
	case "settings":
		if a.Config == nil || a.TransactionID != "" || a.Config.Validate() != nil {
			return ErrInvalidAction
		}
	case "confirm", "rollback":
		if a.Config != nil || !validID.MatchString(a.TransactionID) {
			return ErrInvalidAction
		}
	case "cellular_connect", "cellular_disconnect", "cellular_balance", "connection_check", "reboot":
		if a.Config != nil || a.TransactionID != "" {
			return ErrInvalidAction
		}
	default:
		return ErrInvalidAction
	}
	return nil
}

func NewService(options ServiceOptions) *Service {
	if options.Services == nil {
		options.Services = platform.NewHostServices("/", options.Runner)
	}
	if options.Now == nil {
		options.Now = time.Now
	}
	if options.Probe == nil {
		options.Probe = CheckConnection
	}
	s := &Service{options: options, history: []MetricPoint{}, operations: []Operation{}, snapshot: platform.Snapshot{Unavailable: map[string]string{"status": "starting"}}}
	if options.Allowance != nil {
		s.alertWake = make(chan struct{}, 1)
	}
	return s
}

func (s *Service) Start(parent context.Context) error {
	s.mu.Lock()
	if s.started {
		s.mu.Unlock()
		return errors.New("service_already_started")
	}
	s.started = true
	s.ctx, s.cancel = context.WithCancel(parent)
	s.mu.Unlock()
	_, recovery := s.options.Manager.Recover(s.ctx)
	s.sample()
	if s.alertWake != nil {
		s.wg.Add(1)
		go s.deliverAlerts()
	}
	s.wg.Add(2)
	go func() {
		defer s.wg.Done()
		ticker := time.NewTicker(3 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-s.ctx.Done():
				return
			case <-ticker.C:
				s.sample()
			}
		}
	}()
	go func() {
		defer s.wg.Done()
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-s.ctx.Done():
				return
			case <-ticker.C:
				s.options.Manager.CheckTimeout(s.ctx)
			}
		}
	}()
	return recovery
}

func (s *Service) Close() {
	s.mu.Lock()
	s.closed = true
	if s.cancel != nil {
		s.cancel()
	}
	s.mu.Unlock()
	s.wg.Wait()
}

func (s *Service) sample() {
	ctx, cancel := context.WithTimeout(s.ctx, 3*time.Second)
	defer cancel()
	snapshot := s.options.Source.Collect(ctx)
	point := MetricPoint{CPUBusyPercent: snapshot.CPU.BusyPercent}
	if snapshot.UptimeSeconds != nil {
		point.UptimeSeconds = *snapshot.UptimeSeconds
	}
	if snapshot.Memory != nil {
		point.MemoryAvailableBytes = snapshot.Memory.AvailableBytes
	}
	if snapshot.Traffic.WiFi != nil {
		point.WiFiRXBytes = snapshot.Traffic.WiFi.RXBytes
		point.WiFiTXBytes = snapshot.Traffic.WiFi.TXBytes
	}
	s.mu.Lock()
	s.snapshot = snapshot
	s.history = append(s.history, point)
	if len(s.history) > 120 {
		s.history = append([]MetricPoint(nil), s.history[len(s.history)-120:]...)
	}
	s.mu.Unlock()
	s.maybeAllowanceCheck()
	s.wakeAlerts()
}

func (s *Service) Status(context.Context) (RouterStatus, error) {
	s.mu.RLock()
	now := s.options.Now()
	snapshot := s.snapshot.WithAge(now)
	history := append([]MetricPoint(nil), s.history...)
	operations := append([]Operation(nil), s.operations...)
	busy := s.busy
	var report *ConnectionReport
	if s.connectionReport != nil {
		copy := *s.connectionReport
		report = &copy
		// Preserve the live snapshot contract. Historical observations from a
		// previous uplink or an old sample stay in the dated connection report.
		age := now.Sub(report.HTTPS.At)
		cell := &snapshot.Cellular
		if report.ClockSynced && snapshot.ClockSynced && !snapshot.Stale && report.Uplink == "cellular" && snapshot.WiFi.Mode == "AP" && cell.DataConnected != nil && *cell.DataConnected && age >= 0 && age <= time.Minute {
			switch report.HTTPS.State {
			case "pass":
				cell.Internet = "verified"
			case "fail":
				cell.Internet = "failed"
			}
		}
	}
	var task string
	if s.connectionOp.ID != "" {
		operations = append(operations, s.connectionOp)
		if s.connectionOp.State == "running" || s.connectionOp.State == "queued" {
			task = s.connectionOp.Kind
		}
	}
	s.mu.RUnlock()
	status := RouterStatus{ConnectionCheck: report, ConnectionTask: task, TelnyxAvailable: s.hasTelnyx(), Snapshot: snapshot, History: history, Operations: operations, SettingsChange: s.options.Manager.Status(), Busy: busy}
	if s.options.Allowance != nil {
		allowance := s.options.Allowance.Status()
		status.Allowance = &allowance
		alert := s.options.Allowance.AlertStatus(status.TelnyxAvailable)
		if snapshot.Stale || !snapshot.ClockSynced {
			alert.Low = false
		}
		status.AllowanceAlert = &alert
	}
	return status, nil
}

func (s *Service) Settings(ctx context.Context) (Config, error) {
	s.mu.RLock()
	busy := s.busy
	s.mu.RUnlock()
	if busy {
		return Config{}, ErrBusy
	}
	m := s.options.Manager
	m.mu.Lock()
	defer m.mu.Unlock()
	cp, err := s.options.Backend.Snapshot(ctx)
	if err != nil {
		return Config{}, errors.New("settings_unavailable")
	}
	return cp.Config.Public(), nil
}

func pendingState(state string) bool {
	return state == "applying" || state == "pending_restart" || state == "restart_restoring" || state == "pending_confirmation" || state == "rolling_back" || state == "recovery_failed"
}

func (s *Service) Submit(_ context.Context, a Action) (Operation, error) {
	return s.submit(a, false)
}
func (s *Service) submit(a Action, automatic bool) (Operation, error) {
	if ValidateAction(a) != nil {
		return Operation{}, ErrInvalidAction
	}
	if a.Kind == "connection_check" || a.Kind == "connection_explain" {
		return s.submitConnection(a)
	}
	if a.Alert != nil {
		copy := *a.Alert
		a.Alert = &copy
	}
	if a.Config != nil {
		copy := *a.Config
		a.Config = &copy
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || !s.started {
		return Operation{}, errors.New("service_unavailable")
	}
	if s.busy {
		return Operation{}, ErrBusy
	}
	if a.Kind != "confirm" && a.Kind != "rollback" {
		stagedRestart := a.Kind == "reboot" && s.options.Manager.Status().State == "pending_restart"
		if pendingState(s.options.Manager.Status().State) && !stagedRestart {
			return Operation{}, ErrRecoveryRequired
		}
		if checkpoint, err := s.options.Manager.store.Load(); err != nil || checkpoint != nil && !stagedRestart {
			return Operation{}, ErrRecoveryRequired
		}
	}
	op, err := newOperation(a.Kind)
	if err != nil {
		return Operation{}, err
	}
	if automatic {
		snapshot := s.snapshot.WithAge(s.options.Now())
		readyState := snapshot.Cellular.State == "registered" || snapshot.Cellular.State == "connected"
		registered := snapshot.Cellular.Registration == "home" || snapshot.Cellular.Registration == "roaming"
		if s.options.Allowance == nil || snapshot.Stale || !readyState || !registered || !s.options.Allowance.reserve(s.options.Now(), snapshot.ClockSynced) {
			return Operation{}, errors.New("allowance_not_due")
		}
	}
	// Only the latest balance result needs raw reply storage. The tracker keeps
	// latest text separately and numeric history stays compact on the local RPC.
	if a.Kind == "cellular_balance" && s.options.Allowance != nil {
		for i := range s.operations {
			if s.operations[i].Kind == "cellular_balance" {
				s.operations[i].Result = ""
			}
		}
	}
	s.busy = true
	s.operations = append(s.operations, op)
	if len(s.operations) > 32 {
		s.operations = append([]Operation(nil), s.operations[len(s.operations)-32:]...)
	}
	s.wg.Add(1)
	go s.execute(op, a)
	return op, nil
}

func newOperation(kind string) (Operation, error) {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return Operation{}, errors.New("operation_unavailable")
	}
	return Operation{ID: hex.EncodeToString(id[:]), Kind: kind, State: "queued"}, nil
}

func (s *Service) update(op Operation, finished bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if finished {
		s.busy = false
	}
	for i := range s.operations {
		if s.operations[i].ID == op.ID {
			s.operations[i] = op
			return
		}
	}
}

func (s *Service) execute(op Operation, a Action) {
	defer s.wg.Done()
	op.State = "running"
	s.update(op, false)
	timeout := 60 * time.Second
	if a.Kind == "cellular_balance" {
		timeout = 150 * time.Second
	}
	ctx, cancel := context.WithTimeout(s.ctx, timeout)
	defer cancel()
	var err error
	switch a.Kind {
	case "settings", "confirm", "rollback":
		var outcome Outcome
		switch a.Kind {
		case "settings":
			outcome, err = s.options.Manager.Propose(ctx, *a.Config, op.ID)
		case "confirm":
			outcome, err = s.options.Manager.Confirm(ctx, a.TransactionID)
		case "rollback":
			outcome, err = s.options.Manager.Cancel(ctx, a.TransactionID)
		}
		op.Result = outcome.State
		if err != nil {
			op.ErrorCode = outcome.ErrorCode
			if op.ErrorCode == "" {
				op.ErrorCode = "settings_change_rejected"
			}
		}
	case "cellular_connect", "cellular_disconnect":
		want := a.Kind == "cellular_connect"
		err = s.dataConnection(ctx, want)
		if err != nil {
			op.ErrorCode = "cellular_control_failed"
		} else if want {
			op.Result = "data_connected"
		} else {
			op.Result = "data_disconnected"
		}
	case "cellular_balance":
		op.Result, err = s.cellularBalance(ctx)
		if err != nil {
			op.ErrorCode = "cellular_balance_failed"
			if errors.Is(err, errAllowanceBusy) {
				op.ErrorCode = "cellular_balance_busy"
			}
		}
		if tracker := s.options.Allowance; tracker != nil {
			s.mu.RLock()
			snapshot := s.snapshot.WithAge(s.options.Now())
			s.mu.RUnlock()
			tracker.record(s.options.Now(), snapshot.ClockSynced && !snapshot.Stale, op.Result, op.ErrorCode)
			s.wakeAlerts()
		}
	case "alert_settings":
		if s.options.Allowance == nil {
			err = errors.New("allowance_history_unavailable")
		} else {
			err = s.options.Allowance.ConfigureAlert(*a.Alert, s.hasTelnyx())
		}
		if err != nil {
			op.ErrorCode = err.Error()
		} else {
			op.Result = "alert_settings_saved"
		}
	case "reboot":
		err = s.options.Services.ScheduleReboot(ctx)
		if err != nil {
			op.ErrorCode = "reboot_schedule_failed"
		} else {
			op.Result = "reboot_scheduled"
		}
	}
	if err != nil {
		op.State = "failed"
	} else {
		op.State = "completed"
	}
	s.update(op, true)
}

func (s *Service) activeCell(ctx context.Context) (bool, error) {
	data, err := s.options.Runner.Run(ctx, "/usr/bin/nmcli", "-t", "-f", "NAME", "connection", "show", "--active")
	if err != nil {
		return false, errors.New("controller_unavailable")
	}
	for _, line := range strings.Split(string(data), "\n") {
		if line == cellID {
			return true, nil
		}
	}
	return false, nil
}

func (s *Service) dataConnection(ctx context.Context, want bool) error {
	if err := PersistCellularAutoconnect(ctx, s.options.Runner, want); err != nil {
		return err
	}
	active, err := s.activeCell(ctx)
	if err != nil {
		return err
	}
	if active == want {
		return nil
	}
	op := "down"
	if want {
		op = "up"
	}
	if _, err = s.options.Runner.Run(ctx, "/usr/bin/nmcli", "-w", "25", "connection", op, cellID); err != nil {
		return errors.New("cellular_control_failed")
	}
	active, err = s.activeCell(ctx)
	if err != nil || active != want {
		return errors.New("cellular_readback_mismatch")
	}
	return nil
}

var sensitiveLogLine = regexp.MustCompile(`(?i)\b(password|passwd|psk|secret|authorization|token|pin|puk|imei|imsi|iccid|equipment-identifier|device-identifier|own-numbers)\b`)

func (s *Service) Logs(ctx context.Context) (LogReport, error) {
	s.mu.RLock()
	busy := s.busy
	s.mu.RUnlock()
	if busy {
		return LogReport{}, ErrBusy
	}
	m := s.options.Manager
	m.mu.Lock()
	defer m.mu.Unlock()
	cp, err := s.options.Backend.Snapshot(ctx)
	if err != nil {
		return LogReport{}, errors.New("logs_unavailable")
	}
	data, err := s.options.Services.ReadLogs(ctx)
	truncated := errors.Is(err, platform.ErrOutputTruncated)
	if err != nil && !truncated {
		return LogReport{}, errors.New("logs_unavailable")
	}
	secrets := []string{cp.Config.WiFi.Password, cp.Config.WiFiClient.Password, cp.Config.Cellular.Password}
	if p := m.pending; p != nil {
		secrets = append(secrets, p.Before.Config.WiFi.Password, p.Before.Config.WiFiClient.Password, p.Before.Config.Cellular.Password, p.Desired.WiFi.Password, p.Desired.WiFiClient.Password, p.Desired.Cellular.Password)
	}
	var output strings.Builder
	for _, line := range strings.Split(string(data), "\n") {
		hide := sensitiveLogLine.MatchString(line)
		for _, secret := range secrets {
			if secret != "" && strings.Contains(line, secret) {
				hide = true
			}
		}
		if hide {
			line = "[credential or identity detail hidden]"
		}
		if output.Len()+len(line)+1 > 16384 {
			truncated = true
			break
		}
		output.WriteString(line)
		output.WriteByte('\n')
	}
	return LogReport{Text: output.String(), Truncated: truncated}, nil
}

func (s *Service) maybeAllowanceCheck() {
	if s.options.Allowance != nil {
		_, _ = s.submit(Action{Kind: "cellular_balance"}, true)
	}
}
