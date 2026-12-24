package notifications

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sync"
	"time"

	"transport-app/internal/shared/ports"
)

// ErrPushNotConfigured reports that no push channel is wired, so nothing was sent.
var ErrPushNotConfigured = errors.New("push notification channel not configured")

type Notification struct {
	ID        string    `json:"id"`
	TenantID  string    `json:"tenant_id"`
	UserID    string    `json:"user_id"`
	Type      string    `json:"type"`
	Recipient string    `json:"recipient"`
	Subject   string    `json:"subject"`
	Body      string    `json:"body"`
	Read      bool      `json:"read"`
	CreatedAt time.Time `json:"created_at"`
}

type pushSender interface {
	SendPush(ctx context.Context, msg ports.NotificationMessage) error
}

type Service struct {
	mu         sync.Mutex
	inAppStore map[string][]Notification
	email      EmailSender
	sms        SMSSender
	push       pushSender
	idGen      ports.IDGenerator
	clock      ports.Clock
}

const maxInAppPerKey = 100

func NewService(idGen ports.IDGenerator, clock ports.Clock) *Service {
	return &Service{
		inAppStore: make(map[string][]Notification),
		idGen:      idGen,
		clock:      clock,
	}
}

// NewServiceWithChannels wires real delivery adapters. Pass nil for a channel
// to keep it unconfigured — its Send then fails honestly instead of faking
// success.
func NewServiceWithChannels(email EmailSender, sms SMSSender, idGen ports.IDGenerator, clock ports.Clock) *Service {
	return &Service{
		inAppStore: make(map[string][]Notification),
		email:      email,
		sms:        sms,
		idGen:      idGen,
		clock:      clock,
	}
}

// EmailConfigured reports whether real SMTP delivery is wired.
func (s *Service) EmailConfigured() bool {
	e, ok := s.email.(interface{ Configured() bool })
	return ok && e.Configured()
}

// SMSConfigured reports whether real SMS delivery is wired.
func (s *Service) SMSConfigured() bool {
	x, ok := s.sms.(interface{ Configured() bool })
	return ok && x.Configured()
}

func (s *Service) SendEmail(ctx context.Context, msg ports.NotificationMessage) error {
	if s.email == nil {
		log.Printf("[NOTIFICATION:EMAIL:UNCONFIGURED] To: %s | Subject: %s", msg.Recipient, msg.Subject)
		return ErrEmailNotConfigured
	}
	return s.email.Send(ctx, msg.Recipient, msg.Subject, msg.Body)
}

func (s *Service) SendInApp(ctx context.Context, msg ports.NotificationMessage) error {
	// notif_ ids come from the injected IDGenerator — never clock-derived
	// (coarse clocks repeat inside one tick; see docs/10 §7.4). GenerateUUID,
	// not GenerateDisplayID: the latter truncates to 32 bits, which collides
	// by the birthday bound at ~77k rows.
	notif := Notification{
		ID:        "notif_" + s.idGen.GenerateUUID(),
		TenantID:  msg.TenantID,
		UserID:    msg.UserID,
		Type:      string(ports.NotificationTypeInApp),
		Recipient: msg.Recipient,
		Subject:   msg.Subject,
		Body:      msg.Body,
		Read:      false,
		CreatedAt: s.clock.Now(),
	}

	key := msg.UserID
	if key == "" {
		key = msg.TenantID
	}

	s.mu.Lock()
	if len(s.inAppStore[key]) >= maxInAppPerKey {
		s.inAppStore[key] = s.inAppStore[key][1:]
	}
	s.inAppStore[key] = append(s.inAppStore[key], notif)
	s.mu.Unlock()

	log.Printf("[NOTIFICATION:IN_APP] User/Tenant: %s | Subject: %s", key, msg.Subject)
	return nil
}

func (s *Service) SendSMS(ctx context.Context, msg ports.NotificationMessage) error {
	if s.sms == nil {
		return ErrSMSNotConfigured
	}
	return s.sms.Send(ctx, msg.Recipient, msg.Body)
}

func (s *Service) SendPush(ctx context.Context, msg ports.NotificationMessage) error {
	if s.push == nil {
		return ErrPushNotConfigured
	}
	return s.push.SendPush(ctx, msg)
}

// SetPushProvider wires the push channel (e.g. FCM). Call before serving.
func (s *Service) SetPushProvider(push pushSender) {
	s.push = push
}

func (s *Service) SendWebhook(ctx context.Context, msg ports.NotificationMessage) error {
	return fmt.Errorf("webhook notification channel not configured yet")
}

var _ ports.NotificationService = (*Service)(nil)
