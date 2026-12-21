package orderintake

import (
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

// ParseCSV reads a header row plus records into payload maps keyed by the
// normalized header, so templates match "Pickup Address" and "pickup_address"
// the same way. Ragged rows keep the columns they have; blank cells are kept
// as empty strings so a mapping can fall through to its next path.
func ParseCSV(r io.Reader) ([]map[string]any, error) {
	cr := csv.NewReader(r)
	cr.FieldsPerRecord = -1
	cr.TrimLeadingSpace = true

	header, err := cr.Read()
	if errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%w: csv is empty", ErrInvalid)
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	keys := make([]string, len(header))
	for i, h := range header {
		keys[i] = NormalizeHeader(h)
	}

	var out []map[string]any
	for line := 2; ; line++ {
		rec, err := cr.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("%w: csv line %d: %v", ErrInvalid, line, err)
		}
		row := map[string]any{}
		for i, v := range rec {
			if i < len(keys) && keys[i] != "" {
				row[keys[i]] = strings.TrimSpace(v)
			}
		}
		if len(row) > 0 {
			out = append(out, row)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%w: csv has no data rows", ErrInvalid)
	}
	return out, nil
}

// EmailAttachment is one raw attachment of an inbound mail. Content is
// base64 as mail providers deliver it; intake never fetches mail itself.
type EmailAttachment struct {
	Filename      string `json:"filename"`
	ContentType   string `json:"content_type"`
	ContentBase64 string `json:"content_base64"`
}

// InboundEmail is the raw email JSON a mail provider posts to the webhook.
// TenantID and IdempotencyKey let the provider scope the message; the
// X-Tenant-ID header and Idempotency-Key header override them.
type InboundEmail struct {
	From           string            `json:"from"`
	Subject        string            `json:"subject"`
	Body           string            `json:"body"`
	Attachments    []EmailAttachment `json:"attachments"`
	MessageID      string            `json:"message_id"`
	TenantID       string            `json:"tenant_id"`
	IdempotencyKey string            `json:"idempotency_key"`
	Mapping        Mapping           `json:"mapping"`
}

// ParseEmail decodes the provider payload and builds the mapping input:
// the mail envelope plus `body_fields` parsed from `key: value` lines (or a
// JSON object body) and `attachment_names`.
func ParseEmail(r io.Reader) (*InboundEmail, map[string]any, error) {
	var in InboundEmail
	dec := json.NewDecoder(io.LimitReader(r, 8<<20))
	if err := dec.Decode(&in); err != nil {
		return nil, nil, fmt.Errorf("%w: invalid email json: %v", ErrInvalid, err)
	}
	if strings.TrimSpace(in.From) == "" && strings.TrimSpace(in.Subject) == "" && strings.TrimSpace(in.Body) == "" {
		return nil, nil, fmt.Errorf("%w: email needs from, subject or body", ErrInvalid)
	}

	attachments := make([]any, 0, len(in.Attachments))
	names := make([]string, 0, len(in.Attachments))
	for _, a := range in.Attachments {
		attachments = append(attachments, map[string]any{
			"filename":     a.Filename,
			"content_type": a.ContentType,
		})
		if a.Filename != "" {
			names = append(names, a.Filename)
		}
	}
	payload := map[string]any{
		"from":             in.From,
		"subject":          in.Subject,
		"body":             in.Body,
		"attachments":      attachments,
		"body_fields":      BodyFields(in.Body),
		"attachment_names": strings.Join(names, ", "),
	}
	return &in, payload, nil
}

// BodyFields extracts simple order fields from a free-form mail body. JSON
// object bodies use their keys; otherwise each `key: value` or `key = value`
// line contributes the first value per normalized key.
func BodyFields(body string) map[string]any {
	out := map[string]any{}
	trimmed := strings.TrimSpace(body)
	if strings.HasPrefix(trimmed, "{") {
		var obj map[string]any
		if json.Unmarshal([]byte(trimmed), &obj) == nil {
			for k, v := range obj {
				if key := NormalizeHeader(k); key != "" {
					out[key] = fmt.Sprint(v)
				}
			}
			return out
		}
	}
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		i := strings.IndexAny(line, ":=")
		if i <= 0 {
			continue
		}
		key := NormalizeHeader(line[:i])
		val := strings.TrimSpace(line[i+1:])
		if key == "" || val == "" {
			continue
		}
		if _, seen := out[key]; !seen {
			out[key] = val
		}
	}
	return out
}

// DecodeJSONMap reads one JSON object; an empty body is an error, never an
// empty order.
func DecodeJSONMap(r io.Reader) (map[string]any, error) {
	var m map[string]any
	dec := json.NewDecoder(io.LimitReader(r, 8<<20))
	if err := dec.Decode(&m); err != nil {
		return nil, fmt.Errorf("%w: invalid json: %v", ErrInvalid, err)
	}
	if m == nil {
		return nil, fmt.Errorf("%w: json object expected", ErrInvalid)
	}
	return m, nil
}
