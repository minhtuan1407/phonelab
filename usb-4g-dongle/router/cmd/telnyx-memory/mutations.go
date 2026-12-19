package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

type receipt struct {
	OperationID string `json:"operation_id"`
	SourceID    string `json:"source_id"`
	Profile     string `json:"profile_id"`
}

var errUnknownWrite = errors.New("The write outcome is unknown. Check recall or list later. Do not submit the fact again automatically.")

func (a account) remember(ctx context.Context, text string) (any, error) {
	var reply struct {
		Data receipt `json:"data"`
	}
	// A client timeout can occur after Telnyx has accepted the request. Never
	// replay a POST here, even when the receipt was lost or malformed.
	err := a.request(ctx, "POST", profilePath+"/remember", object{"text": text}, 202, &reply)
	if err != nil {
		var status providerStatus
		if errors.As(err, &status) && status >= 400 && status < 500 && status != 408 {
			return nil, err
		}
		return nil, errUnknownWrite
	}
	r := reply.Data
	if r.Profile != "owner" || !a.validID(r.OperationID) {
		return nil, errUnknownWrite
	}
	if !a.validID(r.SourceID) {
		r.SourceID = ""
	}
	return a.operation(ctx, r, text)
}

func (a account) operation(ctx context.Context, r receipt, submittedText string) (any, error) {
	result := object{"status": "unconfirmed", "operation_id": r.OperationID}
	if r.SourceID != "" {
		result["source_id"] = r.SourceID
	}
	result["next"] = "Check remember with this operation_id and the source_id from the same receipt when available. Do not resubmit the text."
	for poll := 0; poll < 4; poll++ {
		if poll != 0 {
			select {
			case <-ctx.Done():
				return result, nil
			case <-time.After(a.pollDelay):
			}
		}
		var reply struct {
			Data struct {
				ID      string `json:"operation_id"`
				Status  string `json:"status"`
				Profile string `json:"profile_id"`
			} `json:"data"`
		}
		err := a.request(ctx, "GET", "/operations/"+r.OperationID, nil, 200, &reply)
		if err != nil || reply.Data.ID != r.OperationID || (reply.Data.Profile != "" && reply.Data.Profile != "owner") {
			return result, nil
		}
		switch reply.Data.Status {
		case "completed":
			return a.completedWrite(ctx, r, result, submittedText), nil
		case "failed", "cancelled":
			return nil, fmt.Errorf("Remember operation %s %s.", r.OperationID, reply.Data.Status)
		case "pending", "processing":
			result["status"] = reply.Data.Status
		default:
			result["status"] = "unconfirmed"
			return result, nil
		}
	}
	return result, nil
}

var errNotSingle = errors.New("This entry cannot be forgotten individually. Use the direct fact's memory_id or the source_id from remember. Session and derived memories are ineligible.")

// Telnyx can finish an operation while extracting zero facts. A successful
// operation lookup alone establishes processing, not the existence of a fact.
func (a account) completedWrite(ctx context.Context, r receipt, result object, submittedText string) object {
	result["status"] = "processed"
	result["next"] = "Processing finished. Use recall or list to verify the fact. Do not resubmit the text."
	if r.SourceID == "" {
		return result
	}
	source, err := a.readFactSource(ctx, r.SourceID)
	if err != nil || !boundedLine(source.text, factLimit) || (submittedText != "" && source.text != submittedText) {
		return result
	}
	if submittedText == "" {
		// The operation endpoint omits its source ID. A later caller can mix
		// two genuine receipts, so this count describes only the supplied source.
		result["observed_source_memory_count"] = source.count
		result["next"] = "The operation finished. The count describes the supplied source independently. Use recall or list to confirm the intended fact."
		return result
	}
	result["memory_count"] = source.count
	if source.count == 0 {
		result["status"] = "completed_no_facts"
		result["next"] = "The owner source currently has zero extracted memories. Check again later using the same operation_id and source_id or use recall or list. Its exact source_id can be forgotten. Do not resubmit the text."
	} else {
		result["status"] = "stored"
		delete(result, "next")
	}
	return result
}

type factSource struct {
	text  string
	count int
}

func (a account) readFactSource(ctx context.Context, id string) (factSource, error) {
	var reply struct {
		Data struct {
			ID      string          `json:"id"`
			Session json.RawMessage `json:"session_id"`
			Count   *int            `json:"memory_count"`
			Content json.RawMessage `json:"content"`
		} `json:"data"`
	}
	if err := a.request(ctx, "GET", profilePath+"/sources/"+id, nil, 200, &reply); err != nil {
		return factSource{}, err
	}
	d := reply.Data
	var text string
	// An omitted session_id is ambiguous. A remembered source has an
	// explicit JSON null session_id and a nonempty string for its content.
	if d.ID != id || !bytes.Equal(d.Session, []byte("null")) || d.Count == nil || *d.Count < 0 ||
		json.Unmarshal(d.Content, &text) != nil || strings.TrimSpace(text) == "" {
		return factSource{}, errNotSingle
	}
	return factSource{text: text, count: *d.Count}, nil
}

func (a account) forget(ctx context.Context, memoryID, sourceID string) (any, error) {
	if memoryID != "" {
		var m struct {
			Data struct {
				ID      string          `json:"id"`
				Source  string          `json:"source_id"`
				Kind    string          `json:"kind"`
				Derived json.RawMessage `json:"derived_from"`
			} `json:"data"`
		}
		err := a.request(ctx, "GET", profilePath+"/memories/"+memoryID, nil, 200, &m)
		if errors.Is(err, providerStatus(404)) {
			return object{"status": "absent", "memory_id": memoryID}, nil
		}
		if err != nil {
			return nil, err
		}
		d := m.Data
		if d.ID != memoryID || !a.validID(d.Source) || strings.EqualFold(d.Kind, "derived") ||
			(len(d.Derived) != 0 && !bytes.Equal(d.Derived, []byte("null"))) {
			return nil, errNotSingle
		}
		sourceID = d.Source
	}
	source, err := a.readFactSource(ctx, sourceID)
	if errors.Is(err, providerStatus(404)) {
		return object{"status": "absent", "source_id": sourceID}, nil
	}
	if err != nil {
		return nil, err
	}
	if source.count > 1 || (source.count == 0 && (memoryID != "" || !boundedLine(source.text, factLimit))) {
		return nil, errNotSingle
	}
	var report struct {
		Data struct {
			Profile string `json:"profile_id"`
			Source  string `json:"source_id"`
			Deleted *int   `json:"memories_deleted"`
		} `json:"data"`
	}
	err = a.request(ctx, "DELETE", profilePath+"/sources/"+sourceID, nil, 200, &report)
	if errors.Is(err, providerStatus(404)) {
		return object{"status": "absent", "source_id": sourceID}, nil
	}
	if err != nil || report.Data.Profile != "owner" || report.Data.Source != sourceID || report.Data.Deleted == nil || *report.Data.Deleted < 0 {
		return nil, fmt.Errorf("Deletion outcome is unconfirmed. Use list to check, or repeat forget with exact source_id %s.", sourceID)
	}
	return object{"status": "forgotten", "source_id": sourceID, "memories_deleted": *report.Data.Deleted}, nil
}
