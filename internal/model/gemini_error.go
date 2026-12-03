package model

import (
	"encoding/json"
	"net/http"
	"strings"
)

func IsGeminiPath(path string) bool { return strings.HasPrefix(path, "/v1beta/") }

func WriteGeminiError(w http.ResponseWriter, err *ProxyError) {
	if len(err.RawBody) == 0 {
		status := map[int]string{400: "INVALID_ARGUMENT", 401: "UNAUTHENTICATED", 403: "PERMISSION_DENIED", 404: "NOT_FOUND", 413: "RESOURCE_EXHAUSTED", 429: "RESOURCE_EXHAUSTED", 500: "INTERNAL", 502: "UNAVAILABLE", 503: "UNAVAILABLE", 504: "DEADLINE_EXCEEDED"}[err.StatusCode]
		if status == "" {
			status = "UNKNOWN"
		}
		copy := *err
		copy.RawBody, _ = json.Marshal(map[string]any{"error": map[string]any{"code": err.StatusCode, "status": status, "message": err.Message}})
		err = &copy
	}
	WriteError(w, err)
}
