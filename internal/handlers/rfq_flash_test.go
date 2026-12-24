package handlers

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"transport-app/internal/rfq"
)

func TestRFQHTTPStatus(t *testing.T) {
	cases := []struct {
		err  error
		want int
	}{
		{rfq.ErrNotFound, http.StatusNotFound},
		{rfq.ErrInvalidInput, http.StatusBadRequest},
		{rfq.ErrUnauthorized, http.StatusForbidden},
		{rfq.ErrRFQClosed, http.StatusConflict},
		{rfq.ErrBidDecided, http.StatusConflict},
		{rfq.ErrCounterExpired, http.StatusConflict},
		{rfq.ErrCounterNotPending, http.StatusConflict},
		{errors.New("db down"), http.StatusInternalServerError},
	}
	for _, tc := range cases {
		if got := rfqHTTPStatus(tc.err); got != tc.want {
			t.Errorf("rfqHTTPStatus(%v) = %d, want %d", tc.err, got, tc.want)
		}
	}
}

func TestFlashCookieRoundTrip(t *testing.T) {
	want := `Saved "MH12 AB 1234" — ₹15,000 (सफल)`
	rec := httptest.NewRecorder()
	http.SetCookie(rec, flashCookie("flash_success", want))
	http.SetCookie(rec, flashCookie("flash_error", `Bad value: "x"; y=z`))

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	for _, c := range rec.Result().Cookies() {
		req.AddCookie(c)
	}
	out := httptest.NewRecorder()
	got := readFlashCookies(req, out)
	if got.success != want {
		t.Errorf("flash_success = %q, want %q", got.success, want)
	}
	if got.error != `Bad value: "x"; y=z` {
		t.Errorf("flash_error = %q, want %q", got.error, `Bad value: "x"; y=z`)
	}
}
