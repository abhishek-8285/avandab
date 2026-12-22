package docverify

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	alertpipeline "transport-app/internal/alerts/pipeline"
	"transport-app/internal/integration/vahan"
	"transport-app/internal/taxverify"
)

// Valid GSTINs from the shared validator's published fixtures.
const (
	gstinValid  = "27AAPFU0939F1ZV"
	gstinBadSum = "27ABCDE1234F1Z5"
	gstinOther  = "33AAACC1206D1ZN"
	hashA       = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	hashB       = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	nowTime     = "2026-12-21"
	futureTime  = "2030-01-01"
)

func testFacts() Facts {
	return Facts{Now: time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)}
}

func eval(t *testing.T, in Input, f Facts) (Verdict, []Finding) {
	t.Helper()
	return Evaluate(in, f)
}

func finding(findings []Finding, check string) Finding {
	for _, f := range findings {
		if f.Check == check {
			return f
		}
	}
	return Finding{}
}

func TestDocVerify_GSTINChecks(t *testing.T) {
	cases := []struct {
		name   string
		in     Input
		status CheckStatus
		reason string
	}{
		{
			name:   "missing on invoice",
			in:     Input{DocType: DocTypeInvoice, DocumentNumber: "INV-1", DocumentDate: nowTime},
			status: CheckFail, reason: "required",
		},
		{
			name:   "bad format",
			in:     Input{DocType: DocTypeInvoice, DocumentNumber: "INV-1", PartyGSTIN: "TAX-9988"},
			status: CheckFail, reason: "format",
		},
		{
			name:   "bad checksum",
			in:     Input{DocType: DocTypeInvoice, DocumentNumber: "INV-1", PartyGSTIN: gstinBadSum},
			status: CheckFail, reason: "check digit",
		},
		{
			name:   "state mismatch",
			in:     Input{DocType: DocTypeInvoice, DocumentNumber: "INV-1", PartyGSTIN: gstinValid, SupplierStateCode: "29"},
			status: CheckFail, reason: "does not match document state code",
		},
		{
			name:   "valid but unconfigured external",
			in:     Input{DocType: DocTypeInvoice, DocumentNumber: "INV-1", PartyGSTIN: gstinValid},
			status: CheckUnverified, reason: "registration needs the GST portal",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, findings := eval(t, tc.in, testFacts())
			got := finding(findings, CheckGSTIN)
			assert.Equal(t, tc.status, got.Status)
			assert.Contains(t, got.Reason, tc.reason)
		})
	}

	verified := true
	_, findings := eval(t, Input{DocType: DocTypeInvoice, DocumentNumber: "INV-1", PartyGSTIN: gstinValid},
		Facts{Now: time.Now(), GSTINVerified: &verified, GSTINStateCode: "27"})
	assert.Equal(t, CheckPass, finding(findings, CheckGSTIN).Status)

	verified = false
	_, findings = eval(t, Input{DocType: DocTypeInvoice, DocumentNumber: "INV-1", PartyGSTIN: gstinValid},
		Facts{Now: time.Now(), GSTINVerified: &verified})
	assert.Equal(t, CheckFail, finding(findings, CheckGSTIN).Status)

	// A different state from the portal is a mismatch, never a pass.
	verified = true
	_, findings = eval(t, Input{DocType: DocTypeInvoice, DocumentNumber: "INV-1", PartyGSTIN: gstinValid},
		Facts{Now: time.Now(), GSTINVerified: &verified, GSTINStateCode: "29"})
	assert.Equal(t, CheckFail, finding(findings, CheckGSTIN).Status)

	// LR without a GSTIN skips the check instead of failing it.
	_, findings = eval(t, Input{DocType: DocTypeLR, DocumentNumber: "LR-1"}, testFacts())
	assert.Equal(t, CheckSkip, finding(findings, CheckGSTIN).Status)
}

func TestDocVerify_DocumentNumberChecks(t *testing.T) {
	_, findings := eval(t, Input{DocType: DocTypeInvoice, DocumentNumber: "INV 2026 0001"}, testFacts())
	assert.Equal(t, CheckFail, finding(findings, CheckDocumentNo).Status, "spaces are not a legal invoice number")

	_, findings = eval(t, Input{DocType: DocTypeInvoice, DocumentNumber: "INV-1", DocumentDate: futureTime}, testFacts())
	assert.Equal(t, CheckFail, finding(findings, CheckDocumentNo).Status, "future date")

	_, findings = eval(t, Input{DocType: DocTypeInvoice, DocumentNumber: "INV-1", DocumentDate: "not-a-date"}, testFacts())
	assert.Equal(t, CheckFail, finding(findings, CheckDocumentNo).Status, "invalid date")

	_, findings = eval(t, Input{DocType: DocTypeInvoice, DocumentNumber: "INV-1", DocumentDate: nowTime}, testFacts())
	assert.Equal(t, CheckPass, finding(findings, CheckDocumentNo).Status)
}

func TestDocVerify_VehicleChecks(t *testing.T) {
	_, findings := eval(t, Input{DocType: DocTypeLR, DocumentNumber: "LR-1"}, testFacts())
	assert.Equal(t, CheckFail, finding(findings, CheckVehicle).Status, "LR needs a vehicle")

	_, findings = eval(t, Input{DocType: DocTypeLR, DocumentNumber: "LR-1", VehicleNumber: "MH1"}, testFacts())
	assert.Equal(t, CheckFail, finding(findings, CheckVehicle).Status, "bad format")

	_, findings = eval(t, Input{DocType: DocTypeLR, DocumentNumber: "LR-1", VehicleNumber: "MH01AB1234"},
		Facts{Now: time.Now(), VehicleInMaster: false})
	assert.Equal(t, CheckFail, finding(findings, CheckVehicle).Status, "not in tenant master")

	_, findings = eval(t, Input{DocType: DocTypeLR, DocumentNumber: "LR-1", VehicleNumber: "MH01AB1234"},
		Facts{Now: time.Now(), VehicleInMaster: true})
	assert.Equal(t, CheckUnverified, finding(findings, CheckVehicle).Status, "Vahan unconfigured")

	verified := true
	_, findings = eval(t, Input{DocType: DocTypeLR, DocumentNumber: "LR-1", VehicleNumber: "MH01AB1234"},
		Facts{Now: time.Now(), VehicleInMaster: true, VehicleVerified: &verified})
	assert.Equal(t, CheckPass, finding(findings, CheckVehicle).Status)

	verified = false
	_, findings = eval(t, Input{DocType: DocTypeLR, DocumentNumber: "LR-1", VehicleNumber: "MH01AB1234"},
		Facts{Now: time.Now(), VehicleInMaster: true, VehicleVerified: &verified})
	assert.Equal(t, CheckFail, finding(findings, CheckVehicle).Status, "Vahan mismatch")
}

func TestDocVerify_AmountArithmetic(t *testing.T) {
	ok := Input{DocType: DocTypeInvoice, DocumentNumber: "INV-1", DocumentDate: nowTime,
		LineTotal: 1000, TaxableAmount: 1000, TaxAmount: 180, TotalAmount: 1180}
	_, findings := eval(t, ok, testFacts())
	assert.Equal(t, CheckPass, finding(findings, CheckAmounts).Status)

	// Within tolerance: one rupee of paise rounding is not a forgery.
	ok.TotalAmount = 1180.75
	_, findings = eval(t, ok, testFacts())
	assert.Equal(t, CheckPass, finding(findings, CheckAmounts).Status)

	ok.TotalAmount = 1300
	_, findings = eval(t, ok, testFacts())
	assert.Equal(t, CheckFail, finding(findings, CheckAmounts).Status)

	ok.LineTotal = 900
	ok.TaxableAmount = 1000
	ok.TaxAmount = 180
	ok.TotalAmount = 1180
	_, findings = eval(t, ok, testFacts())
	assert.Equal(t, CheckFail, finding(findings, CheckAmounts).Status, "line total != taxable")

	_, findings = eval(t, Input{DocType: DocTypeInvoice, DocumentNumber: "INV-1", DocumentDate: nowTime}, testFacts())
	assert.Equal(t, CheckSkip, finding(findings, CheckAmounts).Status, "no amounts supplied")
}

func TestDocVerify_FingerprintDuplicate(t *testing.T) {
	in := Input{DocType: DocTypeInvoice, DocumentNumber: "INV-1", DocumentDate: nowTime,
		PartyGSTIN: gstinValid, TotalAmount: 5000}
	_, findings := eval(t, in, Facts{Now: time.Now(), InvoiceFingerprintSeen: true})
	got := finding(findings, CheckFingerprint)
	assert.Equal(t, CheckFail, got.Status)
	assert.Contains(t, got.Reason, "already verified in this tenant")

	_, findings = eval(t, in, Facts{Now: time.Now()})
	assert.Equal(t, CheckPass, finding(findings, CheckFingerprint).Status)

	// Fingerprint is stable for identical content and changes with amount.
	assert.Equal(t, Fingerprint(in), Fingerprint(in))
	other := in
	other.TotalAmount = 5001
	assert.NotEqual(t, Fingerprint(in), Fingerprint(other))

	// Non-invoices skip duplicate detection.
	_, findings = eval(t, Input{DocType: DocTypePOD, DocumentNumber: "POD-1"}, Facts{Now: time.Now(), InvoiceFingerprintSeen: true})
	assert.Equal(t, CheckSkip, finding(findings, CheckFingerprint).Status)
}

func TestDocVerify_EWayBillDateOrdering(t *testing.T) {
	base := Input{DocType: DocTypeInvoice, DocumentNumber: "INV-1", DocumentDate: nowTime}
	_, findings := eval(t, base, testFacts())
	assert.Equal(t, CheckSkip, finding(findings, CheckEWayBill).Status, "no EWB attached")

	bad := base
	bad.EWBNumber = "123456789012"
	bad.EWBDate = "2026-12-20"
	_, findings = eval(t, bad, testFacts())
	assert.Equal(t, CheckFail, finding(findings, CheckEWayBill).Status, "EWB before invoice")

	bad.EWBDate = nowTime
	bad.EWBValidUntil = "2026-12-19"
	_, findings = eval(t, bad, testFacts())
	assert.Equal(t, CheckFail, finding(findings, CheckEWayBill).Status, "valid-until before invoice")

	bad.EWBValidUntil = "2026-12-30"
	_, findings = eval(t, bad, testFacts())
	assert.Equal(t, CheckPass, finding(findings, CheckEWayBill).Status)

	bad.EWBNumber = "123"
	_, findings = eval(t, bad, testFacts())
	assert.Equal(t, CheckFail, finding(findings, CheckEWayBill).Status, "not 12 digits")

	_, findings = eval(t, Input{DocType: DocTypeEWayBill, DocumentNumber: "EWB-1", DocumentDate: nowTime}, testFacts())
	assert.Equal(t, CheckFail, finding(findings, CheckEWayBill).Status, "EWB doc needs a number")
}

func TestDocVerify_PODHashChecks(t *testing.T) {
	_, findings := eval(t, Input{DocType: DocTypePOD, DocumentNumber: "POD-1"}, testFacts())
	assert.Equal(t, CheckFail, finding(findings, CheckPODHash).Status, "POD needs a hash")

	_, findings = eval(t, Input{DocType: DocTypePOD, DocumentNumber: "POD-1", AttachmentHash: "not-a-hash"}, testFacts())
	assert.Equal(t, CheckFail, finding(findings, CheckPODHash).Status, "bad hash format")

	_, findings = eval(t, Input{DocType: DocTypePOD, DocumentNumber: "POD-1", AttachmentHash: hashA},
		Facts{Now: time.Now(), PODHashSeen: true})
	assert.Equal(t, CheckFail, finding(findings, CheckPODHash).Status, "reused hash")

	_, findings = eval(t, Input{DocType: DocTypePOD, DocumentNumber: "POD-1", AttachmentHash: hashA},
		Facts{Now: time.Now(), PODHashSeen: false})
	assert.Equal(t, CheckPass, finding(findings, CheckPODHash).Status)
}

func TestDocVerify_DriverMasterCheck(t *testing.T) {
	in := Input{DocType: DocTypeLR, DocumentNumber: "LR-1", DriverRef: "drv-1"}
	_, findings := eval(t, in, Facts{Now: time.Now(), DriverInMaster: true})
	assert.Equal(t, CheckPass, finding(findings, CheckDriverMaster).Status)

	_, findings = eval(t, in, Facts{Now: time.Now(), DriverInMaster: false})
	assert.Equal(t, CheckFail, finding(findings, CheckDriverMaster).Status)

	in.DriverRef = ""
	_, findings = eval(t, in, Facts{Now: time.Now()})
	assert.Equal(t, CheckSkip, finding(findings, CheckDriverMaster).Status)
}

func TestDocVerify_Aggregation(t *testing.T) {
	cases := []struct {
		name     string
		findings []Finding
		want     Verdict
	}{
		{"all pass", []Finding{{Status: CheckPass}, {Status: CheckSkip}}, VerdictPass},
		{"unverified", []Finding{{Status: CheckPass}, {Status: CheckUnverified}}, VerdictUnverified},
		{"fail wins", []Finding{{Status: CheckUnverified}, {Status: CheckFail}}, VerdictSuspect},
		{"fail wins over pass", []Finding{{Status: CheckPass}, {Status: CheckFail}}, VerdictSuspect},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, Aggregate(tc.findings))
		})
	}
}

// --- service tests ---

type fakeRepo struct {
	fingerprintSeen, podHashSeen, vehicleInMaster, driverInMaster bool
	runs                                                          []Run
	lastTenant                                                    string
}

func (f *fakeRepo) FingerprintSeen(_ context.Context, tenant, _ string) (bool, error) {
	f.lastTenant = tenant
	return f.fingerprintSeen, nil
}
func (f *fakeRepo) PODHashSeen(_ context.Context, tenant, _ string) (bool, error) {
	f.lastTenant = tenant
	return f.podHashSeen, nil
}
func (f *fakeRepo) VehicleInMaster(_ context.Context, tenant, _ string) (bool, error) {
	f.lastTenant = tenant
	return f.vehicleInMaster, nil
}
func (f *fakeRepo) DriverInMaster(_ context.Context, tenant, _ string) (bool, error) {
	f.lastTenant = tenant
	return f.driverInMaster, nil
}
func (f *fakeRepo) CreateRun(_ context.Context, run *Run) error {
	f.runs = append(f.runs, *run)
	return nil
}
func (f *fakeRepo) GetRun(_ context.Context, tenant, id string) (*Run, error) {
	for i := range f.runs {
		if f.runs[i].TenantID == tenant && f.runs[i].ID == id {
			return &f.runs[i], nil
		}
	}
	return nil, ErrNotFound
}
func (f *fakeRepo) ListRuns(_ context.Context, tenant string, _ Filter) ([]Run, int, error) {
	var out []Run
	for _, run := range f.runs {
		if run.TenantID == tenant {
			out = append(out, run)
		}
	}
	return out, len(out), nil
}

type fakeTax struct {
	res   taxverify.Result
	err   error
	calls int
}

func (f *fakeTax) Name() string { return "fake" }
func (f *fakeTax) VerifyGSTIN(_ context.Context, _ string) (taxverify.Result, error) {
	f.calls++
	return f.res, f.err
}

type fakeVahan struct {
	reg *vahan.Registration
	err error
}

func (f *fakeVahan) FetchRC(_ context.Context, _ string) (*vahan.Registration, error) {
	return f.reg, f.err
}

type fakeAlerter struct{ events []alertpipeline.IngestEvent }

func (f *fakeAlerter) Ingest(_ context.Context, ev alertpipeline.IngestEvent) error {
	f.events = append(f.events, ev)
	return nil
}

func fixedNow() time.Time { return time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC) }

func TestDocVerify_ServiceUnverifiedWhenExternalUnconfigured(t *testing.T) {
	repo := &fakeRepo{}
	svc := NewService(repo, Options{Now: fixedNow})
	run, err := svc.Verify(context.Background(), "tenant-A", "user-1", Input{
		DocType: DocTypeInvoice, DocumentNumber: "INV-1", DocumentDate: nowTime,
		PartyGSTIN: gstinValid, TotalAmount: 500,
	})
	require.NoError(t, err)
	assert.Equal(t, VerdictUnverified, run.Verdict, "unconfigured client must never mean forged")
	assert.Contains(t, run.ExternalStatus, "gstin=unconfigured")
	assert.NotEmpty(t, run.InputHash)
	assert.NotEmpty(t, run.Fingerprint)
	assert.Len(t, repo.runs, 1, "the run is persisted exactly once")
}

func TestDocVerify_ServicePassWithConfiguredExternal(t *testing.T) {
	repo := &fakeRepo{}
	tax := &fakeTax{res: taxverify.Result{Verified: true, StateCode: "27"}}
	svc := NewService(repo, Options{Now: fixedNow, TaxVerifier: tax})
	run, err := svc.Verify(context.Background(), "tenant-A", "user-1", Input{
		DocType: DocTypeInvoice, DocumentNumber: "INV-1", DocumentDate: nowTime,
		PartyGSTIN: gstinValid, TaxableAmount: 1000, TaxAmount: 180, TotalAmount: 1180,
	})
	require.NoError(t, err)
	assert.Equal(t, VerdictPass, run.Verdict)
	assert.Equal(t, 1, tax.calls)
	assert.Contains(t, run.ExternalStatus, "gstin=verified")
}

func TestDocVerify_ServiceExternalFailureIsUnverified(t *testing.T) {
	repo := &fakeRepo{}
	tax := &fakeTax{err: errors.New("portal timeout")}
	svc := NewService(repo, Options{Now: fixedNow, TaxVerifier: tax})
	run, err := svc.Verify(context.Background(), "tenant-A", "user-1", Input{
		DocType: DocTypeInvoice, DocumentNumber: "INV-1", DocumentDate: nowTime, PartyGSTIN: gstinValid,
	})
	require.NoError(t, err)
	assert.Equal(t, VerdictUnverified, run.Verdict, "an outage is not a forgery verdict")
	assert.Contains(t, finding(run.Findings, CheckGSTIN).Reason, "GST portal lookup failed")
}

func TestDocVerify_ServiceExternalNotConfiguredProvider(t *testing.T) {
	repo := &fakeRepo{}
	tax := &fakeTax{err: taxverify.ErrNotConfigured}
	svc := NewService(repo, Options{Now: fixedNow, TaxVerifier: tax})
	run, err := svc.Verify(context.Background(), "tenant-A", "user-1", Input{
		DocType: DocTypeInvoice, DocumentNumber: "INV-1", DocumentDate: nowTime, PartyGSTIN: gstinValid,
	})
	require.NoError(t, err)
	assert.Equal(t, VerdictUnverified, run.Verdict)
	assert.Contains(t, run.ExternalStatus, "gstin=unconfigured")
}

func TestDocVerify_ServiceVehicleRegistry(t *testing.T) {
	repo := &fakeRepo{vehicleInMaster: true}
	reg := &vahan.Registration{VehicleNumber: "MH01AB1234"}
	svc := NewService(repo, Options{Now: fixedNow, VehicleRegistry: &fakeVahan{reg: reg}})
	run, err := svc.Verify(context.Background(), "tenant-A", "user-1", Input{
		DocType: DocTypeLR, DocumentNumber: "LR-1", VehicleNumber: "MH01 AB 1234",
	})
	require.NoError(t, err)
	assert.Equal(t, VerdictPass, run.Verdict)
	assert.Contains(t, run.ExternalStatus, "vahan=verified")

	// A Vahan error leaves the check unverified, never suspect.
	svc = NewService(repo, Options{Now: fixedNow, VehicleRegistry: &fakeVahan{err: errors.New("down")}})
	run, err = svc.Verify(context.Background(), "tenant-A", "user-1", Input{
		DocType: DocTypeLR, DocumentNumber: "LR-2", VehicleNumber: "MH01AB1234",
	})
	require.NoError(t, err)
	assert.Equal(t, VerdictUnverified, run.Verdict)
}

func TestDocVerify_ServiceSuspectAlertsOnlyHighValue(t *testing.T) {
	repo := &fakeRepo{fingerprintSeen: true}
	alerter := &fakeAlerter{}
	svc := NewService(repo, Options{Now: fixedNow, Alerter: alerter})

	high := Input{DocType: DocTypeInvoice, DocumentNumber: "INV-HIGH", DocumentDate: nowTime,
		PartyGSTIN: gstinValid, TotalAmount: HighValueThreshold + 1}
	run, err := svc.Verify(context.Background(), "tenant-A", "user-1", high)
	require.NoError(t, err)
	assert.Equal(t, VerdictSuspect, run.Verdict)
	require.Len(t, alerter.events, 1)
	ev := alerter.events[0]
	assert.Equal(t, "docverify", ev.Source)
	assert.Equal(t, "document_suspect", ev.AlertType)
	assert.Equal(t, "tenant-A", ev.TenantID)
	assert.Equal(t, run.ID, ev.EntityID)
	require.NotNil(t, ev.MoneyAtRisk)
	assert.Equal(t, high.TotalAmount, *ev.MoneyAtRisk)

	low := high
	low.DocumentNumber = "INV-LOW"
	low.TotalAmount = HighValueThreshold - 1
	_, err = svc.Verify(context.Background(), "tenant-A", "user-1", low)
	require.NoError(t, err)
	assert.Len(t, alerter.events, 1, "low-value suspect does not alert")
}

func TestDocVerify_ServiceTenantIsolation(t *testing.T) {
	repo := &fakeRepo{}
	svc := NewService(repo, Options{Now: fixedNow})
	run, err := svc.Verify(context.Background(), "tenant-A", "user-1", Input{
		DocType: DocTypeLR, DocumentNumber: "LR-1", VehicleNumber: "MH01AB1234",
	})
	require.NoError(t, err)
	assert.Equal(t, "tenant-A", repo.lastTenant, "every lookup carries the tenant")

	_, err = svc.Get(context.Background(), "tenant-A", run.ID)
	require.NoError(t, err)

	_, err = svc.Get(context.Background(), "tenant-B", run.ID)
	assert.ErrorIs(t, err, ErrNotFound, "another tenant must never read the run")
}

func TestDocVerify_ServiceTenantRequired(t *testing.T) {
	svc := NewService(&fakeRepo{}, Options{Now: fixedNow})
	_, err := svc.Verify(context.Background(), "", "user-1", Input{DocType: DocTypeLR, DocumentNumber: "LR-1"})
	assert.ErrorIs(t, err, ErrInvalidInput)
}

func TestDocVerify_ServiceDuplicatePODHash(t *testing.T) {
	repo := &fakeRepo{podHashSeen: true}
	svc := NewService(repo, Options{Now: fixedNow})
	run, err := svc.Verify(context.Background(), "tenant-A", "user-1", Input{
		DocType: DocTypePOD, DocumentNumber: "POD-1", AttachmentHash: hashA,
	})
	require.NoError(t, err)
	assert.Equal(t, VerdictSuspect, run.Verdict)
	assert.True(t, strings.Contains(finding(run.Findings, CheckPODHash).Reason, "already used"))
}
