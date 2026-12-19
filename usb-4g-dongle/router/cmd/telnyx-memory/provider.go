package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

const namespaceURL = "https://api.telnyx.com/v2/ai/memory/namespaces/ufi-zeroclaw"
const profilePath = "/profiles/owner"
const maxBody = 128 * 1024
const toolTimeout = 15 * time.Second

var opaqueID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,127}$`)

type memoryServer struct {
	http      *http.Client
	readKey   func() string
	pollDelay time.Duration
}

func newMemoryServer(readKey func() string, transport http.RoundTripper) *memoryServer {
	return &memoryServer{
		http: &http.Client{Transport: transport, Timeout: 7 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}},
		readKey: readKey, pollDelay: time.Second,
	}
}

type account struct {
	*memoryServer
	key string
}

func (a account) validID(id string) bool {
	return opaqueID.MatchString(id) && !strings.Contains(id, a.key)
}

type providerStatus int

func (code providerStatus) Error() string {
	return fmt.Sprintf("The memory service returned HTTP %d.", code)
}

// The URL is assembled solely from the fixed namespace, fixed route names and
// validated opaque IDs. Only operation polling uses the namespace-level route.
func (a account) request(ctx context.Context, method, path string, payload any, want int, dest any) error {
	var body io.Reader
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			return errArguments
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, namespaceURL+path, body)
	if err != nil {
		return errArguments
	}
	req.Header.Set("Authorization", "Bearer "+a.key)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := a.http.Do(req)
	if err != nil {
		return errors.New("Unable to reach the memory service.")
	}
	defer resp.Body.Close()
	if resp.StatusCode != want {
		return providerStatus(resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil || len(b) > maxBody || json.Unmarshal(b, dest) != nil {
		return errFormat
	}
	return nil
}

type providerFact struct {
	ID       string `json:"id"`
	Text     string `json:"text"`
	Kind     string `json:"kind"`
	SourceID string `json:"source_id"`
}

func (a account) facts(ctx context.Context, method, path string, payload any, limit, page int) (any, error) {
	var reply struct {
		Data []providerFact `json:"data"`
		Meta *struct {
			Page  int  `json:"page_number"`
			Size  int  `json:"page_size"`
			Pages *int `json:"total_pages"`
			Total *int `json:"total_results"`
		} `json:"meta"`
	}
	if err := a.request(ctx, method, path, payload, 200, &reply); err != nil {
		return nil, err
	}
	if reply.Data == nil {
		return nil, errFormat
	}
	memories := make([]object, 0, min(len(reply.Data), limit))
	for _, item := range reply.Data[:min(len(reply.Data), limit)] {
		if !a.validID(item.ID) || strings.TrimSpace(item.Text) == "" {
			return nil, errFormat
		}
		text := strings.ReplaceAll(item.Text, a.key, "[credential omitted]")
		fact := object{"memory_id": item.ID, "text": excerpt(text, 4*factLimit)}
		if a.validID(item.Kind) {
			fact["kind"] = item.Kind
		}
		if a.validID(item.SourceID) {
			fact["source_id"] = item.SourceID
		}
		memories = append(memories, fact)
	}
	result := object{"notice": untrustedNotice, "memories": memories}
	if page != 0 {
		m := reply.Meta
		if m == nil || m.Page != page || m.Size != limit || m.Pages == nil || *m.Pages < 0 || m.Total == nil || *m.Total < 0 {
			return nil, errFormat
		}
		result["page"] = page
		result["page_size"] = limit
		result["total_pages"] = *m.Pages
		result["total_results"] = *m.Total
		if page < *m.Pages && page < 10000/limit {
			result["next_page"] = page + 1
		}
	}
	return result, nil
}

func excerpt(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	n := limit - len("…")
	for n > 0 && !utf8.RuneStart(text[n]) {
		n--
	}
	return text[:n] + "…"
}

// The pinned card is optional startup context. ZeroClaw embeds it in an XML
// provenance block, so quote markup and return an empty card when unavailable.
func (s *memoryServer) summary() string {
	a := account{memoryServer: s, key: s.readKey()}
	if a.key == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	var reply struct {
		Data struct {
			Profile string  `json:"profile_id"`
			Text    *string `json:"text"`
			Stale   bool    `json:"is_stale"`
		} `json:"data"`
	}
	if a.request(ctx, "GET", profilePath+"/summary", nil, 200, &reply) != nil || reply.Data.Profile != "owner" || reply.Data.Text == nil || reply.Data.Stale {
		return ""
	}
	text := strings.TrimSpace(strings.ReplaceAll(*reply.Data.Text, a.key, "[credential omitted]"))
	if text == "" {
		return ""
	}
	return excerpt(html.EscapeString(text), 2048)
}
