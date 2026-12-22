package orderintake

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

// dateLayouts are accepted in order; the first parse wins and the stored
// value is always canonical YYYY-MM-DD.
var dateLayouts = []string{"2006-01-02", "02/01/2006", "02-01-2006", "02-Jan-2006", "2006/01/02", time.RFC3339, "2006-01-02 15:04:05"}

// Normalize parses the mapped values into the canonical envelope and reports
// every field problem at once (a row is validated only when the set is empty).
func Normalize(raw map[string]string) (Envelope, ValidationErrors) {
	env := Envelope{}

	get := func(field string) string { return strings.TrimSpace(raw[field]) }

	env.ExternalReference = get("external_reference")
	env.Customer = get("customer")
	env.CustomerID = get("customer_id")
	env.Consignor = get("consignor")
	env.Consignee = get("consignee")
	env.PickupAddress = get("pickup_address")
	env.DropAddress = get("drop_address")
	env.CargoDescription = get("cargo_description")
	env.RouteID = get("route_id")
	env.VehicleType = get("vehicle_type")
	env.Notes = get("notes")

	var errs ValidationErrors
	add := func(field, code, msg string) {
		errs = append(errs, FieldError{Field: field, Code: code, Message: msg})
	}

	if env.Customer == "" && env.CustomerID == "" {
		add("customer", "required", "is required (customer or customer_id)")
	}
	if env.PickupAddress == "" {
		add("pickup_address", "required", "is required")
	}
	if env.DropAddress == "" {
		add("drop_address", "required", "is required")
	}
	if env.CargoDescription == "" {
		add("cargo_description", "required", "is required")
	}
	if env.PickupAddress != "" && env.DropAddress != "" && strings.EqualFold(env.PickupAddress, env.DropAddress) {
		add("drop_address", "same_as_pickup", "must differ from the pickup address")
	}

	if v, ok, err := optionalNumber(raw["weight_kg"]); err != nil {
		add("weight_kg", "invalid_number", err.Error())
	} else if ok {
		if v < 0 {
			add("weight_kg", "negative", "cannot be negative")
		} else {
			env.WeightKG = &v
		}
	}
	if v, ok, err := optionalInt(raw["quantity"]); err != nil {
		add("quantity", "invalid_number", err.Error())
	} else if ok {
		if v < 0 {
			add("quantity", "negative", "cannot be negative")
		} else {
			env.Quantity = &v
		}
	}
	if v, ok, err := optionalNumber(raw["declared_value"]); err != nil {
		add("declared_value", "invalid_number", err.Error())
	} else if ok {
		if v < 0 {
			add("declared_value", "negative", "cannot be negative")
		} else {
			env.DeclaredValue = &v
		}
	}

	if v := get("requested_pickup_date"); v == "" {
		add("requested_pickup_date", "required", "is required")
	} else if d, err := parseDate(v); err != nil {
		add("requested_pickup_date", "invalid_date", err.Error())
	} else {
		env.RequestedPickupDate = d
	}
	if v := get("requested_delivery_date"); v != "" {
		if d, err := parseDate(v); err != nil {
			add("requested_delivery_date", "invalid_date", err.Error())
		} else if env.RequestedPickupDate != "" && d < env.RequestedPickupDate {
			add("requested_delivery_date", "before_pickup", "cannot be before the requested pickup date")
		} else {
			env.RequestedDeliveryDate = d
		}
	}

	env.Priority = "normal"
	if v := strings.ToLower(get("priority")); v != "" {
		ok := false
		for _, p := range Priorities {
			if p == v {
				ok = true
				break
			}
		}
		if !ok {
			add("priority", "invalid_enum", "must be one of "+strings.Join(Priorities, ", "))
		} else {
			env.Priority = v
		}
	}

	return env, errs
}

func optionalNumber(raw string) (float64, bool, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, false, nil
	}
	v, err := parseNumber(s)
	if err != nil {
		return 0, false, err
	}
	return v, true, nil
}

func optionalInt(raw string) (int64, bool, error) {
	v, ok, err := optionalNumber(raw)
	if err != nil || !ok {
		return 0, ok, err
	}
	if math.Trunc(v) != v {
		return 0, false, fmt.Errorf("%q is not a whole number", raw)
	}
	return int64(v), true, nil
}

// parseNumber accepts grouped amounts ("1,200"), currency prefixes and
// plain decimals, rejecting NaN/Inf.
func parseNumber(raw string) (float64, error) {
	s := strings.TrimSpace(raw)
	s = strings.ReplaceAll(s, ",", "")
	s = strings.ReplaceAll(s, " ", "")
	for _, prefix := range []string{"₹", "Rs.", "Rs", "INR"} {
		s = strings.TrimPrefix(s, prefix)
	}
	if s == "" {
		return 0, fmt.Errorf("empty number")
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, fmt.Errorf("invalid number %q", raw)
	}
	return v, nil
}

func parseDate(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	for _, layout := range dateLayouts {
		if t, err := time.Parse(layout, s); err == nil {
			return t.Format("2006-01-02"), nil
		}
	}
	return "", fmt.Errorf("cannot parse date %q", raw)
}

// ContentHash fingerprints one raw payload per channel. encoding/json sorts
// map keys, so the same record always hashes the same.
func ContentHash(channel string, payload map[string]any) string {
	b, err := json.Marshal(payload)
	if err != nil {
		b = []byte(fmt.Sprintf("%v", payload))
	}
	sum := sha256.Sum256(append([]byte(channel+"\n"), b...))
	return hex.EncodeToString(sum[:])
}
