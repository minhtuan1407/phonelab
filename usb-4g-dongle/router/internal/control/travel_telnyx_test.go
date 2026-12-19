package control

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptrace"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type travelRoundTrip func(*http.Request) (*http.Response, error)

func (f travelRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func TestTravelProviderPrivacyAndAcceptance(t *testing.T) {
	p := NewTravelTelnyx("test")
	reply := ""
	p.client.Transport = travelRoundTrip(func(r *http.Request) (*http.Response, error) {
		b, _ := io.ReadAll(r.Body)
		if strings.Contains(string(b), "private-id") {
			t.Fatal("exposed private facts")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(reply))}, nil
	})
	reply = `{"choices":[{"message":{"content":"Offline."}}]}`
	rep := ConnectionReport{ID: "private-id", Detail: "private-id", Uplink: "private-id", DNS: ConnectionProbe{State: "private-id"}}
	if out, err := p.Explain(context.Background(), rep); err != nil || out != "Offline." {
		t.Fatal(out, err)
	}
	reply = `{"data":{}}`
	if p.SendSMS(context.Background(), "+15555550100", "+15555550101", "low") == nil {
		t.Fatal("missing receipt")
	}
	reply = `{"data":{"id":"accepted"}}`
	if err := p.SendSMS(context.Background(), "+15555550100", "+15555550101", "low"); err != nil {
		t.Fatal(err)
	}
}

func TestTravelProviderRefusals(t *testing.T) {
	p := NewTravelTelnyx("fixture")
	for _, tc := range []struct {
		status   int
		reply    string
		rejected bool
	}{{200, `{"data":{"id":"id","to":[{"status":"delivery_failed"}]}}`, true}, {200, `{"data":{"id":"id","to":[{"status":"sending_failed"}]}}`, true}, {403, "secret diagnostic", true}, {500, "secret diagnostic", false}, {200, strings.Repeat("x", 33000), false}, {302, "", false}} {
		calls := 0
		p.client.Transport = travelRoundTrip(func(r *http.Request) (*http.Response, error) {
			calls++
			if r.URL.String() != "https://api.telnyx.com/v2/messages" || r.Method != "POST" {
				t.Fatal(r.URL, r.Method)
			}
			return &http.Response{StatusCode: tc.status, Header: http.Header{"Location": []string{"https://other.invalid"}}, Body: io.NopCloser(strings.NewReader(tc.reply))}, nil
		})
		e := p.SendSMS(context.Background(), "from", "to", "body")
		if e == nil || (e == ErrAlertSMSRejected) != tc.rejected || calls != 1 || strings.Contains(e.Error(), "secret") {
			t.Fatal(e, calls)
		}
	}
}

func TestTravelSMSFailureBeforeConnection(t *testing.T) {
	for _, connected := range []bool{false, true} {
		p := NewTravelTelnyx("fixture")
		p.client.Transport = travelRoundTrip(func(r *http.Request) (*http.Response, error) {
			if connected {
				tr := httptrace.ContextClientTrace(r.Context())
				if tr == nil || tr.GotConn == nil {
					t.Fatal("missing connection trace")
				}
				tr.GotConn(httptrace.GotConnInfo{})
			}
			return nil, errors.New("private upstream detail")
		})
		err := p.SendSMS(context.Background(), "from", "to", "body")
		if err == nil || errors.Is(err, ErrAlertNotSent) == connected || strings.Contains(err.Error(), "private") {
			t.Fatalf("connected %v: %v", connected, err)
		}
	}
}

func TestSMSRateLimitRespectsRetryAfter(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	for _, tc := range []struct {
		header  string
		minimum time.Duration
	}{
		{"1800", 30 * time.Minute}, {now.Add(time.Hour).Format(http.TimeFormat), time.Hour}, {"not a date", 15 * time.Minute}, {"20", 15 * time.Minute}, {"-1", 15 * time.Minute}, {"999999999999999999999999999999999", 24 * time.Hour},
	} {
		t.Run(tc.header, func(t *testing.T) {
			p := NewTravelTelnyx("fixture")
			p.client.Transport = travelRoundTrip(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: 429, Header: http.Header{"Retry-After": []string{tc.header}}, Body: io.NopCloser(strings.NewReader(""))}, nil
			})
			tr := NewAllowanceTracker(filepath.Join(t.TempDir(), "allowance"))
			if err := tr.ConfigureAlert(AlertConfig{500, true, "+12025550111", "+12025550112"}, true); err != nil {
				t.Fatal(err)
			}
			alertReading(tr, now, "A", 800)
			alertReading(tr, now, "A", 50)
			tr.DispatchAlert(context.Background(), now, p.SendSMS)
			if tr.state.Alert.Delivery != "pending" || tr.state.Alert.RetryAt < now.Add(tc.minimum).Unix() {
				t.Fatal(tr.state.Alert.Delivery, time.Unix(tr.state.Alert.RetryAt, 0))
			}
		})
	}
}

func TestTravelExplanationLeavesBudgetForVisibleGLMReply(t *testing.T) {
	p := NewTravelTelnyx("fixture")
	p.client.Transport = travelRoundTrip(func(r *http.Request) (*http.Response, error) {
		var payload struct {
			Model  string
			Tokens int    `json:"max_tokens"`
			Effort string `json:"reasoning_effort"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Fatal(err)
		}
		if payload.Model != "zai-org/GLM-5.3" || payload.Effort != "low" || payload.Tokens < 1024 {
			t.Fatal("inference request can exhaust its budget before visible output")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"choices":[{"finish_reason":"length","message":{"reasoning_content":"internal","content":""}}]}`))}, nil
	})
	text, err := p.Explain(context.Background(), ConnectionReport{})
	if err == nil || text != "" {
		t.Fatal("treated reasoning-only reply as a user-facing explanation")
	}
}
