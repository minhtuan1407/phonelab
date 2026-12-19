package control

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"regexp"
	"strconv"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"
)

type AllowanceSample struct {
	Day         string  `json:"day"`
	CheckedAt   int64   `json:"checked_at"`
	Package     string  `json:"package"`
	RemainingMB *uint64 `json:"remaining_mb"`
	Status      string  `json:"status"`
}
type AllowanceStatus struct {
	Enabled            bool              `json:"enabled"`
	Schedule           string            `json:"schedule"`
	Timezone           string            `json:"timezone"`
	LatestReply        string            `json:"latest_reply"`
	LatestReplyAt      string            `json:"latest_reply_at"`
	LatestAttemptAt    string            `json:"latest_attempt_at"`
	LatestAttemptError string            `json:"latest_attempt_error"`
	LatestStatus       string            `json:"latest_status"`
	HistoryError       string            `json:"history_error"`
	History            []AllowanceSample `json:"history"`
}

// The day is a Vietnam calendar date. CheckedAt is a UTC Unix timestamp.
// Only numeric observations enter History. Unsupported replies remain visible
// as latest text without inventing a quota or a billing period.
type allowanceState struct {
	Alert        allowanceAlertState `json:"alert"`
	Version      int                 `json:"version"`
	HighWater    int64               `json:"high_water"`
	SatisfiedDay string              `json:"satisfied_day"`
	AutomaticDay string              `json:"automatic_day"`
	Summary      AllowanceStatus     `json:"summary"`
}
type AllowanceTracker struct {
	mu       sync.Mutex
	path     string
	state    allowanceState
	summary  AllowanceStatus
	readOnly bool
}

var vietnam = time.FixedZone("Asia/Ho_Chi_Minh", 7*60*60)
var allowancePattern = regexp.MustCompile(`^Goi quy khach dang su dung:([A-Za-z0-9_-]{1,32}):([0-9]{1,20}) MB;0[.]Quaylai$`)

func parseAllowance(reply string) (string, uint64, bool) {
	match := allowancePattern.FindStringSubmatch(reply)
	if match == nil {
		return "", 0, false
	}
	mb, err := strconv.ParseUint(match[2], 10, 64)
	return match[1], mb, err == nil
}
func emptyAllowanceStatus() AllowanceStatus {
	return AllowanceStatus{Enabled: true, Schedule: "09:00", Timezone: "Asia/Ho_Chi_Minh", History: []AllowanceSample{}}
}
func NewAllowanceTracker(path string) *AllowanceTracker {
	t := &AllowanceTracker{path: path, summary: emptyAllowanceStatus()}
	t.state = allowanceState{Version: 2, Summary: t.summary, Alert: defaultAllowanceAlert()}
	if err := t.load(); err != nil {
		t.readOnly = true
		t.summary.HistoryError = "allowance_history_unavailable"
	}
	return t
}
func (t *AllowanceTracker) load() error {
	info, err := os.Lstat(t.path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	owner, owned := info.Sys().(*syscall.Stat_t)
	if !owned || owner.Uid != uint32(os.Geteuid()) || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() > 131072 {
		return errors.New("invalid_allowance_history")
	}
	f, err := os.Open(t.path)
	if err != nil {
		return err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 131073))
	if err != nil || len(data) > 131072 {
		return errors.New("invalid_allowance_history")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var state allowanceState
	if dec.Decode(&state) != nil || dec.Decode(new(any)) != io.EOF {
		return errors.New("invalid_allowance_history")
	}
	legacy := state.Version == 1 && state.Alert == (allowanceAlertState{})
	if legacy {
		state.Version = 2
		state.Alert = defaultAllowanceAlert()
	}
	if !validAllowanceState(state) {
		return errors.New("invalid_allowance_history")
	}
	if legacy {
		state.primeAlert()
	}
	t.state = state
	t.summary = state.Summary
	// A reservation survives process death, but its in-flight operation does not.
	// Keep the reservation and history, and expose terminal uncertainty.
	if t.summary.LatestStatus == "checking" {
		t.summary.LatestStatus = "interrupted"
		t.summary.LatestAttemptError = "cellular_balance_unknown"
	}
	if t.summary.History == nil {
		t.summary.History = []AllowanceSample{}
	}
	return nil
}
func validDay(day string) bool {
	if day == "" {
		return true
	}
	v, e := time.Parse("2006-01-02", day)
	return e == nil && v.Format("2006-01-02") == day
}
func validAllowanceState(s allowanceState) bool {
	v := s.Summary
	if s.HighWater != 0 {
		year := time.Unix(s.HighWater, 0).Year()
		if year < 2024 || year > 2099 {
			return false
		}
	}
	if s.Version != 2 || !s.Alert.valid(s.HighWater) || s.HighWater < 0 || !validDay(s.SatisfiedDay) || !validDay(s.AutomaticDay) || !v.Enabled || v.Schedule != "09:00" || v.Timezone != "Asia/Ho_Chi_Minh" || len(v.LatestReply) > 4096 || !utf8.ValidString(v.LatestReply) || len(v.History) > 400 || v.HistoryError != "" {
		return false
	}
	for _, stamp := range []string{v.LatestReplyAt, v.LatestAttemptAt} {
		if stamp != "" {
			x, e := time.Parse(time.RFC3339, stamp)
			if e != nil || x.Unix() > s.HighWater {
				return false
			}
		}
	}
	if len(v.LatestAttemptError) > 64 || len(v.LatestStatus) > 32 {
		return false
	}
	previous := ""
	for _, p := range v.History {
		observed := time.Unix(p.CheckedAt, 0)
		if p.Day == "" || !validDay(p.Day) || p.Day <= previous || p.CheckedAt > s.HighWater || p.Day != observed.In(vietnam).Format("2006-01-02") || p.Status != "ok" || p.RemainingMB == nil || !regexpPackage.MatchString(p.Package) {
			return false
		}
		previous = p.Day
	}
	if len(v.History) > 0 && v.History[0].Day < time.Unix(s.HighWater, 0).In(vietnam).AddDate(0, 0, -399).Format("2006-01-02") {
		return false
	}
	highDay := time.Unix(s.HighWater, 0).In(vietnam).Format("2006-01-02")
	return s.SatisfiedDay <= highDay && s.AutomaticDay <= highDay
}

var regexpPackage = regexp.MustCompile(`^[A-Za-z0-9_-]{1,32}$`)

func (t *AllowanceTracker) Status() AllowanceStatus {
	t.mu.Lock()
	defer t.mu.Unlock()
	v := t.summary
	v.History = append([]AllowanceSample{}, t.state.Summary.History...)
	// Callers own the public pointers as well as the history slice.
	for i := range v.History {
		if v.History[i].RemainingMB != nil {
			mb := *v.History[i].RemainingMB
			v.History[i].RemainingMB = &mb
		}
	}
	return v
}
func (t *AllowanceTracker) credible(now time.Time, synced bool) bool {
	return synced && now.Year() >= 2024 && now.Year() <= 2099 && now.Unix() >= t.state.HighWater
}
func (t *AllowanceTracker) save(next allowanceState) bool {
	if t.readOnly {
		return false
	}
	data, err := json.Marshal(next)
	if err == nil && len(data) <= 131072 {
		err = WritePrivate(t.path, append(data, '\n'))
	} else {
		err = errors.New("invalid_allowance_history")
	}
	if err != nil {
		t.readOnly = true
		t.summary.HistoryError = "allowance_history_unavailable"
		return false
	}
	t.state = next
	t.summary = next.Summary
	return true
}
func (t *AllowanceTracker) reserve(now time.Time, synced bool) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.readOnly || !t.credible(now, synced) || now.In(vietnam).Hour() < 9 {
		return false
	}
	day := now.In(vietnam).Format("2006-01-02")
	if day <= t.state.AutomaticDay || day <= t.state.SatisfiedDay {
		return false
	}
	next := t.state
	next.HighWater = now.Unix()
	next.AutomaticDay = day
	next.Summary = t.summary
	next.Summary.History = pruneAllowanceHistory(t.state.Summary.History, now)
	next.Summary.LatestAttemptAt = now.UTC().Format(time.RFC3339)
	next.Summary.LatestAttemptError = ""
	next.Summary.LatestStatus = "checking"
	return t.save(next)
}
func (t *AllowanceTracker) record(now time.Time, synced bool, reply, errorCode string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	// Manual results stay visible even if time or storage cannot be trusted.
	t.summary.LatestAttemptError = errorCode
	t.summary.LatestStatus = "failed"
	t.summary.LatestAttemptAt = ""
	if reply != "" && len(reply) <= 4096 && utf8.ValidString(reply) {
		t.summary.LatestReply = reply
		t.summary.LatestReplyAt = ""
	}
	if !t.credible(now, synced) {
		t.summary.LatestStatus = "clock_untrusted"
		next := t.state
		next.Alert.expirePending()
		next.Summary = t.summary
		t.save(next)
		return
	}
	stamp := now.UTC().Format(time.RFC3339)
	t.summary.LatestAttemptAt = stamp
	if reply != "" {
		t.summary.LatestReplyAt = stamp
	}
	next := t.state
	next.HighWater = now.Unix()
	next.Summary = t.summary
	next.Summary.History = append([]AllowanceSample{}, t.state.Summary.History...)
	day := now.In(vietnam).Format("2006-01-02")
	if errorCode == "" && reply != "" {
		next.SatisfiedDay = day
		pkg, mb, ok := parseAllowance(reply)
		next.Summary.LatestStatus = "unplottable"
		if ok {
			next.Alert.observe(now, pkg, mb)
			next.Summary.LatestStatus = "ok"
			sample := AllowanceSample{Day: day, CheckedAt: now.Unix(), Package: pkg, RemainingMB: &mb, Status: "ok"}
			n := len(next.Summary.History)
			if n > 0 && next.Summary.History[n-1].Day == day {
				next.Summary.History[n-1] = sample
			} else {
				next.Summary.History = append(next.Summary.History, sample)
			}
		}
	}
	if next.Summary.LatestStatus != "ok" {
		next.Alert.expirePending()
	}
	next.Summary.History = pruneAllowanceHistory(next.Summary.History, now)
	t.summary.LatestStatus = next.Summary.LatestStatus
	t.save(next)
}

func pruneAllowanceHistory(history []AllowanceSample, now time.Time) []AllowanceSample {
	cutoff := now.In(vietnam).AddDate(0, 0, -399).Format("2006-01-02")
	for len(history) > 0 && history[0].Day < cutoff {
		history = history[1:]
	}
	return append([]AllowanceSample{}, history...)
}
