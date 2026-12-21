// Package payroll owns driver attendance, the monthly tripsheet, budget
// masters and maker-checker salary runs. Salary payouts are posted through the
// existing settlement/payout rail (internal/settlement) - this package never
// dispatches money itself.
package payroll

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
)

const (
	// PeriodLayout is the salary/budget/tripsheet period key (YYYY-MM).
	PeriodLayout = "2006-01"
	// DateLayout is the attendance date key (YYYY-MM-DD).
	DateLayout = "2006-01-02"
)

var (
	ErrNotFound          = errors.New("payroll record not found")
	ErrInvalidInput      = errors.New("invalid payroll input")
	ErrMakerChecker      = errors.New("maker-checker violation: approver must differ from the run creator")
	ErrIllegalTransition = errors.New("illegal salary run status transition")
)

// Round2 rounds a rupee amount to paise.
func Round2(v float64) float64 { return math.Round(v*100) / 100 }

// AttendanceStatus is the per-day attendance state.
type AttendanceStatus string

const (
	AttendancePresent AttendanceStatus = "present"
	AttendanceAbsent  AttendanceStatus = "absent"
	AttendanceLeave   AttendanceStatus = "leave"
	AttendanceHalfDay AttendanceStatus = "half_day"
	AttendanceRest    AttendanceStatus = "rest"
)

// Valid reports whether s is a known attendance status.
func (s AttendanceStatus) Valid() bool {
	switch s {
	case AttendancePresent, AttendanceAbsent, AttendanceLeave, AttendanceHalfDay, AttendanceRest:
		return true
	}
	return false
}

// AttendanceSource records who marked the day: a human (manual) or the driver
// app (app).
type AttendanceSource string

const (
	AttendanceSourceManual AttendanceSource = "manual"
	AttendanceSourceApp    AttendanceSource = "app"
)

// Valid reports whether s is a known attendance source.
func (s AttendanceSource) Valid() bool {
	return s == AttendanceSourceManual || s == AttendanceSourceApp
}

// Attendance is one driver's attendance for one calendar day.
type Attendance struct {
	ID         string           `json:"id"`
	TenantID   string           `json:"tenant_id"`
	DriverID   string           `json:"driver_id"`
	Date       string           `json:"date"` // YYYY-MM-DD
	Status     AttendanceStatus `json:"status"`
	Source     AttendanceSource `json:"source"`
	Notes      string           `json:"notes"`
	RecordedBy string           `json:"recorded_by"`
	CreatedAt  time.Time        `json:"created_at"`
	UpdatedAt  time.Time        `json:"updated_at"`
}

// AttendanceSummary is the month rollup feeding salary proration.
type AttendanceSummary struct {
	DriverID    string  `json:"driver_id"`
	Period      string  `json:"period"`
	Present     int     `json:"present"`
	Absent      int     `json:"absent"`
	Leave       int     `json:"leave"`
	HalfDay     int     `json:"half_day"`
	Rest        int     `json:"rest"`
	PayableDays float64 `json:"payable_days"`
	DaysInMonth int     `json:"days_in_month"`
	// Recorded is false when no attendance rows exist for the month; salary
	// then assumes a full month instead of silently paying zero.
	Recorded bool `json:"recorded"`
}

// SummarizeAttendance rolls attendance rows up for one driver and period.
func SummarizeAttendance(rows []Attendance, driverID, period string) (*AttendanceSummary, error) {
	start, _, days, err := ParsePeriod(period)
	if err != nil {
		return nil, err
	}
	sum := &AttendanceSummary{DriverID: driverID, Period: period, DaysInMonth: days}
	for _, row := range rows {
		if row.DriverID != driverID || !strings.HasPrefix(row.Date, period) {
			continue
		}
		if _, err := time.Parse(DateLayout, row.Date); err != nil || row.Date < start.Format(DateLayout) {
			continue
		}
		sum.Recorded = true
		switch row.Status {
		case AttendancePresent:
			sum.Present++
		case AttendanceAbsent:
			sum.Absent++
		case AttendanceLeave:
			sum.Leave++
		case AttendanceHalfDay:
			sum.HalfDay++
		case AttendanceRest:
			sum.Rest++
		}
	}
	// Unmarked days count as present: absence is the only unpaid state, so a
	// partially filled grid can never silently dock pay.
	sum.PayableDays = float64(days) - float64(sum.Absent) - 0.5*float64(sum.HalfDay)
	if sum.PayableDays < 0 {
		sum.PayableDays = 0
	}
	return sum, nil
}

// TripsheetEntry is one read-only trip line in a driver's monthly tripsheet.
type TripsheetEntry struct {
	TripID     string  `json:"trip_id"`
	TripNumber string  `json:"trip_number"`
	Date       string  `json:"date"` // YYYY-MM-DD
	Status     string  `json:"status"`
	Km         float64 `json:"km"`
}

// TripsheetAdjustment is a manual bonus/deduction line with its reason.
type TripsheetAdjustment struct {
	ID        string    `json:"id"`
	TenantID  string    `json:"tenant_id"`
	DriverID  string    `json:"driver_id"`
	Period    string    `json:"period"`
	Kind      string    `json:"kind"` // bonus | deduction
	Amount    float64   `json:"amount"`
	Reason    string    `json:"reason"`
	CreatedBy string    `json:"created_by"`
	CreatedAt time.Time `json:"created_at"`
}

// Tripsheet is the derived monthly tripsheet: trips are aggregated read-only,
// only adjustments are writable.
type Tripsheet struct {
	DriverID       string                `json:"driver_id"`
	Period         string                `json:"period"`
	DaysWorked     int                   `json:"days_worked"`
	TotalKm        float64               `json:"total_km"`
	Trips          []TripsheetEntry      `json:"trips"`
	Adjustments    []TripsheetAdjustment `json:"adjustments"`
	BonusTotal     float64               `json:"bonus_total"`
	DeductionTotal float64               `json:"deduction_total"`
}

// Projection of a trip row onto the tripsheet.
type TripProjection struct {
	TripID     string
	TripNumber string
	Departure  time.Time
	Status     string
	Km         float64
}

// BuildTripsheet aggregates trip projections and adjustments into a tripsheet.
func BuildTripsheet(driverID, period string, trips []TripProjection, adjustments []TripsheetAdjustment) *Tripsheet {
	ts := &Tripsheet{DriverID: driverID, Period: period, Trips: []TripsheetEntry{}, Adjustments: adjustments}
	days := map[string]bool{}
	for _, trip := range trips {
		if trip.Departure.IsZero() || trip.Departure.Format(PeriodLayout) != period {
			continue
		}
		km := trip.Km
		if km < 0 {
			km = 0
		}
		date := trip.Departure.Format(DateLayout)
		days[date] = true
		ts.TotalKm += km
		ts.Trips = append(ts.Trips, TripsheetEntry{
			TripID: trip.TripID, TripNumber: trip.TripNumber,
			Date: date, Status: trip.Status, Km: Round2(km),
		})
	}
	ts.DaysWorked = len(days)
	ts.TotalKm = Round2(ts.TotalKm)
	for _, adj := range adjustments {
		switch adj.Kind {
		case "bonus":
			ts.BonusTotal += adj.Amount
		case "deduction":
			ts.DeductionTotal += adj.Amount
		}
	}
	ts.BonusTotal = Round2(ts.BonusTotal)
	ts.DeductionTotal = Round2(ts.DeductionTotal)
	return ts
}

// Budget categories that the actual-vs-budget view can compute.
const (
	BudgetDriverSalary = "driver_salary"
	BudgetFuel         = "fuel"
	BudgetMaintenance  = "maintenance"
	BudgetKharcha      = "kharcha"
	BudgetOther        = "other"
)

// ValidBudgetCategory reports whether c is a known budget category.
func ValidBudgetCategory(c string) bool {
	switch c {
	case BudgetDriverSalary, BudgetFuel, BudgetMaintenance, BudgetKharcha, BudgetOther:
		return true
	}
	return false
}

// Budget is one tenant/period/category budget line.
type Budget struct {
	ID        string    `json:"id"`
	TenantID  string    `json:"tenant_id"`
	Period    string    `json:"period"`
	Category  string    `json:"category"`
	Amount    float64   `json:"amount"`
	Notes     string    `json:"notes"`
	CreatedBy string    `json:"created_by"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// BudgetLine pairs a budget with the actual spend captured for it.
type BudgetLine struct {
	Category string  `json:"category"`
	Budget   float64 `json:"budget"`
	Actual   float64 `json:"actual"`
	Variance float64 `json:"variance"` // budget - actual
	Over     bool    `json:"over"`
}

// BudgetView is the actual-vs-budget view for one tenant and period.
type BudgetView struct {
	TenantID    string       `json:"tenant_id"`
	Period      string       `json:"period"`
	Lines       []BudgetLine `json:"lines"`
	TotalBudget float64      `json:"total_budget"`
	TotalActual float64      `json:"total_actual"`
}

// SalaryStructure is the configurable monthly salary formula. A row with an
// empty DriverID is the tenant default, overridden by a per-driver row.
type SalaryStructure struct {
	ID            string    `json:"id"`
	TenantID      string    `json:"tenant_id"`
	DriverID      string    `json:"driver_id,omitempty"`
	BaseMonthly   float64   `json:"base_monthly"`
	PerDay        float64   `json:"per_day"`
	PerKm         float64   `json:"per_km"`
	Currency      string    `json:"currency"`
	EffectiveFrom string    `json:"effective_from"`
	IsActive      bool      `json:"is_active"`
	CreatedBy     string    `json:"created_by"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

// SalaryStructureInput is the writable part of a structure.
type SalaryStructureInput struct {
	BaseMonthly   float64 `json:"base_monthly"`
	PerDay        float64 `json:"per_day"`
	PerKm         float64 `json:"per_km"`
	EffectiveFrom string  `json:"effective_from"`
}

// Validate checks non-negative components and the effective date.
func (in SalaryStructureInput) Validate() error {
	if in.BaseMonthly < 0 || in.PerDay < 0 || in.PerKm < 0 {
		return fmt.Errorf("%w: salary components must be non-negative", ErrInvalidInput)
	}
	if in.BaseMonthly == 0 && in.PerDay == 0 && in.PerKm == 0 {
		return fmt.Errorf("%w: at least one salary component must be positive", ErrInvalidInput)
	}
	if in.EffectiveFrom != "" {
		if _, err := time.Parse(DateLayout, in.EffectiveFrom); err != nil {
			return fmt.Errorf("%w: effective_from must be YYYY-MM-DD", ErrInvalidInput)
		}
	}
	return nil
}

// SalaryLine is one immutable payslip component of a salary run.
type SalaryLine struct {
	ID        string    `json:"id"`
	TenantID  string    `json:"tenant_id"`
	RunID     string    `json:"run_id"`
	LineType  string    `json:"line_type"` // earning | deduction
	Component string    `json:"component"`
	Label     string    `json:"label"`
	Amount    float64   `json:"amount"` // signed: earnings positive, deductions negative
	RefID     string    `json:"ref_id"`
	CreatedAt time.Time `json:"created_at"`
}

// SalaryRunStatus is the maker-checker lifecycle of a salary run.
type SalaryRunStatus string

const (
	SalaryDraft           SalaryRunStatus = "draft"
	SalaryPendingApproval SalaryRunStatus = "pending_approval"
	SalaryApproved        SalaryRunStatus = "approved"
	SalaryRejected        SalaryRunStatus = "rejected"
	SalaryPaid            SalaryRunStatus = "paid"
	SalaryFailed          SalaryRunStatus = "failed"
)

// SalaryRun is one driver's monthly salary snapshot.
type SalaryRun struct {
	ID                  string          `json:"id"`
	TenantID            string          `json:"tenant_id"`
	DriverID            string          `json:"driver_id"`
	DriverName          string          `json:"driver_name,omitempty"`
	Period              string          `json:"period"`
	StructureID         string          `json:"structure_id"`
	BaseAmount          float64         `json:"base_amount"`
	PerDayAmount        float64         `json:"per_day_amount"`
	PerKmAmount         float64         `json:"per_km_amount"`
	DaysInMonth         int             `json:"days_in_month"`
	PayableDays         float64         `json:"payable_days"`
	TotalKm             float64         `json:"total_km"`
	BonusAmount         float64         `json:"bonus_amount"`
	PenaltiesDeducted   float64         `json:"penalties_deducted"`
	AdvancesDeducted    float64         `json:"advances_deducted"`
	GrossAmount         float64         `json:"gross_amount"`
	TotalDeductions     float64         `json:"total_deductions"`
	NetAmount           float64         `json:"net_amount"`
	Status              SalaryRunStatus `json:"status"`
	CreatedBy           string          `json:"created_by"`
	SubmittedAt         *time.Time      `json:"submitted_at,omitempty"`
	ApprovedBy          string          `json:"approved_by,omitempty"`
	ApprovedAt          *time.Time      `json:"approved_at,omitempty"`
	RejectedBy          string          `json:"rejected_by,omitempty"`
	RejectedAt          *time.Time      `json:"rejected_at,omitempty"`
	RejectReason        string          `json:"reject_reason,omitempty"`
	PayoutInstructionID string          `json:"payout_instruction_id,omitempty"`
	PaidAt              *time.Time      `json:"paid_at,omitempty"`
	PayslipJSON         string          `json:"payslip_json,omitempty"`
	CreatedAt           time.Time       `json:"created_at"`
	UpdatedAt           time.Time       `json:"updated_at"`
	Lines               []SalaryLine    `json:"lines,omitempty"`
}

// Payslip decodes the printable snapshot stored on the run.
func (r SalaryRun) Payslip() Payslip {
	var p Payslip
	_ = json.Unmarshal([]byte(r.PayslipJSON), &p)
	return p
}

// PayslipLine is one printable payslip row.
type PayslipLine struct {
	Component string  `json:"component"`
	Label     string  `json:"label"`
	Amount    float64 `json:"amount"`
}

// Payslip is the printable snapshot stored on the run at creation.
type Payslip struct {
	DriverID        string        `json:"driver_id"`
	DriverName      string        `json:"driver_name"`
	Period          string        `json:"period"`
	PayableDays     float64       `json:"payable_days"`
	DaysInMonth     int           `json:"days_in_month"`
	TotalKm         float64       `json:"total_km"`
	Earnings        []PayslipLine `json:"earnings"`
	Deductions      []PayslipLine `json:"deductions"`
	Gross           float64       `json:"gross"`
	TotalDeductions float64       `json:"total_deductions"`
	Net             float64       `json:"net"`
}

// SalaryCalcInput is everything ComputeSalary needs. It is pure: no DB access,
// so proration and component math stay unit-testable.
type SalaryCalcInput struct {
	DriverID    string
	DriverName  string
	Period      string
	Structure   SalaryStructure
	Attendance  *AttendanceSummary
	Tripsheet   *Tripsheet
	Advances    float64
	DaysInMonth int
}

// SalaryCalcResult is the computed salary plus its payslip lines.
type SalaryCalcResult struct {
	BaseAmount        float64
	PerDayAmount      float64
	PerKmAmount       float64
	BonusAmount       float64
	PenaltiesDeducted float64
	AdvancesDeducted  float64
	GrossAmount       float64
	TotalDeductions   float64
	NetAmount         float64
	PayableDays       float64
	TotalKm           float64
	DaysInMonth       int
	Lines             []SalaryLine
}

// ComputeSalary applies base (prorated by payable days), per-day and per-km
// components, then adds tripsheet bonus lines and subtracts tripsheet
// deductions and outstanding advances. The net is floored at zero, matching
// settlement.
func ComputeSalary(in SalaryCalcInput) SalaryCalcResult {
	res := SalaryCalcResult{DaysInMonth: in.DaysInMonth}
	if res.DaysInMonth <= 0 {
		res.DaysInMonth = 30
	}

	res.PayableDays = float64(res.DaysInMonth)
	if in.Attendance != nil {
		res.PayableDays = in.Attendance.PayableDays
	}
	if res.PayableDays < 0 {
		res.PayableDays = 0
	}
	if res.PayableDays > float64(res.DaysInMonth) {
		res.PayableDays = float64(res.DaysInMonth)
	}

	if in.Tripsheet != nil {
		res.TotalKm = in.Tripsheet.TotalKm
		res.BonusAmount = in.Tripsheet.BonusTotal
		res.PenaltiesDeducted = in.Tripsheet.DeductionTotal
	}
	res.AdvancesDeducted = Round2(in.Advances)
	if res.AdvancesDeducted < 0 {
		res.AdvancesDeducted = 0
	}

	res.BaseAmount = Round2(in.Structure.BaseMonthly * res.PayableDays / float64(res.DaysInMonth))
	res.PerDayAmount = Round2(in.Structure.PerDay * res.PayableDays)
	res.PerKmAmount = Round2(in.Structure.PerKm * res.TotalKm)
	res.GrossAmount = Round2(res.BaseAmount + res.PerDayAmount + res.PerKmAmount + res.BonusAmount)
	res.TotalDeductions = Round2(res.PenaltiesDeducted + res.AdvancesDeducted)
	res.NetAmount = Round2(res.GrossAmount - res.TotalDeductions)
	if res.NetAmount < 0 {
		res.NetAmount = 0
	}

	addLine := func(lineType, component, label string, amount float64, refID string) {
		if amount == 0 {
			return
		}
		res.Lines = append(res.Lines, SalaryLine{
			LineType: lineType, Component: component, Label: label,
			Amount: Round2(amount), RefID: refID,
		})
	}
	addLine("earning", "base", fmt.Sprintf("Base salary (%.1f/%.0f days)", res.PayableDays, float64(res.DaysInMonth)), res.BaseAmount, "")
	addLine("earning", "per_day", fmt.Sprintf("Per-day component (%.1f days)", res.PayableDays), res.PerDayAmount, "")
	addLine("earning", "per_km", fmt.Sprintf("Per-km component (%.1f km)", res.TotalKm), res.PerKmAmount, "")
	if in.Tripsheet != nil {
		for _, adj := range in.Tripsheet.Adjustments {
			switch adj.Kind {
			case "bonus":
				addLine("earning", "bonus", adj.Reason, adj.Amount, adj.ID)
			case "deduction":
				addLine("deduction", "penalty", adj.Reason, -adj.Amount, adj.ID)
			}
		}
	}
	addLine("deduction", "advance", "Outstanding advances", -res.AdvancesDeducted, "")
	return res
}

// Payslip renders the calc result as the printable payslip snapshot.
func (r SalaryCalcResult) Payslip(in SalaryCalcInput) Payslip {
	p := Payslip{
		DriverID: in.DriverID, DriverName: in.DriverName, Period: in.Period,
		PayableDays: r.PayableDays, DaysInMonth: r.DaysInMonth, TotalKm: r.TotalKm,
		Gross: r.GrossAmount, TotalDeductions: r.TotalDeductions, Net: r.NetAmount,
	}
	for _, line := range r.Lines {
		pl := PayslipLine{Component: line.Component, Label: line.Label, Amount: line.Amount}
		if line.LineType == "earning" {
			p.Earnings = append(p.Earnings, pl)
		} else {
			p.Deductions = append(p.Deductions, pl)
		}
	}
	return p
}

// ParsePeriod validates a YYYY-MM period and returns the month start, the next
// month start and the number of days in it.
func ParsePeriod(period string) (time.Time, time.Time, int, error) {
	start, err := time.Parse(PeriodLayout, period)
	if err != nil {
		return time.Time{}, time.Time{}, 0, fmt.Errorf("%w: period must be YYYY-MM", ErrInvalidInput)
	}
	start = time.Date(start.Year(), start.Month(), 1, 0, 0, 0, 0, time.UTC)
	next := start.AddDate(0, 1, 0)
	return start, next, int(next.AddDate(0, 0, -1).Day()), nil
}

// ValidatePeriod reports whether period is a real YYYY-MM value.
func ValidatePeriod(period string) error {
	_, _, _, err := ParsePeriod(period)
	return err
}

// ValidateDate reports whether date is a real YYYY-MM-DD value.
func ValidateDate(date string) error {
	if _, err := time.Parse(DateLayout, date); err != nil {
		return fmt.Errorf("%w: date must be YYYY-MM-DD", ErrInvalidInput)
	}
	return nil
}
