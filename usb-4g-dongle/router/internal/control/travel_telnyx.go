package control

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptrace"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

type TravelTelnyx struct {
	key    string
	client *http.Client
}

func NewTravelTelnyx(key string) *TravelTelnyx {
	return &TravelTelnyx{key: strings.TrimSpace(key), client: &http.Client{Timeout: 30 * time.Second, CheckRedirect: travelNoRedirect}}
}
func (p *TravelTelnyx) Available() bool { return p != nil && p.key != "" }

var errTravelProvider = errors.New("provider request unsuccessful")

func (p *TravelTelnyx) post(ctx context.Context, path string, payload any, out any) error {
	if !p.Available() {
		return errTravelProvider
	}
	b, e := json.Marshal(payload)
	if e != nil {
		return errTravelProvider
	}
	req, e := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.telnyx.com/v2/"+path, bytes.NewReader(b))
	if e != nil {
		return errTravelProvider
	}
	req.Header.Set("Authorization", "Bearer "+p.key)
	req.Header.Set("Content-Type", "application/json")
	var connected atomic.Bool
	if path == "messages" {
		trace := &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { connected.Store(true) }}
		req = req.WithContext(httptrace.WithClientTrace(req.Context(), trace))
	}
	res, e := p.client.Do(req)
	if e != nil {
		// Once a connection was acquired the provider might have accepted the message.
		if path == "messages" && !connected.Load() {
			return ErrAlertNotSent
		}
		return errTravelProvider
	}
	defer res.Body.Close()
	if path == "messages" {
		switch res.StatusCode {
		case http.StatusTooManyRequests:
			return smsRateLimit(res.Header.Get("Retry-After"), time.Now())
		case 400, 401, 402, 403, 404, 405, 413, 415, 422:
			return ErrAlertSMSRejected
		}
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return errTravelProvider
	}
	const limit = 32 * 1024
	raw, e := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if e != nil || len(raw) > limit || json.Unmarshal(raw, out) != nil {
		return errTravelProvider
	}
	return nil
}

// A 429 explicitly refuses the request. A delay extending past this
// observation's day can safely be capped at 24 hours because the SMS expires.
func smsRateLimit(header string, received time.Time) error {
	value := strings.TrimSpace(header)
	if value != "" && strings.Trim(value, "0123456789") == "" {
		seconds, err := strconv.ParseUint(value, 10, 64)
		if err != nil || seconds > 86400 {
			seconds = 86400
		}
		return &alertRetryAfter{received.Add(time.Duration(seconds) * time.Second)}
	}
	if deadline, err := http.ParseTime(value); err == nil {
		return &alertRetryAfter{deadline}
	}
	return ErrAlertNotSent
}
func travelFact(v string, allowed ...string) string {
	for _, s := range allowed {
		if s == v {
			return v
		}
	}
	return "unknown"
}
func (p *TravelTelnyx) Explain(ctx context.Context, r ConnectionReport) (string, error) {
	state := func(v ConnectionProbe) string { return travelFact(v.State, "pass", "fail", "skipped") }
	facts := "uplink=" + travelFact(r.Uplink, "wifi", "cellular", "other", "none") + ", hotspot=" + state(r.Hotspot) + ", DNS=" + state(r.DNS) + ", HTTPS=" + state(r.HTTPS)
	payload := map[string]any{
		"model": "zai-org/GLM-5.3", "max_tokens": 1536, "reasoning_effort": "low",
		"messages": []map[string]string{
			{"role": "system", "content": "Give the hotspot owner two short sentences using only these measurements from the router. In hotspot mode DNS tests the gateway proxy. A successful HTTPS check reaches one test destination. A phone may use its own DNS. Skipped or unknown is inconclusive."},
			{"role": "user", "content": facts},
		},
	}
	var res struct {
		Choices []struct{ Message struct{ Content string } }
	}
	if e := p.post(ctx, "ai/openai/chat/completions", payload, &res); e != nil || len(res.Choices) == 0 {
		return "", errTravelProvider
	}
	answer := strings.TrimSpace(res.Choices[0].Message.Content)
	if answer == "" || len(answer) > 4096 {
		return "", errTravelProvider
	}
	return answer, nil
}
func (p *TravelTelnyx) SendSMS(ctx context.Context, from, to, body string) error {
	var res struct {
		Data struct {
			ID string
			To []struct{ Status string }
		}
	}
	e := p.post(ctx, "messages", map[string]string{"from": from, "to": to, "text": body}, &res)
	if e != nil {
		return e
	}
	if strings.TrimSpace(res.Data.ID) == "" {
		return errTravelProvider
	}
	for _, dest := range res.Data.To {
		switch dest.Status {
		case "sending_failed", "delivery_failed":
			return ErrAlertSMSRejected
		}
	}
	return nil
}
