package notifications

import (
	"context"
	"errors"
	"testing"

	"transport-app/internal/shared/clock"
	"transport-app/internal/shared/id"
	"transport-app/internal/shared/ports"
)

type fakePushSender struct {
	calls []ports.NotificationMessage
}

func (f *fakePushSender) SendPush(_ context.Context, msg ports.NotificationMessage) error {
	f.calls = append(f.calls, msg)
	return nil
}

func TestNotificationService_SendPushDelegatesToProvider(t *testing.T) {
	svc := NewService(id.NewUUIDGenerator(), clock.NewRealClock())
	push := &fakePushSender{}
	svc.SetPushProvider(push)
	msg := ports.NotificationMessage{
		TenantID:  "tenant-1",
		Recipient: "driver-1",
		Subject:   "Trip Assigned",
		Body:      "New load",
		Type:      ports.NotificationTypePush,
	}
	if err := svc.SendPush(context.Background(), msg); err != nil {
		t.Fatalf("expected push to delegate to provider, got: %v", err)
	}
	if len(push.calls) != 1 || push.calls[0].Subject != "Trip Assigned" {
		t.Fatalf("expected provider to receive the message, got %+v", push.calls)
	}
}

func TestNotificationService_SendEmailAndInApp(t *testing.T) {
	svc := NewService(id.NewUUIDGenerator(), clock.NewRealClock())

	ctx := context.Background()

	emailMsg := ports.NotificationMessage{
		Recipient: "admin@flyfleet.io",
		Subject:   "Test Alert",
		Body:      "Email body test",
		Type:      ports.NotificationTypeEmail,
	}

	err := svc.SendEmail(ctx, emailMsg)
	if !errors.Is(err, ErrEmailNotConfigured) {
		t.Fatalf("unconfigured channel must fail honestly with ErrEmailNotConfigured, got: %v", err)
	}

	inAppMsg := ports.NotificationMessage{
		TenantID:  "tenant-1",
		UserID:    "user-1",
		Recipient: "user-1",
		Subject:   "In-App Welcome",
		Body:      "Welcome to FlyFleet",
		Type:      ports.NotificationTypeInApp,
	}

	err = svc.SendInApp(ctx, inAppMsg)
	if err != nil {
		t.Fatalf("expected nil error sending in-app notif, got: %v", err)
	}

	pushMsg := ports.NotificationMessage{
		TenantID:  "tenant-1",
		Recipient: "driver-1",
		Subject:   "Push Test",
		Body:      "Push body test",
		Type:      ports.NotificationTypePush,
	}
	if err := svc.SendPush(ctx, pushMsg); !errors.Is(err, ErrPushNotConfigured) {
		t.Fatalf("unconfigured push must fail honestly with ErrPushNotConfigured, got: %v", err)
	}
}
