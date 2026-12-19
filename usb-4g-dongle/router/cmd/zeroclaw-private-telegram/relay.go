package main

import (
	"bytes"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"mime"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type relay struct {
	localToken    string
	upstreamToken string
	owner         int64
	client        *http.Client
	polling       atomic.Bool
	mu            sync.Mutex
	callbacks     [256]string // Recent private keyboard taps, across polling batches.
	next          int
}

func newRelay(localToken, upstreamToken string, owner int64, transport http.RoundTripper) *relay {
	return &relay{localToken: localToken, upstreamToken: upstreamToken, owner: owner, client: &http.Client{
		Transport: transport, Timeout: 3 * time.Minute,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

var denied = errors.New("unsupported private Telegram request")

func readBounded(r io.Reader, limit int64) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil || int64(len(b)) > limit {
		return nil, denied
	}
	return b, nil
}

func (p *relay) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path, file := strings.CutPrefix(r.URL.Path, "/file/bot")
	if !file {
		var found bool
		path, found = strings.CutPrefix(r.URL.Path, "/bot")
		if !found {
			http.NotFound(w, r)
			return
		}
	}
	token, method, ok := strings.Cut(path, "/")
	if !ok || subtle.ConstantTimeCompare([]byte(token), []byte(p.localToken)) != 1 {
		http.NotFound(w, r)
		return
	}
	u := url.URL{Scheme: "https", Host: "api.telegram.org", Path: "/bot" + p.upstreamToken + "/" + method}
	if file {
		u.Path = "/file" + u.Path
	}
	var body io.Reader
	contentType := ""
	switch {
	case file && r.Method == "GET" && r.URL.RawQuery == "" && method != "." && fs.ValidPath(method) && !strings.Contains(method, `\`):
	case !file && r.Method == "GET" && method == "getMe" && r.URL.RawQuery == "":
	case !file && r.Method == "GET" && method == "getFile":
		q, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil || len(q) != 1 || len(q["file_id"]) != 1 || q.Get("file_id") == "" {
			http.Error(w, denied.Error(), http.StatusForbidden)
			return
		}
		u.RawQuery = q.Encode()
	case !file && r.Method == "POST" && r.URL.RawQuery == "":
		// The official service accepts bot uploads up to 50 MiB. Allow framing
		// overhead and stream the file instead of holding a second copy in RAM.
		r.Body = http.MaxBytesReader(w, r.Body, 51<<20)
		var err error
		body, contentType, err = p.outgoing(r, method)
		if err != nil {
			http.Error(w, denied.Error(), http.StatusForbidden)
			return
		}
		if closer, ok := body.(io.Closer); ok {
			defer closer.Close()
		}
	default:
		http.Error(w, denied.Error(), http.StatusForbidden)
		return
	}
	if !file && method == "getUpdates" {
		if !p.polling.CompareAndSwap(false, true) {
			http.Error(w, "poll in progress", http.StatusConflict)
			return
		}
		defer p.polling.Store(false)
	}
	req, err := http.NewRequestWithContext(r.Context(), r.Method, u.String(), body)
	if err != nil {
		http.Error(w, denied.Error(), http.StatusBadRequest)
		return
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := p.client.Do(req)
	if err != nil {
		http.Error(w, "Telegram unavailable", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 == 3 {
		http.Error(w, "Telegram redirect refused", http.StatusBadGateway)
		return
	}
	if !file && method == "getUpdates" {
		if resp.StatusCode/100 != 2 {
			// The native client examines JSON even on HTTP errors. Never send
			// an unfiltered error body through the polling path.
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(resp.StatusCode)
			w.Write(pollError(resp.StatusCode))
			return
		}
		payload, err := p.privateUpdates(resp.Body)
		if err != nil {
			http.Error(w, "invalid Telegram update batch", http.StatusBadGateway)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write(payload)
		return
	}
	w.Header().Set("Content-Type", resp.Header.Get("Content-Type"))
	w.WriteHeader(resp.StatusCode)
	io.Copy(w, resp.Body)
}

func (p *relay) outgoing(r *http.Request, method string) (io.Reader, string, error) {
	mediaType, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil {
		return nil, "", denied
	}
	id := strconv.FormatInt(p.owner, 10)
	if mediaType == "multipart/form-data" {
		uploads := map[string]string{"sendDocument": "document", "sendPhoto": "photo", "sendVideo": "video", "sendAudio": "audio", "sendVoice": "voice"}
		field, ok := uploads[method]
		if !ok || params["boundary"] == "" {
			return nil, "", denied
		}
		return privateUpload(r.Body, params["boundary"], id, field)
	}
	var data map[string]json.RawMessage
	b, err := readBounded(r.Body, 1<<20)
	if err != nil || mediaType != "application/json" || json.Unmarshal(b, &data) != nil || data == nil {
		return nil, "", denied
	}
	switch method {
	case "getUpdates":
		data["allowed_updates"] = json.RawMessage(`["message","callback_query"]`)
	case "setMyCommands":
		data["scope"] = json.RawMessage(`{"type":"chat","chat_id":` + id + `}`)
	case "answerCallbackQuery":
		var callback string
		if json.Unmarshal(data["callback_query_id"], &callback) != nil || !p.knownCallback(callback) {
			return nil, "", denied
		}
	case "sendMessage", "sendDocument", "sendPhoto", "sendVideo", "sendAudio", "sendVoice", "sendChatAction", "setMessageReaction", "editMessageText", "editMessageReplyMarkup", "deleteMessage":
		target := string(data["chat_id"])
		if (target != id && target != strconv.Quote(id)) || data["inline_message_id"] != nil || data["business_connection_id"] != nil {
			return nil, "", denied
		}
	default:
		return nil, "", denied
	}
	// Re-encode validated fields to prevent ambiguity from duplicate JSON keys.
	b, err = json.Marshal(data)
	return bytes.NewReader(b), "application/json", err
}

// The stock client writes chat_id first. Rebuild the form with one verified
// destination and copy only the stock media fields. A later duplicate chat_id
// can never reach Telegram, even in the middle of a streamed upload.
func privateUpload(src io.Reader, boundary, owner, media string) (io.Reader, string, error) {
	in := multipart.NewReader(src, boundary)
	first, err := in.NextPart()
	if err != nil || first.FormName() != "chat_id" || first.FileName() != "" {
		return nil, "", denied
	}
	value, err := readBounded(first, 32)
	if err != nil || string(value) != owner {
		return nil, "", denied
	}
	reader, writer := io.Pipe()
	out := multipart.NewWriter(writer)
	go func() {
		err := out.WriteField("chat_id", owner)
		for err == nil {
			part, nextErr := in.NextPart()
			if nextErr == io.EOF {
				err = out.Close()
				break
			}
			if nextErr != nil {
				err = nextErr
				break
			}
			name := part.FormName()
			if name != media && name != "caption" && name != "message_thread_id" {
				err = denied
				break
			}
			params := map[string]string{"name": name}
			if filename := part.FileName(); filename != "" {
				params["filename"] = filename
			}
			header := textproto.MIMEHeader{"Content-Disposition": {mime.FormatMediaType("form-data", params)}}
			if contentType := part.Header.Get("Content-Type"); contentType != "" {
				header.Set("Content-Type", contentType)
			}
			var dest io.Writer
			if dest, err = out.CreatePart(header); err == nil {
				_, err = io.Copy(dest, part)
			}
		}
		writer.CloseWithError(err)
	}()
	return reader, out.FormDataContentType(), nil
}
