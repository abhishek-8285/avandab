package handlers

import "testing"

import "transport-app/internal/telemetry"

const (
	testDeviceToken  = "test-device-token"
	testDevicePepper = "test-device-pepper"
)

func TestValidateDeviceToken(t *testing.T) {
	hash := telemetry.HashDeviceToken(testDevicePepper, testDeviceToken)
	if !telemetry.ValidateDeviceToken(testDevicePepper, testDeviceToken, &hash) {
		t.Fatal("matching token must validate")
	}
	if telemetry.ValidateDeviceToken(testDevicePepper, "wrong", &hash) {
		t.Fatal("wrong token must not validate")
	}
	if telemetry.ValidateDeviceToken(testDevicePepper, testDeviceToken, nil) {
		t.Fatal("missing stored secret must fail closed")
	}
}
