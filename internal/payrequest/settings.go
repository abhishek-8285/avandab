package payrequest

import (
	"context"
	"fmt"
	"strconv"
	"strings"
)

// company_config keys. Defaults apply when a tenant has no row, so a fresh
// tenant is gated off until an admin opts in.
const (
	KeyEnabled      = "payment_request.enabled"
	KeyBeforeDue    = "payment_request.before_due_days"
	KeyOverdue      = "payment_request.overdue_cadence_days"
	KeyChannels     = "payment_request.channels"
	DefaultChannels = "email,whatsapp"
)

// Settings is the per-tenant cadence configuration.
type Settings struct {
	Enabled            bool     `json:"enabled"`
	BeforeDueDays      int      `json:"before_due_days"`
	OverdueCadenceDays int      `json:"overdue_cadence_days"`
	Channels           []string `json:"channels"`
}

// DefaultSettings is the zero-config behaviour: automation off, manual send
// still available, a gentle 3-day pre-due and 7-day overdue cadence.
func DefaultSettings() Settings {
	return Settings{
		Enabled:            false,
		BeforeDueDays:      3,
		OverdueCadenceDays: 7,
		Channels:           []string{ChannelEmail, ChannelWhatsApp},
	}
}

func (s Settings) Validate() error {
	if s.BeforeDueDays < 0 || s.BeforeDueDays > 30 {
		return fmt.Errorf("payrequest: before_due_days must be 0..30")
	}
	if s.OverdueCadenceDays < 1 || s.OverdueCadenceDays > 30 {
		return fmt.Errorf("payrequest: overdue_cadence_days must be 1..30")
	}
	if len(s.Channels) == 0 {
		return fmt.Errorf("payrequest: at least one channel required")
	}
	for _, ch := range s.Channels {
		if !validChannel(ch) {
			return fmt.Errorf("payrequest: unknown channel %q", ch)
		}
	}
	return nil
}

func (s Settings) channelList() string { return strings.Join(s.Channels, ",") }

// Settings reads the tenant configuration, falling back to defaults.
func (s *Service) Settings(ctx context.Context) (Settings, error) {
	tenant, err := tenantFrom(ctx)
	if err != nil {
		return Settings{}, err
	}
	out := DefaultSettings()
	rows, err := s.db.QueryContext(ctx, `SELECT key, value FROM company_config
		WHERE tenant_id = $1 AND key IN ($2, $3, $4, $5)`,
		tenant, KeyEnabled, KeyBeforeDue, KeyOverdue, KeyChannels)
	if err != nil {
		return Settings{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var key, value string
		if err := rows.Scan(&key, &value); err != nil {
			return Settings{}, err
		}
		switch key {
		case KeyEnabled:
			out.Enabled = value == "true" || value == "1"
		case KeyBeforeDue:
			if n, err := strconv.Atoi(value); err == nil {
				out.BeforeDueDays = n
			}
		case KeyOverdue:
			if n, err := strconv.Atoi(value); err == nil {
				out.OverdueCadenceDays = n
			}
		case KeyChannels:
			if chs := splitChannels(value); len(chs) > 0 {
				out.Channels = chs
			}
		}
	}
	return out, rows.Err()
}

func splitChannels(v string) []string {
	var out []string
	for _, part := range strings.Split(v, ",") {
		if p := strings.TrimSpace(part); validChannel(p) {
			out = append(out, p)
		}
	}
	return out
}

// SaveSettings validates and upserts the configuration for the tenant.
func (s *Service) SaveSettings(ctx context.Context, in Settings) error {
	tenant, err := tenantFrom(ctx)
	if err != nil {
		return err
	}
	if err := in.Validate(); err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	pairs := [][2]string{
		{KeyEnabled, strconv.FormatBool(in.Enabled)},
		{KeyBeforeDue, strconv.Itoa(in.BeforeDueDays)},
		{KeyOverdue, strconv.Itoa(in.OverdueCadenceDays)},
		{KeyChannels, in.channelList()},
	}
	for _, kv := range pairs {
		if _, err := tx.ExecContext(ctx, `INSERT INTO company_config (tenant_id, key, value, updated_at)
			VALUES ($1, $2, $3, CURRENT_TIMESTAMP)
			ON CONFLICT (tenant_id, key) DO UPDATE
			SET value = excluded.value, updated_at = CURRENT_TIMESTAMP`,
			tenant, kv[0], kv[1]); err != nil {
			return err
		}
	}
	return tx.Commit()
}
