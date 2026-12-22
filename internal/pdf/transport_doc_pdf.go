package pdf

import (
	"bytes"
	"fmt"
	"strings"
	"time"

	"github.com/go-pdf/fpdf"
)

// TransportDocPDFField is one label/value line on a transport document.
type TransportDocPDFField struct {
	Label string
	Value string
}

// TransportDocPDFItem is one material/consignment line.
type TransportDocPDFItem struct {
	Description string
	Packages    int
	WeightKg    float64
	Amount      float64
}

// TransportDocPDFData is the render input for LR, hire slip, loading
// challan and lorry arrival PDFs. One renderer keeps the four document
// faces consistent while each handler chooses its own fields.
type TransportDocPDFData struct {
	Title          string
	CompanyName    string
	DocumentNumber string
	DocumentDate   time.Time
	Status         string
	Fields         []TransportDocPDFField
	Items          []TransportDocPDFItem
	Totals         []TransportDocPDFField
	Notes          []string
	Signatures     []string
}

// GenerateTransportDocPDF renders an A4 transport document. Currency is
// "Rs." because core PDF fonts carry no ₹ glyph.
func GenerateTransportDocPDF(d TransportDocPDFData) ([]byte, error) {
	p := fpdf.New("P", "mm", "A4", "")
	p.SetMargins(marginL, marginT, marginR)
	p.SetAutoPageBreak(true, footerH)
	p.AliasNbPages("{nb}")
	p.SetFooterFunc(func() {
		p.SetY(-14)
		p.SetFont("Arial", "I", 7)
		p.SetTextColor(mutedText, mutedText, mutedText)
		p.CellFormat(0, 4, fmt.Sprintf("Generated %s", time.Now().Format("02 Jan 2006 15:04")), "", 0, "L", false, 0, "")
		p.CellFormat(0, 4, fmt.Sprintf("Page %d of {nb}", p.PageNo()), "", 0, "R", false, 0, "")
	})
	tr := func(s string) string {
		return p.UnicodeTranslatorFromDescriptor("")(s)
	}
	p.AddPage()

	// Header band.
	p.SetFillColor(25, 45, 80)
	p.Rect(marginL, marginT, contentW, 20, "F")
	p.SetTextColor(255, 255, 255)
	p.SetFont("Arial", "B", 14)
	p.SetXY(marginL+4, marginT+3)
	p.CellFormat(contentW-8, 8, tr(strings.ToUpper(d.Title)), "", 1, "L", false, 0, "")
	p.SetFont("Arial", "", 9)
	p.CellFormat(contentW-8, 6, tr(d.CompanyName), "", 1, "L", false, 0, "")

	p.SetY(marginT + 26)
	p.SetTextColor(darkText, darkText, darkText)
	p.SetFont("Arial", "B", 11)
	p.CellFormat(contentW/2, 7, tr(d.DocumentNumber), "", 0, "L", false, 0, "")
	p.SetFont("Arial", "", 9)
	date := ""
	if !d.DocumentDate.IsZero() {
		date = d.DocumentDate.Format("02 Jan 2006 15:04")
	}
	status := d.Status
	if status != "" {
		status = " | " + status
	}
	p.CellFormat(contentW/2, 7, tr(date+status), "", 1, "R", false, 0, "")

	// Label/value fields in two columns.
	p.SetDrawColor(lineGrey, lineGrey, lineGrey)
	if len(d.Fields) > 0 {
		p.Ln(2)
		p.SetFont("Arial", "B", 8)
		p.SetTextColor(mutedText, mutedText, mutedText)
		p.CellFormat(contentW, 5, tr("DOCUMENT DETAILS"), "B", 1, "L", false, 0, "")
		p.SetTextColor(darkText, darkText, darkText)
		for i, f := range d.Fields {
			if i%2 == 0 {
				p.SetFont("Arial", "B", 8.5)
				p.CellFormat(42, 6, tr(f.Label), "", 0, "L", false, 0, "")
				p.SetFont("Arial", "", 8.5)
				p.CellFormat(contentW/2-42, 6, tr(f.Value), "", 0, "L", false, 0, "")
			} else {
				p.SetFont("Arial", "B", 8.5)
				p.CellFormat(38, 6, tr(f.Label), "", 0, "L", false, 0, "")
				p.SetFont("Arial", "", 8.5)
				p.CellFormat(contentW/2-38, 6, tr(f.Value), "", 1, "L", false, 0, "")
			}
			if i%2 == 1 || i == len(d.Fields)-1 {
				if i%2 == 0 {
					p.Ln(6)
				}
			}
		}
	}

	// Material lines.
	if len(d.Items) > 0 {
		p.Ln(3)
		p.SetFont("Arial", "B", 8)
		p.SetTextColor(mutedText, mutedText, mutedText)
		p.CellFormat(contentW, 5, tr("MATERIALS"), "B", 1, "L", false, 0, "")
		p.SetTextColor(darkText, darkText, darkText)
		p.SetFont("Arial", "B", 8)
		p.SetFillColor(colGrey, colGrey, colGrey)
		p.CellFormat(96, 6, tr("Description"), "B", 0, "L", true, 0, "")
		p.CellFormat(20, 6, tr("Pkgs"), "B", 0, "R", true, 0, "")
		p.CellFormat(30, 6, tr("Weight kg"), "B", 0, "R", true, 0, "")
		p.CellFormat(36, 6, tr("Amount"), "B", 1, "R", true, 0, "")
		p.SetFont("Arial", "", 8)
		for _, it := range d.Items {
			p.CellFormat(96, 6, tr(it.Description), "B", 0, "L", false, 0, "")
			p.CellFormat(20, 6, fmt.Sprintf("%d", it.Packages), "B", 0, "R", false, 0, "")
			p.CellFormat(30, 6, fmt.Sprintf("%.2f", it.WeightKg), "B", 0, "R", false, 0, "")
			p.CellFormat(36, 6, fmt.Sprintf("Rs. %.2f", it.Amount), "B", 1, "R", false, 0, "")
		}
	}

	// Totals.
	if len(d.Totals) > 0 {
		p.Ln(2)
		for _, f := range d.Totals {
			p.SetFont("Arial", "B", 8.5)
			p.CellFormat(contentW-40, 6, "", "", 0, "L", false, 0, "")
			p.CellFormat(40, 6, tr(f.Label), "", 0, "L", false, 0, "")
			p.SetFont("Arial", "B", 9)
			p.CellFormat(0, 6, tr(f.Value), "", 1, "R", false, 0, "")
		}
	}

	// Notes and signatures.
	if len(d.Notes) > 0 {
		p.Ln(3)
		p.SetFont("Arial", "B", 8)
		p.SetTextColor(mutedText, mutedText, mutedText)
		p.CellFormat(contentW, 5, tr("REMARKS"), "B", 1, "L", false, 0, "")
		p.SetFont("Arial", "", 8.5)
		p.SetTextColor(darkText, darkText, darkText)
		for _, n := range d.Notes {
			if strings.TrimSpace(n) == "" {
				continue
			}
			p.MultiCell(contentW, 5, tr(n), "", "L", false)
		}
	}
	if len(d.Signatures) > 0 {
		p.Ln(8)
		cols := len(d.Signatures)
		w := contentW / float64(cols)
		for range d.Signatures {
			p.CellFormat(w, 6, "", "T", 0, "C", false, 0, "")
		}
		p.Ln(6)
		p.SetFont("Arial", "", 8)
		for _, s := range d.Signatures {
			p.CellFormat(w, 5, tr(s), "", 0, "C", false, 0, "")
		}
		p.Ln(5)
	}

	var buf bytes.Buffer
	if err := p.Output(&buf); err != nil {
		return nil, fmt.Errorf("transport doc pdf output: %w", err)
	}
	return buf.Bytes(), nil
}
