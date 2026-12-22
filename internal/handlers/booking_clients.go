package handlers

import (
	"errors"
	"math"
	"strconv"
	"strings"
)

// parseBookingPrice rejects missing/non-numeric/NaN/Inf/negative prices and
// values that would overflow int64 minor units (paise).
func parseBookingPrice(raw string) (float64, error) {
	s := strings.TrimSpace(raw)
	v, err := strconv.ParseFloat(s, 64)
	if s == "" || err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 || v > float64(math.MaxInt64)/100.0 {
		return 0, errors.New("price must be a non-negative number")
	}
	return v, nil
}
