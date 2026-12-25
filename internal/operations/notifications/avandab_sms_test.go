package notifications

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type avandabSMSCapture struct {
	path           string
	auth           string
	contentType    string
	idempotencyHdr string
	payload        struct {
		To             string `json:"to"`
		Text           string `json:"text"`
		SimSlot        *int   `json:"sim_slot"`
		IdempotencyKey string `json:"idempotency_key"`
	}
}

func newAvandabSMSSink(t *testing.T, cap *avandabSMSCapture, status int, body string, headers map[string]string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cap.path = r.URL.Path
		cap.auth = r.Header.Get("Authorization")
		cap.contentType = r.Header.Get("Content-Type")
		cap.idempotencyHdr = r.Header.Get("Idempotency-Key")
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &cap.payload)
		for k, v := range headers {
			w.Header().Set(k, v)
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestAvandabSMSSender_Delivers201And200Replay(t *testing.T) {
	t.Run("201 created with base url normalization", func(t *testing.T) {
		var cap avandabSMSCapture
		srv := newAvandabSMSSink(t, &cap, http.StatusCreated,
			`{"id":"msg_123","status":"sent","to":"+919876543210"}`, nil)

		sender := NewAvandabSMSSender(AvandabSMSConfig{
			BaseURL: srv.URL + "/",
			APIKey:  "gw-secret-key",
		})
		require.True(t, sender.Configured())

		err := sender.SendWithKey(context.Background(), "+919876543210", "OTP 482913", "otp-order-1042")
		require.NoError(t, err)
		assert.Equal(t, "/v1/sms", cap.path)
		assert.Equal(t, "Bearer gw-secret-key", cap.auth)
		assert.Equal(t, "application/json", cap.contentType)
		assert.Equal(t, "otp-order-1042", cap.idempotencyHdr)
		assert.Equal(t, "otp-order-1042", cap.payload.IdempotencyKey)
		assert.Equal(t, "+919876543210", cap.payload.To)
		assert.Equal(t, "OTP 482913", cap.payload.Text)
		assert.Nil(t, cap.payload.SimSlot)
	})

	t.Run("200 idempotent replay with sim_slot and full endpoint", func(t *testing.T) {
		var cap avandabSMSCapture
		srv := newAvandabSMSSink(t, &cap, http.StatusOK,
			`{"id":"msg_123","status":"sent"}`,
			map[string]string{"Idempotency-Replayed": "true"})

		sender := NewAvandabSMSSender(AvandabSMSConfig{
			BaseURL: srv.URL + "/v1/sms",
			APIKey:  "gw-secret-key",
			SimSlot: "1",
		})
		err := sender.SendWithKey(context.Background(), "9876543210", "Repeat ok", "key with spaces/!@#")
		require.NoError(t, err)
		assert.Equal(t, "/v1/sms", cap.path)
		require.NotNil(t, cap.payload.SimSlot)
		assert.Equal(t, 1, *cap.payload.SimSlot)
		assert.Equal(t, "key-with-spaces----", cap.payload.IdempotencyKey)
	})
}

func TestAvandabSMSSender_ValidationAndUnconfigured(t *testing.T) {
	unconf := NewAvandabSMSSender(AvandabSMSConfig{})
	assert.False(t, unconf.Configured())
	assert.ErrorIs(t, unconf.Send(context.Background(), "9876543210", "hi"), ErrSMSNotConfigured)

	sender := NewAvandabSMSSender(AvandabSMSConfig{APIKey: "k"})
	assert.ErrorContains(t, sender.Send(context.Background(), "  ", "hi"), "phone required")
	assert.ErrorContains(t, sender.Send(context.Background(), "9876543210", "  "), "message text required")
	assert.ErrorContains(t, sender.Send(context.Background(), "9876543210", strings.Repeat("a", 1601)), "1600")

	badSlot := NewAvandabSMSSender(AvandabSMSConfig{APIKey: "k", SimSlot: "abc"})
	assert.ErrorContains(t, badSlot.Send(context.Background(), "9876543210", "hi"), "SMS_GATEWAY_SIM_SLOT")

	negSlot := NewAvandabSMSSender(AvandabSMSConfig{APIKey: "k", SimSlot: "-1"})
	assert.ErrorContains(t, negSlot.Send(context.Background(), "9876543210", "hi"), "SMS_GATEWAY_SIM_SLOT")
}

func TestAvandabSMSSender_ErrorsAndNoSecretLeak(t *testing.T) {
	t.Run("401 unauthorized", func(t *testing.T) {
		var cap avandabSMSCapture
		srv := newAvandabSMSSink(t, &cap, http.StatusUnauthorized,
			`{"error":{"code":"unauthorized","message":"invalid api key"}}`, nil)
		sender := NewAvandabSMSSender(AvandabSMSConfig{BaseURL: srv.URL, APIKey: "super-secret-token"})
		err := sender.Send(context.Background(), "9876543210", "hi")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "status 401")
		assert.Contains(t, err.Error(), "unauthorized")
		assert.NotContains(t, err.Error(), "super-secret-token")
	})

	t.Run("429 rate limited includes retry-after", func(t *testing.T) {
		var cap avandabSMSCapture
		srv := newAvandabSMSSink(t, &cap, http.StatusTooManyRequests,
			`{"error":{"code":"rate_limited","message":"too many sends"}}`,
			map[string]string{"Retry-After": "12"})
		sender := NewAvandabSMSSender(AvandabSMSConfig{BaseURL: srv.URL, APIKey: "k"})
		err := sender.Send(context.Background(), "9876543210", "hi")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "429")
		assert.Contains(t, err.Error(), "retry-after 12s")
	})

	t.Run("200 with HTML body fails loudly", func(t *testing.T) {
		var cap avandabSMSCapture
		srv := newAvandabSMSSink(t, &cap, http.StatusOK, `<html>proxy error</html>`, nil)
		sender := NewAvandabSMSSender(AvandabSMSConfig{BaseURL: srv.URL, APIKey: "k"})
		err := sender.Send(context.Background(), "9876543210", "hi")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "unrecognized")
	})
}

func TestNewSMSSenderFromConfig_SelectsAvandab(t *testing.T) {
	sender := NewSMSSenderFromConfig(SMSConfig{
		Provider:       "avandab",
		AvandabBaseURL: "https://sms.avandab.com",
		AvandabAPIKey:  "gw-key",
		AvandabSimSlot: "0",
	})
	av, ok := sender.(*AvandabSMSSender)
	require.True(t, ok, "expected *AvandabSMSSender, got %T", sender)
	assert.True(t, SMSConfigured(sender))
	assert.Equal(t, "https://sms.avandab.com/v1/sms", av.endpoint)
}
