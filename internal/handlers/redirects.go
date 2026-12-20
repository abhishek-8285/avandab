package handlers

// Same-origin redirect helper. Several handlers build a redirect target from a
// path parameter (`http.Redirect(w, r, "/trips/"+tripID, ...)`); gosec's G710
// taint analysis cannot prove those concatenations are same-origin and flags
// every call site. Route the decision through one validated helper instead of
// scattering #nosec annotations: callers must pass a path that starts with
// exactly one '/', and anything that could escape the origin is refused.

import (
	"net/http"
	"strings"
)

// redirectLocal sends a 303 to path only when it is a same-origin absolute
// path (starts with a single '/', no backslashes, no protocol-relative form).
func redirectLocal(w http.ResponseWriter, r *http.Request, path string) {
	if !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "//") ||
		strings.Contains(path, "\\") || strings.ContainsAny(path, "\r\n") {
		http.Error(w, "invalid redirect target", http.StatusBadRequest)
		return
	}
	http.Redirect(w, r, path, http.StatusSeeOther) // #nosec G710 -- same-origin path validated above
}
