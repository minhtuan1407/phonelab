package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
)

const management = "https://api.telnyx.com/v2/llm_token_gateway/"
const modelURL = "https://llm.telnyx.com/v1/models"

var errTransport = errors.New("could not reach Telnyx")
var errBusy = errors.New("another gateway operation holds the credential directory lock")
var errClock = errors.New("the system clock is earlier than the pending gateway request. Retry after clock synchronization")

func exitCode(err error) int {
	if err == nil {
		return 0
	}
	var h *httpFailure
	if errors.Is(err, errTransport) || errors.Is(err, errBusy) || errors.Is(err, errClock) || (errors.As(err, &h) && (h.status == 408 || h.status == 429 || h.status >= 500)) {
		return 75
	}
	return 1
}

type httpFailure struct {
	operation string
	status    int
	code      string
	listPage  int
	requestID string
}

func (e *httpFailure) Error() string {
	s := fmt.Sprintf("%s returned HTTP %d", e.operation, e.status)
	if e.code != "" {
		s += " (" + e.code + ")"
	}
	if e.requestID != "" {
		s += ", request ID " + e.requestID
	}
	return s
}

// Remote details, redirects and transport errors can contain account or bearer
// data. Only output the HTTP status and recognized public error codes.
func exchange(c *http.Client, operation, method, endpoint, bearer string, body []byte, idempotency string, out any) error {
	req, err := http.NewRequest(method, endpoint, bytes.NewReader(body))
	if err != nil {
		return errors.New("could not prepare the gateway request")
	}
	req.Header.Set("Authorization", "Bearer "+bearer)
	req.Header.Set("Accept", "application/json")
	if idempotency != "" {
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", idempotency)
	}
	res, err := c.Do(req)
	if err != nil {
		return fmt.Errorf("%s %w", operation, errTransport)
	}
	defer res.Body.Close()
	limit := int64(2 << 20)
	failed := res.StatusCode < 200 || res.StatusCode >= 300
	if failed {
		limit = 16 << 10
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if failed {
		type problem struct {
			Code string `json:"code"`
		}
		var envelope struct {
			Errors []problem
			Error  json.RawMessage
		}
		failure := &httpFailure{operation: operation, status: res.StatusCode}
		for _, name := range []string{"X-Request-ID", "X-Telnyx-Request-ID"} {
			values := res.Header.Values(name)
			if len(values) == 1 && idPattern.MatchString(values[0]) {
				failure.requestID = values[0]
				break
			}
		}
		if err == nil && int64(len(b)) <= limit && json.Unmarshal(b, &envelope) == nil {
			var single problem
			if json.Unmarshal(envelope.Error, &single) != nil {
				_ = json.Unmarshal(envelope.Error, &single.Code)
			}
			for _, e := range append(envelope.Errors, single) {
				switch e.Code {
				case "serving_unavailable", "enforcement_unavailable", "unauthorized", "invalid_token_key", "token_key_blocked", "resource_blocked", "idempotency_conflict", "invalid_request", "limit_out_of_range", "not_found", "conflict", "rate_limit_exceeded", "budget_exceeded":
					failure.code = e.Code
					return failure
				}
			}
		}
		return failure
	}
	if err != nil {
		return fmt.Errorf("%s response interrupted: %w", operation, errTransport)
	}
	if int64(len(b)) > limit || json.Unmarshal(b, out) != nil {
		return fmt.Errorf("%s received an unreadable response", operation)
	}
	return nil
}

func discover(c *http.Client, token string) error {
	if !scopedPattern.MatchString(token) {
		return errors.New("discovery requires a scoped gateway key")
	}
	var models struct {
		Data []struct {
			ID           string
			Capabilities struct {
				Tools bool `json:"chat_tools"`
			}
		}
	}
	if err := exchange(c, "gateway model discovery", "GET", modelURL, token, nil, "", &models); err != nil {
		return err
	}
	if len(models.Data) != 1 || models.Data[0].ID != modelName || !models.Data[0].Capabilities.Tools {
		return errors.New("gateway discovery must return exactly GLM-5.3 with chat_tools enabled")
	}
	return nil
}

func (p *provisioning) readID(route, id string) (*resource, error) {
	if !idPattern.MatchString(id) {
		return nil, errors.New("the saved resource identifier is invalid")
	}
	var result struct{ Data resource }
	err := exchange(p.http, "management GET", "GET", management+route+"/"+id, p.account, nil, "", &result)
	return &result.Data, err
}

func (p *provisioning) named(route, name, groupID string) (*resource, error) {
	query := url.Values{"page[size]": {"100"}}
	if groupID != "" {
		query.Set("token_group_id", groupID)
	}
	var found *resource
	for page := 1; ; page++ {
		query.Set("page[number]", strconv.Itoa(page))
		var result struct {
			Data []resource
			Meta struct {
				Page     int   `json:"page_number"`
				More     *bool `json:"has_more"`
				Snapshot string
			}
		}
		if err := exchange(p.http, "management GET", "GET", management+route+"?"+query.Encode(), p.account, nil, "", &result); err != nil {
			var failure *httpFailure
			if errors.As(err, &failure) {
				failure.listPage = page
			}
			return nil, err
		}
		if result.Data == nil || result.Meta.More == nil || result.Meta.Page != page ||
			(page > 1 && result.Meta.Snapshot != query.Get("page[snapshot]")) {
			return nil, errors.New("the gateway inventory is incomplete")
		}
		for i := range result.Data {
			r := &result.Data[i]
			if r.Name == "" || (groupID != "" && r.Group != groupID) {
				return nil, errors.New("the gateway inventory contains an incomplete or out-of-scope resource")
			}
			if r.Name != name {
				continue
			}
			if found != nil {
				return nil, errors.New("multiple gateway resources have the dedicated name. Review the account inventory")
			}
			found = r
		}
		if !*result.Meta.More {
			return found, nil
		}
		if result.Meta.Snapshot == "" || len(result.Data) == 0 {
			return nil, errors.New("the gateway returned an incomplete inventory snapshot")
		}
		query.Set("page[snapshot]", result.Meta.Snapshot)
	}
}
