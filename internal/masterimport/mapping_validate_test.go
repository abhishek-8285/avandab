package masterimport

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestValidateColumnMap(t *testing.T) {
	require.NoError(t, ValidateColumnMap(EntityVehicle, map[string]string{"Reg": "registration_number"}))
	require.Error(t, ValidateColumnMap(EntityVehicle, map[string]string{"Reg": "nope"}))
	require.Error(t, ValidateColumnMap(EntityVehicle, map[string]string{"Reg": "registration_number", "Plate": "registration_number"}))
}

func TestApplyMapping(t *testing.T) {
	raw := map[string]string{"Reg": " MH01 ", "Type": "truck", "Ignore": "x"}
	got := ApplyMapping(raw, map[string]string{"Reg": "registration_number", "Type": "vehicle_type"})
	assert.Equal(t, map[string]string{"registration_number": "MH01", "vehicle_type": "truck"}, got)
}

func TestValidateRow_Vehicle(t *testing.T) {
	opts := Options{}
	fields := map[string]string{
		"registration_number": "mh01aa1111",
		"insurance_expiry":    "2030-12-31",
		"fitness_expiry":      "2030-12-31",
		"permit_expiry":       "2030-12-31",
		"capacity":            "5,000",
		"vehicle_type":        "TRUCK",
		"fuel_type":           "diesel",
	}
	normalized, errs := ValidateRow(EntityVehicle, fields, opts)
	require.Empty(t, errs)
	assert.Equal(t, "mh01aa1111", normalized["registration_number"])
	assert.Equal(t, "mh01aa1111", normalized["vehicle_number"]) // defaults to registration
	assert.Equal(t, "5000", normalized["capacity"])
	assert.Equal(t, "truck", normalized["vehicle_type"])
	assert.Equal(t, "2030-12-31", normalized["fitness_expiry"])

	// configured date format
	opts.DateFormat = "DD/MM/YYYY"
	fields["insurance_expiry"] = "31/12/2030"
	normalized, errs = ValidateRow(EntityVehicle, fields, opts)
	require.Empty(t, errs)
	assert.Equal(t, "2030-12-31", normalized["insurance_expiry"])
}

func TestValidateRow_Errors(t *testing.T) {
	_, errs := ValidateRow(EntityVehicle, map[string]string{
		"insurance_expiry": "not-a-date",
		"vehicle_type":     "spaceship",
		"capacity":         "12.5",
	}, Options{})
	byField := map[string]string{}
	for _, e := range errs {
		byField[e.Field] = e.Message
	}
	assert.Contains(t, byField, "registration_number")
	assert.Contains(t, byField, "fitness_expiry")
	assert.Contains(t, byField, "permit_expiry")
	assert.Contains(t, byField, "insurance_expiry")
	assert.Contains(t, byField, "vehicle_type")
	assert.Contains(t, byField, "capacity")

	// cross-field route check
	_, errs = ValidateRow(EntityRoute, map[string]string{
		"source": "Pune", "destination": "pune",
		"distance": "100", "estimated_hours": "2", "standard_fare": "500",
	}, Options{})
	require.Len(t, errs, 1)
	assert.Equal(t, "destination", errs[0].Field)
}

func TestNaturalKey(t *testing.T) {
	key, err := NaturalKey(EntityVehicle, Options{}, map[string]string{"registration_number": "MH01"})
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"registration_number": "MH01"}, key)

	key, err = NaturalKey(EntityRoute, Options{}, map[string]string{"source": "Pune", "destination": "Mumbai"})
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"source": "Pune", "destination": "Mumbai"}, key)

	key, err = NaturalKey(EntityDriver, Options{DedupeKey: "license_number"}, map[string]string{"phone": "999", "license_number": "DL-1"})
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"license_number": "DL-1"}, key)

	_, err = NaturalKey(EntityVehicle, Options{}, map[string]string{})
	require.Error(t, err)
}
