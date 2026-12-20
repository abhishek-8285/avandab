package handlers

import (
	"encoding/csv"
	"fmt"
	"net/http"
	"strconv"
)

// csvSafe neutralizes spreadsheet formula injection: a cell beginning with
// =, +, -, @, tab or CR is executed as a formula by Excel/Sheets. Prefixing
// with an apostrophe keeps the value as text (the apostrophe is not shown).
func csvSafe(s string) string {
	if s == "" {
		return s
	}
	switch s[0] {
	case '=', '+', '-', '@', '\t', '\r':
		// Keep plain numbers numeric ("-9.1"), only neutralize formulas.
		if _, err := strconv.ParseFloat(s, 64); err == nil {
			return s
		}
		return "'" + s
	}
	return s
}

// writeCSV writes UTF-8 CSV with BOM and attachment headers.
func writeCSV(w http.ResponseWriter, filename string, header []string, rows [][]string, maxRows int, nextURL string) {
	if maxRows <= 0 {
		maxRows = 50000
	}

	truncated := false
	if len(rows) > maxRows {
		rows = rows[:maxRows]
		truncated = true
	}

	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	w.Header().Set("X-Export-Rows", strconv.Itoa(len(rows)))

	if truncated && nextURL != "" {
		w.Header().Set("Link", fmt.Sprintf(`<%s>; rel="next"`, nextURL))
	}

	// UTF-8 BOM for Excel compatibility
	_, _ = w.Write([]byte{0xEF, 0xBB, 0xBF})

	safeHeader := make([]string, len(header))
	for i, h := range header {
		safeHeader[i] = csvSafe(h)
	}
	safeRows := make([][]string, len(rows))
	for i, row := range rows {
		safeRow := make([]string, len(row))
		for j, cell := range row {
			safeRow[j] = csvSafe(cell)
		}
		safeRows[i] = safeRow
	}

	cw := csv.NewWriter(w)
	_ = cw.Write(safeHeader)
	_ = cw.WriteAll(safeRows)
	cw.Flush()
}
