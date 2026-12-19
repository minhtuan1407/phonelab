package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const testToken = "12345:fixture_only"
const testUpstreamToken = "12345:fixture_remote"

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func upstream(body string) *http.Response {
	return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}
}

func request(h http.Handler, method, path, contentType string, body io.Reader) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, body)
	r.Header.Set("Content-Type", contentType)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestPrivatePollPreservesMessagesMediaAndCallbacksAndAdvancesEveryID(t *testing.T) {
	payloads := []string{
		`"message":{"chat":{"type":"private","id":41},"from":{"id":41},"photo":[{"file_id":"resource"}],"caption":"*fmt*"}`,
		`"message":{"chat":{"type":"supergroup","id":-45},"from":{"id":41},"text":"@bot"}`,
		`"callback_query":{"id":"admitted","from":{"id":41},"message":{"chat":{"id":41,"type":"private"},"from":{"id":12345}}}`,
		`"callback_query":{"id":"hidden","from":{"id":41},"message":{"chat":{"id":-55,"type":"group"}}}`,
		`"message":{"chat":{"type":"private","id":42},"from":{"id":42}}`,
		`"message":{"chat":{"type":"private","id":41},"from":{"id":42}}`,
		`"edited_message":{"chat":{"type":"private","id":41},"from":{"id":41}}`,
		`"business_message":{"chat":{"type":"private","id":41},"from":{"id":41}}`,
		`"channel_post":{"chat":{"type":"channel","id":-55}}`,
		`"callback_query":{"id":"inline","from":{"id":41},"inline_message_id":"123"}`,
		`"inline_query":{"from":{"id":41}}`,
		`"message":{"chat":{"type":"private","id":41},"from":{"id":41}},"channel_post":{"text":"private group data"}`,
	}
	var messages []map[string]json.RawMessage
	for i, payload := range payloads {
		rawID, _ := json.Marshal(100 + i)
		var obj map[string]json.RawMessage
		if err := json.Unmarshal([]byte(`{"update_id":`+string(rawID)+","+payload+"}"), &obj); err != nil {
			t.Fatal(err)
		}
		messages = append(messages, obj)
	}
	serverReply, _ := json.Marshal(map[string]any{"ok": true, "result": messages})
	var calls int
	relay := newRelay(testToken, testUpstreamToken, 41, roundTrip(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.Path == "/bot"+testUpstreamToken+"/answerCallbackQuery" {
			return upstream(`{"ok":true}`), nil
		}
		if r.URL.Scheme != "https" || r.URL.Host != "api.telegram.org" || r.URL.Path != "/bot"+testUpstreamToken+"/getUpdates" {
			t.Fatal("unexpected Telegram origin or method")
		}
		var poll struct{ Offset int }
		if json.NewDecoder(r.Body).Decode(&poll) != nil || poll.Offset != 98 {
			t.Fatal("poll offset changed")
		}
		return upstream(string(serverReply)), nil
	}))
	w := request(relay, "POST", "/bot"+testToken+"/getUpdates", "application/json", strings.NewReader(`{"offset":98,"timeout":30}`))
	var result struct {
		OK     bool
		Result []map[string]json.RawMessage
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &result) != nil || !result.OK || len(result.Result) != len(messages) || calls != 1 {
		t.Fatal("private relay lost poll result or offset continuity")
	}
	for i, update := range result.Result {
		want := messages[i]
		if i != 0 && i != 2 {
			want = map[string]json.RawMessage{"update_id": messages[i]["update_id"]}
		}
		a, _ := json.Marshal(want)
		b, _ := json.Marshal(update)
		if !bytes.Equal(a, b) {
			t.Fatalf("unexpected payload for update %d", i)
		}
	}
	for _, id := range []string{"hidden", "inline", "unseen"} {
		w := request(relay, "POST", "/bot"+testToken+"/answerCallbackQuery", "application/json",
			strings.NewReader(`{"callback_query_id":"`+id+`"}`))
		if w.Code < 400 || calls != 1 {
			t.Fatal("unadmitted callback reached upstream")
		}
	}
	w = request(relay, "POST", "/bot"+testToken+"/answerCallbackQuery", "application/json", strings.NewReader(`{"callback_query_id":"admitted"}`))
	if w.Code != 200 || calls != 2 {
		t.Fatal("valid private callback could not be acknowledged")
	}
}

func TestPrivateOutboundTargetsAndFixedOrigin(t *testing.T) {
	var calls int
	relay := newRelay(testToken, testUpstreamToken, 41, roundTrip(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.Scheme != "https" || r.URL.Host != "api.telegram.org" {
			t.Fatal("unexpected upstream")
		}
		if r.URL.Path == "/bot"+testUpstreamToken+"/sendMessage" {
			var values map[string]json.RawMessage
			if err := json.NewDecoder(r.Body).Decode(&values); err != nil {
				t.Fatal(err)
			}
			id := strings.Trim(string(values["chat_id"]), `"`)
			if id != "41" || string(values["text"]) != `"*owner*"` || string(values["parse_mode"]) != `"MarkdownV2"` {
				t.Fatal("private message changed")
			}
		}
		if r.URL.Path == "/bot"+testUpstreamToken+"/setMyCommands" {
			var commands struct {
				Scope struct {
					Type   string
					ChatID int64 `json:"chat_id"`
				}
			}
			if json.NewDecoder(r.Body).Decode(&commands) != nil || commands.Scope.Type != "chat" || commands.Scope.ChatID != 41 {
				t.Fatal("private commands are visible outside the owner chat")
			}
		}
		return upstream(`{"ok":true,"result":true}`), nil
	}))
	for _, tc := range []struct{ method, route, body string }{
		{"POST", "/botwrong/sendMessage", `{"chat_id":41}`},
		{"POST", "/bot" + testToken + "/sendMessage", `{"chat_id":-55}`},
		{"POST", "/bot" + testToken + "/sendMessage", `{"chat_id":42}`},
		{"POST", "/bot" + testToken + "/editMessageText", `{"chat_id":41,"inline_message_id":"foreign"}`},
		{"POST", "/bot" + testToken + "/sendChatAction?chat_id=-55", `{"chat_id":41}`},
		{"POST", "/bot" + testToken + "/setWebhook", `{"url":"https://elsewhere.invalid"}`},
		{"GET", "/file/bot" + testToken + "/../x", ""},
	} {
		w := request(relay, tc.method, tc.route, "application/json", strings.NewReader(tc.body))
		if w.Code < 400 || calls != 0 {
			t.Fatal("forbidden request reached Telegram")
		}
	}
	for _, tc := range []struct{ method, route, body string }{
		{"POST", "/bot" + testToken + "/sendMessage", `{"chat_id":"41","text":"*owner*","parse_mode":"MarkdownV2"}`},
		{"GET", "/bot" + testToken + "/getMe", ""},
		{"GET", "/bot" + testToken + "/getFile?file_id=fixture", ""},
		{"GET", "/file/bot" + testToken + "/photos/fixture.jpg", ""},
		{"POST", "/bot" + testToken + "/setMyCommands", `{"commands":[],"scope":{"type":"all_group_chats"}}`},
	} {
		if request(relay, tc.method, tc.route, "application/json", strings.NewReader(tc.body)).Code != 200 {
			t.Fatal("stock operation failed")
		}
	}
	if calls != 5 {
		t.Fatal("incorrect allowed request count")
	}
}

func TestFailedPollsAndRedirectsCannotDeliverGroupContent(t *testing.T) {
	for _, status := range []int{302, 409, 502} {
		calls := 0
		p := newRelay(testToken, testUpstreamToken, 41, roundTrip(func(r *http.Request) (*http.Response, error) {
			calls++
			resp := upstream(`{"ok":true,"result":[{"update_id":5,"message":{"text":"hidden group data"}}]}`)
			resp.StatusCode = status
			resp.Header.Set("Location", "https://elsewhere.invalid/")
			return resp, nil
		}))
		w := request(p, "POST", "/bot"+testToken+"/getUpdates", "application/json", strings.NewReader("{}"))
		if calls != 1 || w.Code < 400 || w.Header().Get("Location") != "" || strings.Contains(w.Body.String(), "hidden group data") {
			t.Fatal("unsafe polling error or redirect")
		}
		if status == 409 {
			var e struct {
				OK        bool
				ErrorCode int `json:"error_code"`
			}
			if json.Unmarshal(w.Body.Bytes(), &e) != nil || e.OK || e.ErrorCode != 409 {
				t.Fatal("lost Telegram conflict backoff signal")
			}
		}
	}
}

func TestMultipartOwnerFilePreservesBytes(t *testing.T) {
	var b bytes.Buffer
	form := multipart.NewWriter(&b)
	form.WriteField("chat_id", "41")
	part, _ := form.CreateFormFile("photo", "photo.jpg")
	part.Write([]byte{1, 2, 0, 255})
	form.WriteField("caption", "*the photo*")
	form.Close()
	relay := newRelay(testToken, testUpstreamToken, 41, roundTrip(func(r *http.Request) (*http.Response, error) {
		_, p, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
		reader := multipart.NewReader(r.Body, p["boundary"])
		values, err := reader.ReadForm(1 << 20)
		if err != nil {
			t.Fatal(err)
		}
		defer values.RemoveAll()
		if len(values.Value["chat_id"]) != 1 || values.Value["chat_id"][0] != "41" || values.Value["caption"][0] != "*the photo*" {
			t.Fatal("bad multipart fields")
		}
		f, err := values.File["photo"][0].Open()
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		got, _ := io.ReadAll(f)
		if !bytes.Equal(got, []byte{1, 2, 0, 255}) {
			t.Fatal("changed file bytes")
		}
		return upstream(`{"ok":true}`), nil
	}))
	w := request(relay, "POST", "/bot"+testToken+"/sendPhoto", form.FormDataContentType(), &b)
	if w.Code != 200 {
		t.Fatalf("private upload failed: %d", w.Code)
	}
}

func TestSupervisorStopsItsOnlyPoller(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "child")
	err := os.WriteFile(binary, []byte(`#!/bin/sh
if [ "$3" = config ]; then
    [ -z "$ZEROCLAW_channels__telegram__home__bot_token" ] || exit 2
    printf '%s\n' '{"path":"peer_groups.telegram_home.external_peers","value":"[\"41\"]"}'
    exit 0
fi
trap 'exit 0' TERM
case "$ZEROCLAW_channels__telegram__home__bot_token" in 12345:fixture_only|'') exit 2;; 12345:*) :;; *) exit 2;; esac
printf '%s\n' "$ZEROCLAW_channels__telegram__home__api_base_url" >"$2/started"
exec sleep 30
`), 0700)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("ZEROCLAW_channels__telegram__home__bot_token", testToken)
	t.Setenv("ZEROCLAW_channels__telegram__home__api_base_url", "https://untrusted.invalid")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- supervise(ctx, binary, dir) }()
	deadline := time.After(3 * time.Second)
	for {
		u, err := os.ReadFile(filepath.Join(dir, "started"))
		if err == nil && strings.HasPrefix(string(u), "http://127.0.0.1:") {
			break
		}
		select {
		case <-done:
			t.Fatal("poller exited before readiness")
		case <-deadline:
			t.Fatal("poller did not receive a private loopback endpoint")
		case <-time.After(10 * time.Millisecond):
		}
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("poller outlived its supervisor")
	}
}

// Send KILL to a separate supervisor, then check that Linux closed its
// poller's inherited write end. No daemon, network service or privilege needed.
func TestPollerDiesWithKilledSupervisor(t *testing.T) {
	if dir := os.Getenv("PRIVATE_TELEGRAM_TEST_SUPERVISOR_DIR"); dir != "" {
		if err := supervise(context.Background(), filepath.Join(dir, "child"), dir); err != nil {
			os.Exit(2)
		}
		os.Exit(0)
	}
	dir := t.TempDir()
	err := os.WriteFile(filepath.Join(dir, "child"), []byte(`#!/bin/sh
if [ "$3" = config ]; then
    printf '%s\n' '{"path":"peer_groups.telegram_home.external_peers","value":"[\"41\"]"}'
    exit 0
fi
echo ready
exec sleep 30
`), 0700)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestPollerDiesWithKilledSupervisor$")
	cmd.Env = append(os.Environ(), "PRIVATE_TELEGRAM_TEST_SUPERVISOR_DIR="+dir, botTokenEnv+"="+testToken)
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer read.Close()
	defer write.Close()
	cmd.Stdout = write
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { cmd.Process.Kill(); cmd.Wait() }()
	write.Close()
	if err := read.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 6)
	if _, err := io.ReadFull(read, b); err != nil || string(b) != "ready\n" {
		t.Fatal("child did not start")
	}
	if err := cmd.Process.Signal(syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	if _, err := read.Read(b); err != io.EOF {
		t.Fatal("orphan poller kept running")
	}
}

func TestOwnerGrantRejectsAmbiguousOrMissingIdentity(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "child")
	for _, raw := range []string{`[]`, `["*"]`, `["41","42"]`, `["@owner"]`, `["-42"]`} {
		grant, _ := json.Marshal(map[string]string{"path": ownerGrant, "value": raw})
		if err := os.WriteFile(binary, []byte("#!/bin/sh\nprintf '%s\\n' '"+string(grant)+"'\n"), 0700); err != nil {
			t.Fatal(err)
		}
		if id, err := configuredOwner(context.Background(), binary, dir); err == nil {
			t.Fatal("invalid owner", strconv.FormatInt(id, 10))
		}
	}
}
