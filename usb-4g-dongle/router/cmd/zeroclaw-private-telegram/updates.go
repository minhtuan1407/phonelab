package main

import (
	"encoding/json"
	"io"
	"strconv"
)

type telegramUser struct{ ID int64 }

type telegramMessage struct {
	From telegramUser
	Chat struct {
		ID             int64
		Type           string
		DirectMessages bool `json:"is_direct_messages"`
	}
	SenderChat json.RawMessage `json:"sender_chat"`
	Business   json.RawMessage `json:"business_connection_id"`
}

func (m *telegramMessage) privateChat(owner int64) bool {
	return m.Chat.Type == "private" && m.Chat.ID == owner && !m.Chat.DirectMessages && m.SenderChat == nil && m.Business == nil
}

func (p *relay) knownCallback(id string) bool {
	if id == "" {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, known := range p.callbacks {
		if known == id {
			return true
		}
	}
	return false
}

func (p *relay) privateUpdates(r io.Reader) ([]byte, error) {
	body, err := readBounded(r, 8<<20)
	var batch struct {
		OK        bool                         `json:"ok"`
		ErrorCode int                          `json:"error_code,omitempty"`
		Result    []map[string]json.RawMessage `json:"result"`
	}
	if err != nil || json.Unmarshal(body, &batch) != nil {
		return nil, denied
	}
	if !batch.OK && batch.ErrorCode >= 400 && batch.ErrorCode < 600 {
		return pollError(batch.ErrorCode), nil
	}
	if !batch.OK || batch.Result == nil {
		return nil, denied
	}
	var callbacks []string
	for i, event := range batch.Result {
		var updateID *int64
		if json.Unmarshal(event["update_id"], &updateID) != nil || updateID == nil || *updateID < 0 {
			return nil, denied
		}
		if len(event) == 2 {
			var m telegramMessage
			if json.Unmarshal(event["message"], &m) == nil && m.privateChat(p.owner) && m.From.ID == p.owner {
				continue
			}
			var cb struct {
				ID      string
				From    telegramUser
				Message telegramMessage
				Inline  json.RawMessage `json:"inline_message_id"`
			}
			if json.Unmarshal(event["callback_query"], &cb) == nil && cb.ID != "" && len(cb.ID) <= 256 &&
				cb.Inline == nil && cb.From.ID == p.owner && cb.Message.privateChat(p.owner) {
				callbacks = append(callbacks, cb.ID)
				continue
			}
		}
		// ZeroClaw permanently skips empty updates and acknowledges their IDs.
		// Dropping the IDs would repeat an all-group batch indefinitely.
		batch.Result[i] = map[string]json.RawMessage{"update_id": event["update_id"]}
	}
	p.mu.Lock()
	for _, id := range callbacks {
		p.callbacks[p.next] = id
		p.next = (p.next + 1) % len(p.callbacks)
	}
	p.mu.Unlock()
	return json.Marshal(batch)
}

func pollError(code int) []byte {
	return []byte(`{"ok":false,"error_code":` + strconv.Itoa(code) + `,"description":"Telegram polling request failed"}`)
}
