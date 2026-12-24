package handlers

import (
	"errors"
	"net/http"

	"transport-app/internal/rfq"
)

func rfqHTTPStatus(err error) int {
	switch {
	case errors.Is(err, rfq.ErrNotFound):
		return http.StatusNotFound
	case errors.Is(err, rfq.ErrInvalidInput):
		return http.StatusBadRequest
	case errors.Is(err, rfq.ErrUnauthorized):
		return http.StatusForbidden
	case errors.Is(err, rfq.ErrRFQClosed),
		errors.Is(err, rfq.ErrBidDecided),
		errors.Is(err, rfq.ErrCounterExpired),
		errors.Is(err, rfq.ErrCounterNotPending):
		return http.StatusConflict
	default:
		return http.StatusInternalServerError
	}
}
