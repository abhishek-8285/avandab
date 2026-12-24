package handlers

import (
	"net/http"
	"net/url"
)

func flashCookie(name, value string) *http.Cookie {
	return &http.Cookie{
		Name: name, Value: url.QueryEscape(value), Path: "/",
		HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode, MaxAge: 5,
	}
}

type flashPair struct{ success, error string }

func decodeFlashValue(raw string) string {
	if v, err := url.QueryUnescape(raw); err == nil {
		return v
	}
	return raw
}

func readFlashCookies(r *http.Request, w http.ResponseWriter) flashPair {
	var f flashPair
	if c, err := r.Cookie("flash_success"); err == nil && c.Value != "" {
		f.success = decodeFlashValue(c.Value)
		http.SetCookie(w, &http.Cookie{Name: "flash_success", Value: "", Path: "/", HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode, MaxAge: -1})
	}
	if c, err := r.Cookie("flash_error"); err == nil && c.Value != "" {
		f.error = decodeFlashValue(c.Value)
		http.SetCookie(w, &http.Cookie{Name: "flash_error", Value: "", Path: "/", HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode, MaxAge: -1})
	}
	return f
}
