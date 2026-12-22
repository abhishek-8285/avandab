package handlers

import (
	"net/http"
	"strings"
)

// isJSONRequest checks if the client asked for JSON.
func isJSONRequest(r *http.Request) bool {
	return strings.Contains(r.Header.Get("Accept"), "application/json") ||
		strings.Contains(r.Header.Get("Content-Type"), "application/json") ||
		r.URL.Query().Get("format") == "json"
}
