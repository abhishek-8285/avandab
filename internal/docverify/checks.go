package docverify

import (
	"fmt"
	"math"
	"strings"
	"time"

	"transport-app/internal/validate"
)

const (
	// AmountTolerance absorbs paise rounding between line totals, tax and the
	// printed invoice total. Anything above one rupee is a real mismatch.
	AmountTolerance = 1.0
	// HighValueThreshold is the document value at or above which a SUSPECT
	// verdict raises an alert through the canonical pipeline.
	HighValueThreshold = 100000.0
)

// validGSTStateCodes is the GSTN state-code set: 01-38 plus 97 (Other
// Territory) and 99 (Centre Jurisdiction).
var validGSTStateCodes = func() map[string]bool {
	m := map[string]bool{"97": true, "99": true}
	for i := 1; i <= 38; i++ {
		m[fmt.Sprintf("%02d", i)] = true
	}
	return m
}()

// Aggregate folds findings into one verdict: any FAIL is SUSPECT; else any
// UNVERIFIED is UNVERIFIED; else PASS. SKIP never decides.
func Aggregate(findings []Finding) Verdict {
	unverified := false
	for _, f := range findings {
		switch f.Status {
		case CheckFail:
			return VerdictSuspect
		case CheckUnverified:
			unverified = true
		}
	}
	if unverified {
		return VerdictUnverified
	}
	return VerdictPass
}

// Evaluate runs every check against the collected facts. It is pure: the same
// input and facts always produce the same findings.
func Evaluate(in Input, f Facts) (Verdict, []Finding) {
	in = in.Normalize()
	if f.Now.IsZero() {
		f.Now = time.Now().UTC()
	}
	findings := []Finding{
		named(CheckGSTIN, checkGSTIN(in, f)),
		named(CheckDocumentNo, checkDocumentNumber(in, f)),
		named(CheckFingerprint, checkFingerprint(in, f)),
		named(CheckVehicle, checkVehicle(in, f)),
		named(CheckAmounts, checkAmounts(in)),
		named(CheckEWayBill, checkEWayBill(in, f)),
		named(CheckPODHash, checkPODHash(in, f)),
		named(CheckDriverMaster, checkDriverMaster(in, f)),
	}
	return Aggregate(findings), findings
}

func named(check string, f Finding) Finding {
	f.Check = check
	return f
}

func pass(format string, args ...any) Finding {
	return Finding{Status: CheckPass, Reason: fmt.Sprintf(format, args...)}
}
func skip(reason string) Finding       { return Finding{Status: CheckSkip, Reason: reason} }
func unverified(reason string) Finding { return Finding{Status: CheckUnverified, Reason: reason} }
func failf(format string, args ...any) Finding {
	return Finding{Status: CheckFail, Reason: fmt.Sprintf(format, args...)}
}

func checkGSTIN(in Input, f Facts) Finding {
	g := in.PartyGSTIN
	if g == "" {
		if in.DocType == DocTypeInvoice || in.DocType == DocTypeEWayBill {
			return failf("GSTIN is required on an invoice / e-way bill")
		}
		return skip("no GSTIN on this document type")
	}
	if !validate.ValidGSTIN(g) {
		return failf("GSTIN %q is not in the 15-character GSTIN format", g)
	}
	if !validate.ValidGSTINChecksum(g) {
		return failf("GSTIN %q fails the mod-36 check digit", g)
	}
	state := g[:2]
	if !validGSTStateCodes[state] {
		return failf("GSTIN state code %s is not an Indian state code", state)
	}
	if in.SupplierStateCode != "" && state != in.SupplierStateCode {
		return failf("GSTIN state code %s does not match document state code %s", state, in.SupplierStateCode)
	}
	if f.GSTINVerified == nil {
		note := f.GSTINNote
		if note == "" {
			note = "taxverify not configured"
		}
		return unverified("format, checksum and state code are valid; registration needs the GST portal (" + note + ")")
	}
	if !*f.GSTINVerified {
		return failf("GST portal does not recognise %s as a registered GSTIN", g)
	}
	if f.GSTINStateCode != "" && f.GSTINStateCode != state {
		return failf("GST portal state code %s does not match GSTIN prefix %s", f.GSTINStateCode, state)
	}
	return pass("GSTIN format, checksum, state code and registration verified")
}

func checkDocumentNumber(in Input, f Facts) Finding {
	n := in.DocumentNumber
	if n == "" {
		return failf("document number is empty")
	}
	if in.DocType == DocTypeInvoice && !invoiceNumberRe.MatchString(n) {
		return failf("invoice number %q is not 1-16 alphanumeric / - characters", n)
	}
	if in.DocumentDate == "" {
		if in.DocType == DocTypeInvoice || in.DocType == DocTypeEWayBill {
			return failf("document date is required on an invoice / e-way bill")
		}
		return pass("document number %q is well formed", n)
	}
	d, ok := parseDate(in.DocumentDate)
	if !ok {
		return failf("document date %q is not a valid date", in.DocumentDate)
	}
	if d.After(f.Now.Add(24 * time.Hour)) {
		return failf("document date %s is in the future", in.DocumentDate)
	}
	return pass("document number %q and date %s are well formed", n, in.DocumentDate)
}

func checkFingerprint(in Input, f Facts) Finding {
	if in.DocType != DocTypeInvoice {
		return skip("fingerprint duplicate detection applies to invoices")
	}
	if f.InvoiceFingerprintSeen {
		return failf("another invoice with the same number, date, amount and party GSTIN was already verified in this tenant")
	}
	return pass("no prior invoice with this fingerprint in the tenant")
}

func checkVehicle(in Input, f Facts) Finding {
	v := in.VehicleNumber
	if v == "" {
		if in.DocType == DocTypeEWayBill || in.DocType == DocTypeLR {
			return failf("vehicle number is required on an e-way bill / LR")
		}
		return skip("no vehicle number on this document type")
	}
	if !validate.ValidVehicleReg(v) {
		return failf("vehicle registration %q is not a valid Indian registration format", v)
	}
	if !f.VehicleInMaster {
		return failf("vehicle %s is not registered in this tenant's fleet", v)
	}
	if f.VehicleVerified == nil {
		note := f.VehicleNote
		if note == "" {
			note = "Vahan not configured"
		}
		return unverified("registration format and tenant master match; RC ownership needs Vahan (" + note + ")")
	}
	if !*f.VehicleVerified {
		return failf("Vahan does not recognise vehicle %s", v)
	}
	return pass("vehicle registration format, tenant master and Vahan RC verified")
}

func checkAmounts(in Input) Finding {
	if in.DocType != DocTypeInvoice {
		return skip("amount arithmetic applies to invoices")
	}
	if in.TaxableAmount == 0 && in.TaxAmount == 0 && in.LineTotal == 0 && in.TotalAmount == 0 {
		return skip("no amounts supplied")
	}
	for name, v := range map[string]float64{
		"taxable_amount": in.TaxableAmount,
		"tax_amount":     in.TaxAmount,
		"line_total":     in.LineTotal,
		"total_amount":   in.TotalAmount,
	} {
		if v < 0 {
			return failf("%s is negative (%.2f)", name, v)
		}
	}
	if in.LineTotal > 0 && in.TaxableAmount > 0 && math.Abs(in.LineTotal-in.TaxableAmount) > AmountTolerance {
		return failf("line total %.2f does not match taxable amount %.2f (tolerance %.2f)", in.LineTotal, in.TaxableAmount, AmountTolerance)
	}
	if in.TaxableAmount > 0 && math.Abs(in.TaxableAmount+in.TaxAmount-in.TotalAmount) > AmountTolerance {
		return failf("taxable %.2f + tax %.2f != invoice total %.2f (tolerance %.2f)", in.TaxableAmount, in.TaxAmount, in.TotalAmount, AmountTolerance)
	}
	if in.LineTotal > 0 && in.TaxAmount > 0 && math.Abs(in.LineTotal+in.TaxAmount-in.TotalAmount) > AmountTolerance {
		return failf("line total %.2f + tax %.2f != invoice total %.2f (tolerance %.2f)", in.LineTotal, in.TaxAmount, in.TotalAmount, AmountTolerance)
	}
	return pass("line total, taxable amount, tax and invoice total reconcile within %.2f", AmountTolerance)
}

func checkEWayBill(in Input, f Facts) Finding {
	number := in.EWBNumber
	if number == "" {
		if in.DocType == DocTypeEWayBill {
			return failf("e-way bill number is required on an e-way bill document")
		}
		return skip("no e-way bill attached")
	}
	if !ewbNumberRe.MatchString(number) {
		return failf("e-way bill number %q is not 12 digits", number)
	}
	ewbDate, ok := parseDate(in.EWBDate)
	if !ok {
		return failf("e-way bill date %q is missing or invalid", in.EWBDate)
	}
	if invDate, ok := parseDate(in.DocumentDate); ok {
		if ewbDate.Before(invDate) {
			return failf("e-way bill dated %s, before the invoice date %s", in.EWBDate, in.DocumentDate)
		}
		if in.EWBValidUntil != "" {
			validUntil, ok := parseDate(in.EWBValidUntil)
			if !ok {
				return failf("e-way bill valid-until %q is invalid", in.EWBValidUntil)
			}
			if validUntil.Before(invDate) {
				return failf("e-way bill valid-until %s is before the invoice date %s", in.EWBValidUntil, in.DocumentDate)
			}
		}
	}
	if f.Now.After(ewbDate.AddDate(0, 0, 30)) {
		return pass("e-way bill number and date ordering are consistent (older than 30 days; portal check advised)")
	}
	return pass("e-way bill number and date ordering are consistent")
}

func checkPODHash(in Input, f Facts) Finding {
	h := in.AttachmentHash
	if h == "" {
		if in.DocType == DocTypePOD {
			return failf("POD attachment hash is missing")
		}
		return skip("no attachment hash")
	}
	if !sha256HexRe.MatchString(h) {
		return failf("attachment hash is not a sha256 hex digest")
	}
	if f.PODHashSeen {
		return failf("this attachment hash was already used on another POD in this tenant")
	}
	return pass("attachment hash is well formed and not reused in the tenant")
}

func checkDriverMaster(in Input, f Facts) Finding {
	if in.DriverRef == "" {
		return skip("no driver reference")
	}
	if !f.DriverInMaster {
		return failf("driver reference %q is not in this tenant's driver master", in.DriverRef)
	}
	return pass("driver reference exists in the tenant master")
}

// ReasonSummary joins the non-pass reasons for alert messages.
func ReasonSummary(findings []Finding) string {
	var reasons []string
	for _, f := range findings {
		if f.Status == CheckFail || f.Status == CheckUnverified {
			reasons = append(reasons, f.Check+": "+f.Reason)
		}
	}
	return strings.Join(reasons, "; ")
}
