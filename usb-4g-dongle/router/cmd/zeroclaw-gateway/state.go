package main

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"homelab/ufi-router/internal/telnyxkey"
)

const receiptFile = "gateway-state.json"

type operation struct {
	Route       string          `json:"route"`
	ID          string          `json:"idempotency_key"`
	Body        json.RawMessage `json:"body"`
	Started     time.Time       `json:"started"`
	AccountHash string          `json:"account_key_sha256,omitempty"`
	Outcome     string          `json:"outcome,omitempty"`
}

type receipt struct {
	GroupID  string     `json:"group_id,omitempty"`
	Unlisted bool       `json:"needs_inventory,omitempty"`
	KeyID    string     `json:"key_id,omitempty"`
	KeyHash  string     `json:"key_sha256,omitempty"`
	Pending  *operation `json:"pending,omitempty"`
}

func (p *provisioning) load() error {
	f, err := os.OpenFile(filepath.Join(p.dir.Name(), receiptFile), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return errors.New("cannot open the private gateway receipt")
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0077 != 0 || st.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return errors.New("the gateway receipt must be an owner-only regular file")
	}
	b, err := io.ReadAll(io.LimitReader(f, 8193))
	if err != nil || len(b) > 8192 || json.Unmarshal(b, &p.state) != nil {
		return errors.New("cannot read the private gateway receipt")
	}
	s := p.state
	if (s.GroupID != "" && !idPattern.MatchString(s.GroupID)) || (s.KeyID != "" && (s.GroupID == "" || !idPattern.MatchString(s.KeyID) || len(s.KeyHash) != 64)) ||
		(s.Pending != nil && (!idPattern.MatchString(s.Pending.ID) || s.Pending.Started.IsZero() || len(s.Pending.Body) == 0 ||
			!((s.Pending.Route == "token_groups" && s.GroupID == "") || (s.Pending.Route == "token_keys" && s.GroupID != "" && s.KeyID == "")))) ||
		(s.GroupID == "" && s.Pending == nil) {
		return errors.New("the private gateway receipt is incomplete")
	}
	return nil
}

func (p *provisioning) save() error {
	b, err := json.Marshal(p.state)
	if err != nil {
		return errors.New("cannot serialize the gateway receipt")
	}
	return p.writeFile(receiptFile, append(b, '\n'), true)
}

// Keep every idempotency record durable before using it. A hard link creates a
// new secret atomically and refuses to replace an existing credential.
func (p *provisioning) writeFile(name string, b []byte, replace bool) error {
	tmp, err := os.CreateTemp(p.dir.Name(), ".gateway-tmp-*")
	if err != nil {
		return errors.New("cannot prepare the private gateway file")
	}
	defer os.Remove(tmp.Name())
	if err = tmp.Chmod(0600); err == nil {
		_, err = tmp.Write(b)
	}
	if err == nil {
		err = tmp.Sync()
	}
	closeErr := tmp.Close()
	if err != nil || closeErr != nil {
		return errors.New("cannot flush the private gateway file")
	}
	dst := filepath.Join(p.dir.Name(), name)
	if replace {
		err = os.Rename(tmp.Name(), dst)
	} else {
		err = os.Link(tmp.Name(), dst)
		if err == nil {
			err = os.Remove(tmp.Name())
		}
	}
	if err != nil || p.dir.Sync() != nil {
		return errors.New("cannot commit the private gateway file")
	}
	return nil
}

func (p *provisioning) create(route string, payload any, checkedInventory bool) (*resource, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, errors.New("cannot prepare the gateway policy")
	}
	op := p.state.Pending
	if op != nil {
		if op.Route != route || !bytes.Equal(body, op.Body) {
			return nil, errors.New("a different gateway create is pending. Retry with its original budget and group")
		}
		age := time.Since(op.Started)
		if age < 0 {
			return nil, errClock
		}
		if age >= 24*time.Hour {
			if checkedInventory && op.Outcome == "serving_unavailable" {
				op = nil
			} else {
				return nil, errors.New("the pending create is outside Telnyx's 24-hour idempotency window. Review the account inventory before sending another create")
			}
		}
	}
	if op == nil {
		var u [16]byte
		if _, err = rand.Read(u[:]); err != nil {
			return nil, errors.New("cannot generate an idempotency key")
		}
		u[6] = u[6]&0x0f | 0x40
		u[8] = u[8]&0x3f | 0x80
		id := fmt.Sprintf("%x-%x-%x-%x-%x", u[0:4], u[4:6], u[6:8], u[8:10], u[10:])
		op = &operation{Route: route, ID: id, Body: body, Started: time.Now().UTC(), AccountHash: tokenHash(p.account), Outcome: "sending"}
		p.state.Pending = op
	} else if op.Outcome == "serving_unavailable" {
		op.Outcome = "sending"
	} else {
		op.Outcome = "uncertain"
	}
	if err = p.save(); err != nil {
		return nil, err
	}
	var result struct{ Data resource }
	err = exchange(p.http, "management POST", "POST", management+route, p.account, op.Body, op.ID, &result)
	var h *httpFailure
	if op.Outcome == "sending" && errors.As(err, &h) && h.status == 503 && h.code == "serving_unavailable" {
		op.Outcome = "serving_unavailable"
		if saveErr := p.save(); saveErr != nil {
			return nil, saveErr
		}
	}
	return &result.Data, err
}

func existingToken(path string) (string, error) {
	_, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	token := telnyxkey.Read(path)
	if err != nil || !scopedPattern.MatchString(token) {
		return "", errors.New("the existing scoped-key file must contain a valid private assignment")
	}
	return token, nil
}

// The API gives out the secret once. Write it privately before saving its
// metadata, then link it into place. After a crash the key ID from the API or
// the receipt identifies the same private file. The receipt contains no token.
func (p *provisioning) stageIssued(r *resource, staged string) (string, error) {
	name := ".gateway-issued-" + r.ID + ".env"
	path := filepath.Join(p.dir.Name(), name)
	issued, err := existingToken(path)
	if err != nil {
		return "", err
	}
	if r.Token != "" {
		if p.state.Pending == nil || p.state.Pending.Route != "token_keys" || !scopedPattern.MatchString(r.Token) || (issued != "" && issued != r.Token) {
			return "", errors.New("unexpected service-key create receipt")
		}
		if issued == "" {
			if err = p.writeFile(name, []byte(envField+r.Token+"\n"), false); err != nil {
				return "", err
			}
			issued = r.Token
		}
	}
	if p.state.KeyID == "" {
		if issued == "" || p.state.Pending == nil || p.state.Pending.Route != "token_keys" {
			return "", errSecret
		}
		p.state.KeyID, p.state.KeyHash, p.state.Pending = r.ID, tokenHash(issued), nil
		if err = p.save(); err != nil {
			return "", err
		}
	}
	if issued != "" && tokenHash(issued) != p.state.KeyHash {
		return "", errors.New("the saved receipt conflicts with the privately issued key")
	}
	if staged == "" {
		if issued == "" {
			return "", errSecret
		}
		if err = os.Link(path, filepath.Join(p.dir.Name(), stageFile)); err != nil || p.dir.Sync() != nil {
			return "", errors.New("cannot install the issued service key")
		}
		staged = issued
	}
	if issued != "" {
		if err = os.Remove(path); err != nil || p.dir.Sync() != nil {
			return "", errors.New("cannot finish installing the private service key")
		}
	}
	return staged, nil
}
