package handlers

import (
	"fmt"
	"net/http"
	"strings"
)

// isFKConstraintErr reports SQLite/PostgreSQL foreign-key delete violations
// without importing driver packages into handlers.
func isFKConstraintErr(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "foreign key constraint") || strings.Contains(msg, "23503")
}

// failDelete renders a branded 409 Conflict when a record cannot be deleted
// because dependent rows still reference it, instead of crashing with raw 500.
func (a *App) failDelete(w http.ResponseWriter, r *http.Request, entity string, err error) {
	if isFKConstraintErr(err) {
		session, _ := a.getUserFromContext(r)
		a.renderError(w, http.StatusConflict,
			"Cannot Delete "+entity,
			fmt.Sprintf("This %s is linked to existing records and cannot be deleted. Remove or reassign linked records first.", strings.ToLower(entity)),
			session)
		return
	}
	a.failPage(w, r, err, http.StatusInternalServerError, "Failed to Delete "+entity)
}
