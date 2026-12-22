package payrequest

import (
	"context"
	"database/sql"
	"time"
)

// CadenceResult is returned to the sweep trigger and persisted nowhere new:
// the collection run already records the sweep itself.
type CadenceResult struct {
	Enabled    bool `json:"enabled"`
	Scanned    int  `json:"scanned"`
	Queued     int  `json:"queued"`
	Duplicates int  `json:"duplicates"`
	Resolved   int  `json:"resolved"`
	Skipped    int  `json:"skipped"`
	Errors     int  `json:"errors"`
}

// RunCadence reviews the tenant's unpaid invoices and queues the before-due,
// on-due and overdue requests. It is intentionally idempotent: Send's
// invoice+channel+day key makes a second sweep the same day a no-op.
func (s *Service) RunCadence(ctx context.Context, baseURL string, now time.Time) (CadenceResult, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	settings, err := s.Settings(ctx)
	if err != nil {
		return CadenceResult{}, err
	}
	res := CadenceResult{Enabled: settings.Enabled}
	if !settings.Enabled {
		return res, nil
	}
	tenant, err := tenantFrom(ctx)
	if err != nil {
		return res, err
	}

	type pending struct {
		id     string
		status string
		due    sql.NullString
	}
	var list []pending
	err = func() error {
		rows, err := s.db.QueryContext(ctx, `SELECT id, payment_status, due_date
			FROM invoices
			WHERE tenant_id = $1 AND due_date IS NOT NULL
			  AND (payment_status = 'paid' OR COALESCE(paid_amount, 0) < total)
			ORDER BY due_date ASC LIMIT 500`, tenant)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var p pending
			if err := rows.Scan(&p.id, &p.status, &p.due); err != nil {
				return err
			}
			list = append(list, p)
		}
		return rows.Err()
	}()
	if err != nil {
		return res, err
	}
	res.Scanned = len(list)

	for _, p := range list {
		if p.status == "paid" {
			if err := s.ResolvePaid(ctx, p.id); err == nil {
				res.Resolved++
			}
			continue
		}
		due := parseTime(p.due)
		if due == nil {
			res.Skipped++
			continue
		}
		trigger := cadenceTrigger(*due, now, settings)
		if trigger == "" {
			res.Skipped++
			continue
		}
		for _, channel := range settings.Channels {
			out, err := s.Send(ctx, SendInput{
				InvoiceID: p.id,
				Channel:   channel,
				Trigger:   trigger,
				BaseURL:   baseURL,
				Now:       now,
			})
			switch {
			case err != nil:
				res.Errors++
			case out.Duplicate:
				res.Duplicates++
			default:
				res.Queued++
			}
		}
	}
	return res, nil
}

// cadenceTrigger maps the due-date distance to a trigger. On-due wins when
// before-due is configured as 0, and overdue fires on every cadence day.
func cadenceTrigger(due, now time.Time, st Settings) string {
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	d := time.Date(due.Year(), due.Month(), due.Day(), 0, 0, 0, 0, time.UTC)
	diff := int(d.Sub(today).Hours() / 24)
	switch {
	case diff == 0:
		return TriggerOnDue
	case diff == st.BeforeDueDays && diff > 0:
		return TriggerBeforeDue
	case diff < 0 && st.OverdueCadenceDays > 0 && (-diff)%st.OverdueCadenceDays == 0:
		return TriggerOverdue
	}
	return ""
}
