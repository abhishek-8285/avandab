package domain

import (
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// --- Batch state machine -----------------------------------------------------

func TestBatchStatus_CanTransitionTo(t *testing.T) {
	cases := []struct {
		name string
		from BatchStatus
		to   BatchStatus
		ok   bool
	}{
		{"draft to pending", BatchDraft, BatchPendingApproval, true},
		{"draft cannot jump to approved", BatchDraft, BatchApproved, false},
		{"pending to approved", BatchPendingApproval, BatchApproved, true},
		{"pending to rejected", BatchPendingApproval, BatchRejected, true},
		{"pending cannot process", BatchPendingApproval, BatchProcessing, false},
		{"approved to processing", BatchApproved, BatchProcessing, true},
		{"approved to failed", BatchApproved, BatchFailed, true},
		{"processing to paid", BatchProcessing, BatchPaid, true},
		{"processing to failed", BatchProcessing, BatchFailed, true},
		{"paid is terminal", BatchPaid, BatchProcessing, false},
		{"rejected is terminal", BatchRejected, BatchApproved, false},
		// failed is retryable or releasable, never paid directly
		{"failed retry", BatchFailed, BatchProcessing, true},
		{"failed reject", BatchFailed, BatchRejected, true},
		{"failed cannot jump to paid", BatchFailed, BatchPaid, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.from.CanTransitionTo(tc.to)
			if tc.ok {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, ErrBatchIllegalTransition)
			}
		})
	}
}

func TestBatchStatus_CanTransitionTo_SameStateIsIdempotent(t *testing.T) {
	for _, s := range []BatchStatus{BatchDraft, BatchPendingApproval, BatchApproved, BatchProcessing, BatchPaid, BatchFailed, BatchRejected} {
		assert.NoError(t, s.CanTransitionTo(s), "no-op on %s", s)
	}
}

func TestBatchStatus_DBStatus(t *testing.T) {
	// pending and approved share the DB value 'submitted'; submitted_at
	// discriminates them, so the CHECK constraint never sees the domain names.
	assert.Equal(t, "submitted", BatchPendingApproval.DBStatus())
	assert.Equal(t, "submitted", BatchApproved.DBStatus())
	assert.Equal(t, "cancelled", BatchRejected.DBStatus())
	assert.Equal(t, "processing", BatchProcessing.DBStatus())
	assert.Equal(t, "paid", BatchPaid.DBStatus())
	assert.Equal(t, "failed", BatchFailed.DBStatus())
	assert.Equal(t, "draft", BatchDraft.DBStatus())
}

func TestBatchStatusFromDB(t *testing.T) {
	ts := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	assert.Equal(t, BatchDraft, BatchStatusFromDB("draft", nil))
	assert.Equal(t, BatchPendingApproval, BatchStatusFromDB("submitted", nil), "submitted without timestamp awaits approval")
	assert.Equal(t, BatchApproved, BatchStatusFromDB("submitted", &ts), "submitted with timestamp is approved")
	assert.Equal(t, BatchRejected, BatchStatusFromDB("cancelled", nil))
	assert.Equal(t, BatchProcessing, BatchStatusFromDB("processing", nil))
	assert.Equal(t, BatchProcessing, BatchStatusFromDB("partially_paid", nil))
	assert.Equal(t, BatchPaid, BatchStatusFromDB("paid", nil))
	assert.Equal(t, BatchFailed, BatchStatusFromDB("failed", nil))
	assert.Equal(t, BatchStatus("weird"), BatchStatusFromDB("weird", nil), "unknown status passes through")
}

func TestBatchStatus_RoundTripThroughDB(t *testing.T) {
	ts := time.Now()
	for _, s := range []BatchStatus{BatchDraft, BatchPendingApproval, BatchApproved, BatchRejected, BatchProcessing, BatchPaid, BatchFailed} {
		var submittedAt *time.Time
		if s == BatchApproved {
			submittedAt = &ts
		} else if s == BatchPendingApproval {
			submittedAt = nil
		}
		assert.Equal(t, s, BatchStatusFromDB(s.DBStatus(), submittedAt), "round trip %s", s)
	}
}

// --- Money conversions -------------------------------------------------------

func TestPaiseRupeesConversions(t *testing.T) {
	assert.Equal(t, int64(12345), PaiseFromRupees(123.45))
	assert.Equal(t, int64(100), PaiseFromRupees(1.0))
	assert.Equal(t, int64(0), PaiseFromRupees(0))
	assert.Equal(t, int64(-250), PaiseFromRupees(-2.5), "debits stay negative")
	// 0.1+0.2 style float noise must round, not truncate
	assert.Equal(t, int64(30), PaiseFromRupees(0.1+0.2))
	assert.Equal(t, 123.45, RupeesFromPaise(12345))
	assert.Equal(t, -2.5, RupeesFromPaise(-250))
}

func TestBatchAndLineTemplateAmounts(t *testing.T) {
	b := SettlementBatch{TotalMinor: 98765}
	assert.Equal(t, 987.65, b.TotalRupees())
	l := SettlementBatchLine{AmountMinor: -150}
	assert.Equal(t, -1.5, l.AmountRupees())
}

// --- Batch number encoding ---------------------------------------------------

func TestBuildParseBatchNumberRoundTrip(t *testing.T) {
	from := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, 11, 30, 23, 59, 0, 0, time.UTC)
	num := BuildBatchNumber("drv-42", from, to)
	assert.Equal(t, "SB|drv-42|20261101|20261130", num)

	payee, gotFrom, gotTo, ok := ParseBatchNumber(num)
	require.True(t, ok)
	assert.Equal(t, "drv-42", payee)
	assert.Equal(t, "2026-11-01", gotFrom.Format("2006-01-02"))
	assert.Equal(t, "2026-11-30", gotTo.Format("2006-01-02"))
}

func TestParseBatchNumberRejectsForeignFormats(t *testing.T) {
	for _, num := range []string{
		"",
		"SB|drv-1|20261101",            // too few parts
		"SB|drv-1|20261101|20261130|x", // too many parts
		"XX|drv-1|20261101|20261130",   // wrong prefix
		"SB|drv-1|notadate|20261130",   // bad from
		"SB|drv-1|20261101|notadate",   // bad to
		"BULK|drv-1|20261101|20261130", // bulk batches are not payee|period
	} {
		payee, _, _, ok := ParseBatchNumber(num)
		assert.False(t, ok, "must reject %q", num)
		assert.Empty(t, payee)
	}
}

func TestIsBulkBatchNumber(t *testing.T) {
	assert.True(t, IsBulkBatchNumber(BulkBatchPrefix+"20261101"))
	assert.False(t, IsBulkBatchNumber(BuildBatchNumber("drv-1", time.Now(), time.Now())))
	assert.False(t, IsBulkBatchNumber(""))
}

// --- Settlement calculation --------------------------------------------------

func TestCalculateSettlement_DefaultsAndMath(t *testing.T) {
	// Gross 2000, toll +150, advance -300, default commission 10%, TDS 1%.
	s := CalculateSettlement("stl-1", "tenant-1", "trip-1", "drv-1", 2000, 150, 300, 0, 0)
	require.NotNil(t, s)
	assert.Equal(t, 0.10, s.CommissionRate, "zero commission falls back to standard 10%")
	assert.Equal(t, 0.01, s.TDSRate, "zero TDS falls back to 194C 1%")
	assert.Equal(t, 200.0, s.CommissionAmount)
	assert.Equal(t, 18.0, s.TDSAmount, "TDS applies to fare net of commission")
	assert.Equal(t, 1632.0, s.NetPayout)
	assert.Equal(t, "pending", s.Status)
	assert.Equal(t, "tenant-1", s.TenantID)
	assert.Equal(t, "trip-1", s.TripID)
	assert.Equal(t, "drv-1", s.DriverID)
	assert.False(t, s.CreatedAt.IsZero())
	assert.Equal(t, s.CreatedAt, s.UpdatedAt)
}

func TestCalculateSettlement_NegativeNetClampsToZero(t *testing.T) {
	// Advances exceed the fare: payout cannot go negative (driver would owe money).
	s := CalculateSettlement("stl-2", "tenant-1", "trip-2", "drv-1", 500, 0, 10_000, 0.10, 0.01)
	assert.Equal(t, 0.0, s.NetPayout)
}

func TestCalculateSettlement_RoundsToPaise(t *testing.T) {
	// 999.99 * 10% = 99.999 -> 100.00; TDS 1% of 899.99 = 8.9999 -> 9.00
	s := CalculateSettlement("stl-3", "tenant-1", "trip-3", "drv-1", 999.99, 0, 0, 0.10, 0.01)
	assert.Equal(t, 100.0, s.CommissionAmount)
	assert.Equal(t, 9.0, s.TDSAmount)
	assert.Equal(t, 890.99, s.NetPayout)
}

// --- Payout eligibility + state machine -------------------------------------

func TestValidatePayoutEligibility(t *testing.T) {
	cases := []struct {
		name     string
		balance  float64
		amount   float64
		verified bool
		min      float64
		want     string
	}{
		{"ok", 1000, 500, true, 100, ""},
		{"unverified account", 1000, 500, false, 100, "unverified"},
		{"zero amount", 1000, 0, true, 0, "greater than zero"},
		{"negative amount", 1000, -5, true, 0, "greater than zero"},
		{"below minimum", 1000, 50, true, 100, "minimum"},
		{"over balance", 100, 500, true, 0, "insufficient"},
		{"exactly balance", 500, 500, true, 0, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidatePayoutEligibility(tc.balance, tc.amount, tc.verified, tc.min)
			if tc.want == "" {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tc.want)
			}
		})
	}
}

func TestPayoutInstruction_CanTransitionTo(t *testing.T) {
	cases := []struct {
		name string
		from PayoutStatus
		to   PayoutStatus
		ok   bool
	}{
		{"initiated to processing", PayoutInitiated, PayoutProcessing, true},
		{"initiated to paid", PayoutInitiated, PayoutPaid, true},
		{"initiated to failed", PayoutInitiated, PayoutFailed, true},
		{"initiated to reversed", PayoutInitiated, PayoutReversed, true},
		{"initiated to cancelled", PayoutInitiated, PayoutCancelled, true},
		{"processing to paid", PayoutProcessing, PayoutPaid, true},
		{"processing to failed", PayoutProcessing, PayoutFailed, true},
		{"processing to reversed", PayoutProcessing, PayoutReversed, true},
		{"processing cannot cancel", PayoutProcessing, PayoutCancelled, false},
		{"paid to reversed", PayoutPaid, PayoutReversed, true},
		{"paid cannot fail", PayoutPaid, PayoutFailed, false},
		{"failed is terminal", PayoutFailed, PayoutProcessing, false},
		{"reversed is terminal", PayoutReversed, PayoutPaid, false},
		{"cancelled is terminal", PayoutCancelled, PayoutProcessing, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := &PayoutInstruction{Status: tc.from}
			err := p.CanTransitionTo(tc.to)
			if tc.ok {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
				if errors.Is(err, ErrBatchIllegalTransition) {
					t.Fatal("payout transitions must not reuse batch errors")
				}
			}
		})
	}
}

func TestPayoutInstruction_CanTransitionTo_SameStateIsIdempotent(t *testing.T) {
	for _, s := range []PayoutStatus{PayoutInitiated, PayoutProcessing, PayoutPaid, PayoutFailed, PayoutReversed, PayoutCancelled} {
		p := &PayoutInstruction{Status: s}
		assert.NoError(t, p.CanTransitionTo(s), "no-op on %s", s)
	}
}
