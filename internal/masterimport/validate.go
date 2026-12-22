package masterimport

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

// ParseDate accepts the template's configured layout and, as a fallback,
// ISO 8601. Returns the canonical YYYY-MM-DD form.
func ParseDate(raw, format string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("empty date")
	}
	layout, ok := DateLayouts[format]
	if !ok {
		layout = DateLayouts["YYYY-MM-DD"]
	}
	var lastErr error
	for _, l := range []string{layout, "2006-01-02"} {
		if t, err := time.Parse(l, raw); err == nil {
			return t.Format("2006-01-02"), nil
		} else {
			lastErr = err
		}
	}
	return "", fmt.Errorf("cannot parse date %q as %s (%v)", raw, format, lastErr)
}

func normalizeNumber(raw string) (float64, error) {
	s := strings.TrimSpace(raw)
	s = strings.ReplaceAll(s, ",", "")
	s = strings.ReplaceAll(s, " ", "")
	s = strings.TrimPrefix(s, "₹")
	s = strings.TrimPrefix(s, "Rs.")
	s = strings.TrimPrefix(s, "Rs")
	s = strings.TrimPrefix(s, "INR")
	if s == "" {
		return 0, errors.New("empty number")
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid number %q", raw)
	}
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, fmt.Errorf("invalid number %q", raw)
	}
	return v, nil
}

func normalizeInt(raw string) (int64, error) {
	v, err := normalizeNumber(raw)
	if err != nil {
		return 0, err
	}
	if math.Trunc(v) != v {
		return 0, fmt.Errorf("%q is not a whole number", raw)
	}
	return int64(v), nil
}

func contains(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

// ValidateRow normalizes one mapped record and reports every field error.
// A row is importable only when the returned error slice is empty.
func ValidateRow(entity EntityType, fields map[string]string, opts Options) (map[string]string, []ValidationError) {
	opts = opts.Normalized()
	out := map[string]string{}
	var errs []ValidationError
	add := func(field, msg string) { errs = append(errs, ValidationError{Field: field, Message: msg}) }

	for _, f := range Fields(entity) {
		raw := strings.TrimSpace(fields[f.Name])
		if raw == "" {
			if f.Default != "" {
				out[f.Name] = f.Default
			} else if f.Required {
				add(f.Name, "is required")
			}
			continue
		}
		switch f.Kind {
		case KindDate:
			d, err := ParseDate(raw, opts.DateFormat)
			if err != nil {
				add(f.Name, err.Error())
				continue
			}
			out[f.Name] = d
		case KindInt:
			n, err := normalizeInt(raw)
			if err != nil {
				add(f.Name, err.Error())
				continue
			}
			out[f.Name] = strconv.FormatInt(n, 10)
		case KindFloat:
			v, err := normalizeNumber(raw)
			if err != nil {
				add(f.Name, err.Error())
				continue
			}
			out[f.Name] = strconv.FormatFloat(v, 'f', -1, 64)
		case KindEnum:
			v := strings.ToLower(raw)
			if f.Upper {
				v = strings.ToUpper(raw)
			}
			if !contains(f.Allowed, v) {
				add(f.Name, fmt.Sprintf("must be one of %s", strings.Join(f.Allowed, ", ")))
				continue
			}
			out[f.Name] = v
		default:
			out[f.Name] = raw
		}
	}

	if entity == EntityRoute {
		if s, d := out["source"], out["destination"]; s != "" && d != "" && strings.EqualFold(s, d) {
			add("destination", "must differ from source")
		}
	}
	if entity == EntityVehicle {
		if out["vehicle_number"] == "" && out["registration_number"] != "" {
			out["vehicle_number"] = out["registration_number"]
		}
	}
	return out, errs
}

// NaturalKey returns the tenant-local lookup fields for dedupe. The default
// is the master's natural key; a template dedupe_key overrides it.
func NaturalKey(entity EntityType, opts Options, fields map[string]string) (map[string]string, error) {
	if key := strings.TrimSpace(opts.Normalized().DedupeKey); key != "" {
		v := strings.TrimSpace(fields[key])
		if v == "" {
			return nil, fmt.Errorf("dedupe key %s is empty", key)
		}
		return map[string]string{key: v}, nil
	}
	one := func(field string) (map[string]string, error) {
		v := strings.TrimSpace(fields[field])
		if v == "" {
			return nil, fmt.Errorf("natural key %s is empty", field)
		}
		return map[string]string{field: v}, nil
	}
	switch entity {
	case EntityVehicle:
		return one("registration_number")
	case EntityDriver:
		return one("phone")
	case EntityCustomer:
		return one("phone")
	case EntityFreightRate:
		return one("contract_number")
	case EntityRoute:
		s, d := strings.TrimSpace(fields["source"]), strings.TrimSpace(fields["destination"])
		if s == "" || d == "" {
			return nil, errors.New("route natural key needs source and destination")
		}
		return map[string]string{"source": s, "destination": d}, nil
	}
	return nil, errors.New("unknown entity")
}

// NaturalKeyLabel explains the dedupe key in the UI.
func NaturalKeyLabel(entity EntityType, opts Options) string {
	if k := strings.TrimSpace(opts.Normalized().DedupeKey); k != "" {
		return k
	}
	switch entity {
	case EntityVehicle:
		return "registration_number"
	case EntityDriver, EntityCustomer:
		return "phone"
	case EntityFreightRate:
		return "contract_number"
	case EntityRoute:
		return "source + destination"
	}
	return ""
}
