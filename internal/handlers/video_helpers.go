package handlers

import "net/http"

// writeVideoError writes a JSON error body for the video telematics API.
func writeVideoError(w http.ResponseWriter, code int, msg string) {
	writeVideoJSON(w, code, map[string]string{"error": msg})
}
