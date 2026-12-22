package handlers

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"transport-app/internal/domain"
	"transport-app/internal/freightaudit"
	"transport-app/internal/masterimport"
	"transport-app/internal/service"
	"transport-app/internal/shared"
)

// importMasterWriter adapts the existing master domain services to the
// import pipeline. It is the only place that creates/updates masters, so an
// import follows exactly the same validation as the normal forms.
type importMasterWriter struct {
	app *App
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func derefStr(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func ptrIfNotEmpty(s string) *string {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	return &s
}

func parseIntDefault(s string, def int64) int64 {
	if strings.TrimSpace(s) == "" {
		return def
	}
	n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	if err != nil {
		return def
	}
	return n
}

func parseFloatDefault(s string, def float64) float64 {
	if strings.TrimSpace(s) == "" {
		return def
	}
	f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil {
		return def
	}
	return f
}

func optFloat(s string) *float64 {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil {
		return nil
	}
	return &f
}

func optTime(s string) *time.Time {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	t, err := time.Parse("2006-01-02", s)
	if err != nil {
		return nil
	}
	return &t
}

// Create writes one imported row through the matching master service.
func (w *importMasterWriter) Create(ctx context.Context, entity masterimport.EntityType, f map[string]string) (string, error) {
	if w.app == nil || w.app.Services == nil {
		return "", errors.New("master services are not configured")
	}
	switch entity {
	case masterimport.EntityVehicle:
		reg := f["registration_number"]
		v, err := w.app.Services.Vehicles.CreateVehicle(ctx, reg, firstNonEmpty(f["vehicle_number"], reg),
			domain.VehicleType(f["vehicle_type"]), parseIntDefault(f["capacity"], 0), domain.FuelType(f["fuel_type"]),
			f["insurance_expiry"], f["fitness_expiry"], f["permit_expiry"], f["mileage"])
		if err != nil {
			return "", err
		}
		return string(v.ID), nil

	case masterimport.EntityDriver:
		d, err := w.app.Services.Drivers.CreateDriver(ctx,
			f["first_name"], f["last_name"], f["phone"], f["email"], f["address"], f["license_number"], f["license_expiry"],
			parseIntDefault(f["experience_years"], 0),
			ptrIfNotEmpty(f["emergency_contact_name"]), ptrIfNotEmpty(f["emergency_contact_phone"]), ptrIfNotEmpty(f["notes"]))
		if err != nil {
			return "", err
		}
		return string(d.ID), nil

	case masterimport.EntityCustomer:
		c, err := w.app.Services.Customers.CreateCustomerFull(ctx, service.CreateCustomerRequest{
			CustomerCode:     f["customer_code"],
			Name:             f["name"],
			Phone:            f["phone"],
			Email:            f["email"],
			GST:              f["gst"],
			Address:          f["address"],
			BillingAddress:   f["billing_address"],
			Type:             f["type"],
			Status:           f["status"],
			PaymentTermsDays: int(parseIntDefault(f["payment_terms_days"], 0)),
		})
		if err != nil {
			return "", err
		}
		return string(c.ID), nil

	case masterimport.EntityRoute:
		rt, err := w.app.Services.Routes.CreateRouteFull(ctx, domain.CreateRouteRequest{
			Source:              f["source"],
			Destination:         f["destination"],
			Distance:            parseFloatDefault(f["distance"], 0),
			EstimatedHours:      parseFloatDefault(f["estimated_hours"], 0),
			StandardFare:        parseFloatDefault(f["standard_fare"], 0),
			ReverseDistance:     optFloat(f["reverse_distance"]),
			ReverseStandardFare: optFloat(f["reverse_standard_fare"]),
			Direction:           f["direction"],
			Remarks:             f["remarks"],
		})
		if err != nil {
			return "", err
		}
		return string(rt.ID), nil

	case masterimport.EntityFreightRate:
		if w.app.FreightAudit == nil {
			return "", errors.New("freight audit service is not configured")
		}
		tenant, err := shared.RequireTenantID(ctx)
		if err != nil {
			return "", err
		}
		rc, err := w.app.FreightAudit.service().CreateRateCard(ctx, string(tenant), freightaudit.CreateRateCardInput{
			ContractNumber:       f["contract_number"],
			Name:                 f["name"],
			VehicleType:          f["vehicle_type"],
			BillingBasis:         freightaudit.BillingBasis(f["billing_basis"]),
			Rate:                 parseFloatDefault(f["rate"], 0),
			MinCharge:            parseFloatDefault(f["min_charge"], 0),
			FreeDetentionHours:   parseFloatDefault(f["free_detention_hours"], 0),
			DetentionRatePerHour: parseFloatDefault(f["detention_rate_per_hour"], 0),
			EffectiveFrom:        optTime(f["effective_from"]),
			EffectiveTo:          optTime(f["effective_to"]),
		})
		if err != nil {
			return "", err
		}
		return rc.ID, nil
	}
	return "", fmt.Errorf("unsupported entity %s", entity)
}

// Update merges imported fields over the existing master and calls its
// normal update path (never a raw master UPDATE).
func (w *importMasterWriter) Update(ctx context.Context, entity masterimport.EntityType, id string, f map[string]string) error {
	if w.app == nil || w.app.Services == nil {
		return errors.New("master services are not configured")
	}
	switch entity {
	case masterimport.EntityVehicle:
		cur, err := w.app.Services.Vehicles.GetVehicle(ctx, domain.VehicleID(id))
		if err != nil {
			return err
		}
		mileage := ""
		if cur.CurrentMileage != nil {
			mileage = strconv.FormatFloat(*cur.CurrentMileage, 'f', -1, 64)
		}
		_, err = w.app.Services.Vehicles.UpdateVehicle(ctx, domain.VehicleID(id),
			firstNonEmpty(f["registration_number"], cur.RegistrationNumber),
			firstNonEmpty(f["vehicle_number"], cur.VehicleNumber),
			firstVehicleType(f["vehicle_type"], cur.VehicleType),
			intOrDefault(f["capacity"], cur.Capacity),
			firstFuel(f["fuel_type"], cur.FuelType),
			firstNonEmpty(f["insurance_expiry"], cur.InsuranceExpiry.Format("2006-01-02")),
			firstNonEmpty(f["fitness_expiry"], cur.FitnessExpiry.Format("2006-01-02")),
			firstNonEmpty(f["permit_expiry"], cur.PermitExpiry.Format("2006-01-02")),
			firstNonEmpty(f["mileage"], mileage),
			cur.Status)
		return err

	case masterimport.EntityDriver:
		cur, err := w.app.Services.Drivers.GetDriver(ctx, domain.DriverID(id))
		if err != nil {
			return err
		}
		_, err = w.app.Services.Drivers.UpdateDriver(ctx, domain.DriverID(id),
			firstNonEmpty(f["first_name"], cur.FirstName),
			firstNonEmpty(f["last_name"], cur.LastName),
			firstNonEmpty(f["phone"], cur.Phone),
			firstNonEmpty(f["email"], derefStr(cur.Email)),
			firstNonEmpty(f["address"], derefStr(cur.Address)),
			firstNonEmpty(f["license_number"], cur.LicenseNumber),
			firstNonEmpty(f["license_expiry"], cur.LicenseExpiry.Format("2006-01-02")),
			intOrDefault(f["experience_years"], cur.ExperienceYears),
			cur.Status,
			strPtrOrNil(firstNonEmpty(f["emergency_contact_name"], derefStr(cur.EmergencyContactName))),
			strPtrOrNil(firstNonEmpty(f["emergency_contact_phone"], derefStr(cur.EmergencyContactPhone))),
			strPtrOrNil(firstNonEmpty(f["notes"], derefStr(cur.Notes))))
		return err

	case masterimport.EntityCustomer:
		var terms *int
		if f["payment_terms_days"] != "" {
			n := int(parseIntDefault(f["payment_terms_days"], 0))
			terms = &n
		}
		_, err := w.app.Services.Customers.UpdateCustomerFull(ctx, domain.CustomerID(id), service.UpdateCustomerRequest{
			Name:             f["name"],
			Phone:            f["phone"],
			Email:            f["email"],
			GST:              f["gst"],
			Address:          f["address"],
			BillingAddress:   f["billing_address"],
			CustomerCode:     f["customer_code"],
			Type:             f["type"],
			Status:           f["status"],
			PaymentTermsDays: terms,
		})
		return err

	case masterimport.EntityRoute:
		cur, err := w.app.Services.Routes.GetRoute(ctx, domain.RouteID(id))
		if err != nil {
			return err
		}
		_, err = w.app.Services.Routes.UpdateRouteFull(ctx, domain.RouteID(id), domain.UpdateRouteRequest{
			Source:              firstNonEmpty(f["source"], cur.Source),
			Destination:         firstNonEmpty(f["destination"], cur.Destination),
			Distance:            floatOrDefault(f["distance"], cur.Distance),
			EstimatedHours:      floatOrDefault(f["estimated_hours"], cur.EstimatedHours),
			StandardFare:        floatOrDefault(f["standard_fare"], cur.StandardFare),
			ReverseDistance:     optFloatOrDefault(f["reverse_distance"], cur.ReverseDistance),
			ReverseStandardFare: optFloatOrDefault(f["reverse_standard_fare"], cur.ReverseStandardFare),
			Direction:           firstNonEmpty(f["direction"], cur.Direction),
			IsActive:            cur.IsActive,
			Remarks:             firstNonEmpty(f["remarks"], derefStr(cur.Remarks)),
		})
		return err

	case masterimport.EntityFreightRate:
		if w.app.FreightAudit == nil {
			return errors.New("freight audit service is not configured")
		}
		tenant, err := shared.RequireTenantID(ctx)
		if err != nil {
			return err
		}
		in := freightaudit.UpdateRateCardInput{}
		if v := f["name"]; v != "" {
			in.Name = &v
		}
		if v := f["rate"]; v != "" {
			n := parseFloatDefault(v, 0)
			in.Rate = &n
		}
		if v := f["min_charge"]; v != "" {
			n := parseFloatDefault(v, 0)
			in.MinCharge = &n
		}
		if v := f["free_detention_hours"]; v != "" {
			n := parseFloatDefault(v, 0)
			in.FreeDetentionHours = &n
		}
		if v := f["detention_rate_per_hour"]; v != "" {
			n := parseFloatDefault(v, 0)
			in.DetentionRatePerHour = &n
		}
		in.EffectiveTo = optTime(f["effective_to"])
		_, err = w.app.FreightAudit.service().UpdateRateCard(ctx, string(tenant), id, in)
		return err
	}
	return fmt.Errorf("unsupported entity %s", entity)
}

func strPtrOrNil(s string) *string {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	return &s
}

func firstVehicleType(raw string, def domain.VehicleType) domain.VehicleType {
	if raw != "" {
		return domain.VehicleType(raw)
	}
	return def
}

func firstFuel(raw string, def domain.FuelType) domain.FuelType {
	if raw != "" {
		return domain.FuelType(raw)
	}
	return def
}

func intOrDefault(raw string, def int64) int64 {
	if raw == "" {
		return def
	}
	return parseIntDefault(raw, def)
}

func floatOrDefault(raw string, def float64) float64 {
	if raw == "" {
		return def
	}
	return parseFloatDefault(raw, def)
}

func optFloatOrDefault(raw string, def *float64) *float64 {
	if raw == "" {
		return def
	}
	return optFloat(raw)
}
