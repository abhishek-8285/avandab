package handlers

import "context"

// loadHSNRecords lists the active HSN/SAC master rows for the editor datalist.
func (h *InvoiceHandlers) loadHSNRecords(ctx context.Context) []HSNSACRecord {
	records, err := h.docQ.ActiveHSNRecords(ctx)
	if err != nil {
		return nil
	}
	var out []HSNSACRecord
	for _, rec := range records {
		out = append(out, HSNSACRecord{Code: rec.Code, Description: rec.Description, Type: rec.Type, Rate: rec.Rate})
	}
	return out
}
