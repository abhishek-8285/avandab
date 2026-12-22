package pdf

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGenerateTransportDocPDF(t *testing.T) {
	raw, err := GenerateTransportDocPDF(TransportDocPDFData{
		Title: "Lorry Receipt", CompanyName: "Avandab Logistics",
		DocumentNumber: "LR/2026-27/0001", DocumentDate: time.Now(), Status: "ISSUED",
		Fields: []TransportDocPDFField{
			{Label: "Consignor:", Value: "Shipper Pvt Ltd"},
			{Label: "Consignee:", Value: "Receiver Ltd"},
		},
		Items:      []TransportDocPDFItem{{Description: "Steel coils", Packages: 2, WeightKg: 100, Amount: 5000}},
		Totals:     []TransportDocPDFField{{Label: "Freight:", Value: "Rs. 5000.00"}},
		Notes:      []string{"Handle with care"},
		Signatures: []string{"Consignor", "Driver", "Consignee"},
	})
	require.NoError(t, err)
	require.NotEmpty(t, raw)
	assert.Equal(t, "%PDF", string(raw[:4]))
	assert.Greater(t, len(raw), 500)
}
