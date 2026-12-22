package epod

import (
	"fmt"
	"math"
	"sort"
	"time"
)

// Attachment carries what the upload path knows about one POD artifact. SHA256
// is the content hash, so the same photo re-uploaded under a new filename is
// still recognized as a duplicate.
type Attachment struct {
	URL       string `json:"url"`
	SHA256    string `json:"sha256"`
	MIME      string `json:"mime"`
	SizeBytes int64  `json:"size_bytes"`
}

// Submission is everything the detector is allowed to look at. It is built by
// Service from the stop row plus the request payload, never from live state
// inside the rule functions - so every rule is deterministic and unit-testable.
type Submission struct {
	TripID string
	StopID string

	PODURL       string
	SignatureURL string

	OTPRequired bool
	OTPVerified bool

	StopLat *float64
	StopLng *float64
	PODLat  *float64
	PODLng  *float64

	ArrivedAt      *time.Time
	PlannedArrival *time.Time
	PODAt          time.Time

	BookedQuantity    float64
	DeliveredQuantity float64

	// PriorPOD is true when the stop already carried a verified POD before
	// this submission - a second POD is an integrity event. The caller takes
	// the reading before saving the new POD.
	PriorPOD bool

	Attachments        []Attachment
	PriorPhotoHashes   []string
	PriorSignatureHash []string
}

// Finding is one rule hit, before persistence.
type Finding struct {
	Type       string         `json:"type"`
	Severity   string         `json:"severity"`
	AssignedTo string         `json:"assigned_to"`
	Evidence   map[string]any `json:"evidence"`
}

const (
	defaultGPSThresholdMeters = 500.0
	defaultExcessiveDelay     = 12 * time.Hour
	maxAttachmentBytes        = 10 << 20
)

var allowedAttachmentMIME = map[string]bool{
	"image/jpeg":      true,
	"image/png":       true,
	"image/webp":      true,
	"application/pdf": true,
}

// ResponsibleParty derives accountability from the exception class:
// location/time defects are the driver's, signature/shortfall the consignee's,
// duplicates and attachment integrity the ops desk's.
func ResponsibleParty(exceptionType string) string {
	switch exceptionType {
	case TypeMissingSignature, TypeOTPMismatch, TypeQuantityShortfall:
		return ResponsibleConsignee
	case TypeDuplicatePOD, TypeDuplicatePhoto, TypeSuspiciousAttachment:
		return ResponsibleOps
	default: // missing_photo, gps_mismatch, timestamp_*
		return ResponsibleDriver
	}
}

// SeverityFor pins each rule's severity. OTP and duplicate POD are the two
// that can hide a failed delivery, so they are critical.
func SeverityFor(exceptionType string) string {
	switch exceptionType {
	case TypeOTPMismatch, TypeDuplicatePOD:
		return SeverityCritical
	case TypeMissingPhoto, TypeGPSMismatch, TypeTimestampBeforeArrival, TypeQuantityShortfall:
		return SeverityHigh
	case TypeMissingSignature, TypeDuplicatePhoto, TypeTimestampExcessiveDelay, TypeSuspiciousAttachment:
		return SeverityMedium
	default:
		return SeverityLow
	}
}

// Evaluate runs every deterministic rule and returns at most one finding per
// type (a per-type rule is already the dedupe unit).
func Evaluate(s Submission) []Finding {
	byType := map[string]*Finding{}
	add := func(f Finding) {
		if prev, ok := byType[f.Type]; ok {
			mergeEvidence(prev, &f)
			return
		}
		cp := f
		byType[f.Type] = &cp
	}

	if s.SignatureURL == "" {
		add(Finding{Type: TypeMissingSignature, Evidence: map[string]any{
			"signature_url": "",
			"stop_id":       s.StopID,
		}})
	}
	if s.PODURL == "" {
		add(Finding{Type: TypeMissingPhoto, Evidence: map[string]any{
			"pod_url": "",
			"stop_id": s.StopID,
		}})
	}
	if s.OTPRequired && !s.OTPVerified {
		add(Finding{Type: TypeOTPMismatch, Evidence: map[string]any{
			"otp_required": true,
			"otp_verified": false,
			"stop_id":      s.StopID,
		}})
	}

	// GPS: only judge when both sides actually carry coordinates.
	if s.StopLat != nil && s.StopLng != nil && s.PODLat != nil && s.PODLng != nil {
		dist := haversineMeters(*s.StopLat, *s.StopLng, *s.PODLat, *s.PODLng)
		if dist > defaultGPSThresholdMeters {
			add(Finding{Type: TypeGPSMismatch, Evidence: map[string]any{
				"distance_m":     math.Round(dist*10) / 10,
				"threshold_m":    defaultGPSThresholdMeters,
				"stop_lat":       *s.StopLat,
				"stop_lng":       *s.StopLng,
				"pod_lat":        *s.PODLat,
				"pod_lng":        *s.PODLng,
				"assigned_party": ResponsibleDriver,
			}})
		}
	}

	// Time: a POD before the recorded arrival is physically impossible; one
	// far past arrival/plan hides a late, unattended delivery.
	if s.ArrivedAt != nil {
		if s.PODAt.Before(*s.ArrivedAt) {
			add(Finding{Type: TypeTimestampBeforeArrival, Evidence: map[string]any{
				"pod_at":     s.PODAt.UTC().Format(time.RFC3339),
				"arrived_at": s.ArrivedAt.UTC().Format(time.RFC3339),
			}})
		}
	}
	if ref := s.ArrivedAt; ref != nil {
		if s.PODAt.After(ref.Add(defaultExcessiveDelay)) {
			add(Finding{Type: TypeTimestampExcessiveDelay, Evidence: map[string]any{
				"pod_at":       s.PODAt.UTC().Format(time.RFC3339),
				"reference_at": ref.UTC().Format(time.RFC3339),
				"threshold_h":  defaultExcessiveDelay.Hours(),
			}})
		}
	} else if s.PlannedArrival != nil && s.PODAt.After(s.PlannedArrival.Add(defaultExcessiveDelay)) {
		add(Finding{Type: TypeTimestampExcessiveDelay, Evidence: map[string]any{
			"pod_at":      s.PODAt.UTC().Format(time.RFC3339),
			"planned_at":  s.PlannedArrival.UTC().Format(time.RFC3339),
			"threshold_h": defaultExcessiveDelay.Hours(),
		}})
	}

	if s.BookedQuantity > 0 && s.DeliveredQuantity < s.BookedQuantity {
		add(Finding{Type: TypeQuantityShortfall, Evidence: map[string]any{
			"booked_quantity":    s.BookedQuantity,
			"delivered_quantity": s.DeliveredQuantity,
			"shortfall":          s.BookedQuantity - s.DeliveredQuantity,
		}})
	}
	if s.PriorPOD {
		add(Finding{Type: TypeDuplicatePOD, Evidence: map[string]any{
			"stop_id": s.StopID,
			"trip_id": s.TripID,
		}})
	}

	// Photo hashes: duplicates inside this submission or against history.
	seen := map[string]int{}
	priorPhoto := toSet(s.PriorPhotoHashes)
	priorSig := toSet(s.PriorSignatureHash)
	for _, a := range s.Attachments {
		if a.SHA256 == "" {
			continue
		}
		seen[a.SHA256]++
		if seen[a.SHA256] > 1 || priorPhoto[a.SHA256] || priorSig[a.SHA256] {
			add(Finding{Type: TypeDuplicatePhoto, Evidence: map[string]any{
				"sha256": a.SHA256,
				"url":    a.URL,
			}})
		}
	}
	// A signature that is byte-identical to the delivery photo is a re-used
	// image, not a consignee signature.
	for _, a := range s.Attachments {
		if a.URL != s.SignatureURL || a.SHA256 == "" {
			continue
		}
		for _, b := range s.Attachments {
			if b.URL != s.PODURL {
				continue
			}
			if b.SHA256 == a.SHA256 {
				add(Finding{Type: TypeDuplicatePhoto, Evidence: map[string]any{
					"sha256": a.SHA256,
					"reason": "signature identical to delivery photo",
				}})
			}
		}
	}

	for _, a := range s.Attachments {
		reason := ""
		switch {
		case a.SizeBytes <= 0:
			reason = "empty attachment"
		case a.SizeBytes > maxAttachmentBytes:
			reason = "attachment too large"
		case a.MIME != "" && !allowedAttachmentMIME[a.MIME]:
			reason = "unsupported mime"
		}
		if reason != "" {
			add(Finding{Type: TypeSuspiciousAttachment, Evidence: map[string]any{
				"url":        a.URL,
				"mime":       a.MIME,
				"size_bytes": a.SizeBytes,
				"reason":     reason,
			}})
		}
	}

	out := make([]Finding, 0, len(byType))
	for _, f := range byType {
		if f.Severity == "" {
			f.Severity = SeverityFor(f.Type)
		}
		if f.AssignedTo == "" {
			f.AssignedTo = ResponsibleParty(f.Type)
		}
		out = append(out, *f)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Type < out[j].Type })
	return out
}

func mergeEvidence(dst, src *Finding) {
	if dst.Evidence == nil {
		dst.Evidence = map[string]any{}
	}
	for k, v := range src.Evidence {
		if _, exists := dst.Evidence[k]; !exists {
			dst.Evidence[k] = v
		}
	}
	// Keep every offending URL for attachment rules instead of only the first.
	if url, ok := src.Evidence["url"].(string); ok && url != "" {
		urls, _ := dst.Evidence["urls"].([]string)
		urls = append(urls, url)
		dst.Evidence["urls"] = urls
	}
}

func toSet(in []string) map[string]bool {
	out := make(map[string]bool, len(in))
	for _, v := range in {
		if v != "" {
			out[v] = true
		}
	}
	return out
}

// haversineMeters is the great-circle distance between two coordinates.
func haversineMeters(lat1, lng1, lat2, lng2 float64) float64 {
	const earthRadiusM = 6371000.0
	toRad := func(d float64) float64 { return d * math.Pi / 180 }
	dLat := toRad(lat2 - lat1)
	dLng := toRad(lng2 - lng1)
	a := math.Sin(dLat/2)*math.Sin(dLat/2) +
		math.Cos(toRad(lat1))*math.Cos(toRad(lat2))*math.Sin(dLng/2)*math.Sin(dLng/2)
	return 2 * earthRadiusM * math.Atan2(math.Sqrt(a), math.Sqrt(1-a))
}

// DedupeKey is the per-stop, per-type identity used by the live unique index:
// re-running detection for the same POD never opens a second live exception.
func DedupeKey(stopID, tripID, exceptionType string) string {
	scope := stopID
	if scope == "" {
		scope = tripID
	}
	if scope == "" {
		scope = "global"
	}
	return fmt.Sprintf("%s:%s", scope, exceptionType)
}
