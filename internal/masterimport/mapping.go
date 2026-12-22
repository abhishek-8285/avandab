package masterimport

import (
	"sort"
	"strings"
	"unicode"
)

// NormalizeHeader lower-cases a spreadsheet header and drops everything that
// is not a letter or digit, so "Vehicle Reg. No." and "vehicle_reg_no" match.
func NormalizeHeader(h string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(h)) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// SuggestMapping deterministically matches headers to entity fields: field
// name first, then the field label, then aliases. One field is matched at most
// once and the first header wins, so the result is stable for a given file.
func SuggestMapping(headers []string, entity EntityType) map[string]string {
	fields := Fields(entity)
	used := map[string]bool{}
	out := map[string]string{}

	for _, h := range headers {
		norm := NormalizeHeader(h)
		if norm == "" {
			continue
		}
		best := ""
		bestRank := 1 << 30
		for _, f := range fields {
			if used[f.Name] {
				continue
			}
			names := append([]string{f.Name, f.Label}, f.Aliases...)
			for i, n := range names {
				if NormalizeHeader(n) != norm {
					continue
				}
				if i < bestRank {
					best, bestRank = f.Name, i
				}
			}
		}
		if best != "" {
			out[h] = best
			used[best] = true
		}
	}
	return out
}

// ApplyMapping turns one raw record into entity fields using header->field.
// Unmapped headers are ignored; a field mapped twice keeps the value of the
// header that appears first in the record (sorted for determinism, since maps
// are unordered).
func ApplyMapping(raw map[string]string, columnMap map[string]string) map[string]string {
	out := map[string]string{}
	headers := make([]string, 0, len(raw))
	for h := range raw {
		headers = append(headers, h)
	}
	sort.Strings(headers)
	for _, h := range headers {
		field := strings.TrimSpace(columnMap[h])
		if field == "" {
			continue
		}
		if _, seen := out[field]; seen {
			continue
		}
		out[field] = strings.TrimSpace(raw[h])
	}
	return out
}

// ValidateColumnMap checks headers->fields against the entity catalog and
// rejects duplicate field targets.
func ValidateColumnMap(entity EntityType, columnMap map[string]string) error {
	targets := map[string]string{}
	for header, field := range columnMap {
		field = strings.TrimSpace(field)
		if field == "" {
			continue
		}
		if _, ok := FieldByName(entity, field); !ok {
			return &ValidationError{Field: header, Message: "unknown target field " + field}
		}
		if prev, dup := targets[field]; dup {
			return &ValidationError{Field: header, Message: "field " + field + " is already mapped from " + prev}
		}
		targets[field] = header
	}
	return nil
}

// Headers returns the sorted header names of a raw record map.
func Headers(rows []*Row) []string {
	seen := map[string]bool{}
	var out []string
	for _, r := range rows {
		for h := range r.Raw {
			if !seen[h] {
				seen[h] = true
				out = append(out, h)
			}
		}
		if len(out) > 0 {
			break
		}
	}
	sort.Strings(out)
	return out
}
