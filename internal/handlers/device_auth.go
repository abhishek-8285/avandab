package handlers

import (
	"database/sql"
	"errors"
	"net/http"
	"strings"

	"transport-app/internal/shared"
	"transport-app/internal/telemetry"
)

// errDeviceAuth means the request did not prove it comes from a registered
// in-cab device of the tenant.
var errDeviceAuth = errors.New("device authentication required")

// devicePrincipal is the tenant-scoped telemetry device authenticated by its
// X-Device-Token. VehicleID comes from the registry, never from the body.
type devicePrincipal struct {
	ID        string
	IMEI      string
	VehicleID string
}

// authenticateDevice resolves a device by id, IMEI, SIM number, ICCID or
// vehicle id inside the tenant and verifies the presented token against the
// stored HMAC hash. Empty token/ref fails closed.
func (h *App) authenticateDevice(r *http.Request, ref string) (*devicePrincipal, error) {
	tenant := string(shared.TenantIDFromContext(r.Context()))
	ref = strings.TrimSpace(ref)
	token := strings.TrimSpace(r.Header.Get("X-Device-Token"))
	if tenant == "" || ref == "" || token == "" {
		return nil, errDeviceAuth
	}
	identity, err := telemetry.LookupDeviceAuth(r.Context(), h.DB, tenant, ref)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errDeviceAuth
	}
	if err != nil {
		return nil, err
	}
	var stored *string
	if identity.SecretHash != "" {
		stored = &identity.SecretHash
	}
	if !telemetry.ValidateDeviceToken(h.Config.Telemetry.DeviceSecretPepper, token, stored) {
		return nil, errDeviceAuth
	}
	p := devicePrincipal{ID: identity.ID, IMEI: identity.IMEI, VehicleID: identity.VehicleID}
	return &p, nil
}

// requireVehicleDevice authenticates the device that owns vehicleID.
func (h *App) requireVehicleDevice(r *http.Request, vehicleID string) (*devicePrincipal, error) {
	dev, err := h.authenticateDevice(r, vehicleID)
	if err != nil {
		return nil, err
	}
	if dev.VehicleID == "" {
		return nil, errDeviceAuth
	}
	return dev, nil
}

// writeDeviceAuthError keeps auth failures uniform across the device APIs.
func writeDeviceAuthError(w http.ResponseWriter, err error) {
	if err != nil && !errors.Is(err, errDeviceAuth) {
		WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "device lookup failed"})
		return
	}
	WriteJSON(w, http.StatusUnauthorized, map[string]string{"error": "device authentication required"})
}
