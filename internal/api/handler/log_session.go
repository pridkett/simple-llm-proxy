package handler

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"unicode"

	"github.com/pwagstro/simple_llm_proxy/internal/api/middleware"
)

// decodeSessionRequest consumes proxy-only session attribution before decoding
// the provider request. No dependency on body capture, routing affinity, or user.
// Precedence: header, top-level session_id/litellm_session_id, then metadata.
func decodeSessionRequest(req *http.Request, dst any, strict ...bool) (string, error) {
	var fields map[string]json.RawMessage
	decoder := json.NewDecoder(req.Body)
	if err := decoder.Decode(&fields); err != nil {
		return "", err
	}
	if len(strict) > 0 && strict[0] {
		var extra any
		if err := decoder.Decode(&extra); err != io.EOF {
			if err != nil {
				return "", err
			}
			return "", fmt.Errorf("request must contain a single JSON object")
		}
	}
	if fields == nil {
		return "", fmt.Errorf("request must be a JSON object")
	}
	candidates := []string{req.Header.Get("X-Session-ID")}
	consume := func(obj map[string]json.RawMessage) error {
		for _, key := range []string{"session_id", "litellm_session_id"} {
			if raw, ok := obj[key]; ok {
				var value string
				if err := json.Unmarshal(raw, &value); err != nil {
					return fmt.Errorf("%s must be a string", key)
				}
				candidates = append(candidates, value)
				delete(obj, key)
			}
		}
		return nil
	}
	if err := consume(fields); err != nil {
		return "", err
	}
	var metadata map[string]json.RawMessage
	if raw, ok := fields["metadata"]; ok && json.Unmarshal(raw, &metadata) == nil && metadata != nil {
		before := len(metadata)
		if err := consume(metadata); err != nil {
			return "", err
		}
		if len(metadata) != before {
			if len(metadata) == 0 {
				delete(fields, "metadata")
			} else {
				fields["metadata"], _ = json.Marshal(metadata)
			}
		}
	}
	var sessionID string
	for _, value := range candidates {
		if strings.ContainsFunc(value, unicode.IsControl) {
			return "", fmt.Errorf("session ID must contain no control characters")
		}
		value = strings.TrimSpace(value)
		if len(value) > 256 {
			return "", fmt.Errorf("session ID must be at most 256 bytes and contain no control characters")
		}
		if sessionID == "" {
			sessionID = value
		}
	}
	body, err := json.Marshal(fields)
	if err != nil {
		return "", err
	}
	if m := mockFrom(req.Context()); m != nil {
		if err := m.fingerprint(req, body, fields); err != nil {
			return sessionID, err
		}
	}
	if err := json.Unmarshal(body, dst); err != nil {
		return sessionID, err
	}
	if capture := middleware.MessageCaptureFromContext(req.Context()); capture != nil {
		capture.Input(fields)
	}
	return sessionID, nil
}
