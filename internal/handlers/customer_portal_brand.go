package handlers

import (
	"context"

	"transport-app/internal/customerportal"
)

// withBrandForUser injects the brand for a portal user: client white-label
// when the login is pinned to a client, tenant brand otherwise.
func (a *App) withBrandForUser(ctx context.Context, userID string, extra map[string]interface{}) map[string]interface{} {
	if extra == nil {
		extra = map[string]interface{}{}
	}
	b := customerportal.BrandForUser(ctx, a.DB, userID)
	extra["BrandName"] = b.Name
	extra["BrandLogo"] = b.Logo
	extra["BrandColor"] = b.Color
	return extra
}
