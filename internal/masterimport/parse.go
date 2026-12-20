package masterimport

import (
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"strings"
)

// MaxImportRows bounds one upload; the HTTP layer caps the body size too.
const MaxImportRows = 20000

// ParseCSV reads a CSV stream into header names and header->value records.
// The header row is trimmed, a UTF-8 BOM is dropped, blank headers become
// column_N and duplicates get a " (2)" suffix so no cell is silently lost.
func ParseCSV(r io.Reader) ([]string, []map[string]string, error) {
	cr := csv.NewReader(r)
	cr.FieldsPerRecord = -1 // variable width handled below with a clear error
	cr.TrimLeadingSpace = true

	first, err := cr.Read()
	if err != nil {
		if errors.Is(err, io.EOF) {
			return nil, nil, errors.New("file is empty")
		}
		return nil, nil, fmt.Errorf("read header: %w", err)
	}
	headers := make([]string, len(first))
	seen := map[string]int{}
	for i, h := range first {
		h = strings.TrimSpace(strings.TrimPrefix(h, "\ufeff"))
		if h == "" {
			h = fmt.Sprintf("column_%d", i+1)
		}
		if n, dup := seen[h]; dup {
			seen[h] = n + 1
			h = fmt.Sprintf("%s (%d)", h, n+1)
		} else {
			seen[h] = 1
		}
		headers[i] = h
	}

	var rows []map[string]string
	for lineNo := 2; ; lineNo++ {
		rec, err := cr.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, nil, fmt.Errorf("row %d: %w", lineNo, err)
		}
		if len(rec) != len(headers) {
			return nil, nil, fmt.Errorf("row %d: expected %d columns, got %d", lineNo, len(headers), len(rec))
		}
		row := make(map[string]string, len(headers))
		empty := true
		for i, h := range headers {
			v := strings.TrimSpace(rec[i])
			if v != "" {
				empty = false
			}
			row[h] = v
		}
		if empty {
			continue // trailing blank lines are common in exported sheets
		}
		if len(rows) >= MaxImportRows {
			return nil, nil, fmt.Errorf("file has more than %d rows; split it first", MaxImportRows)
		}
		rows = append(rows, row)
	}
	if len(rows) == 0 {
		return headers, nil, errors.New("file has a header but no data rows")
	}
	return headers, rows, nil
}
