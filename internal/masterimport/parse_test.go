package masterimport

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseCSV(t *testing.T) {
	in := "\ufeffReg No,Vehicle Type,Reg No\nMH01AA1111,truck,x\nMH02BB2222,bus,y\n\n"
	headers, rows, err := ParseCSV(strings.NewReader(in))
	require.NoError(t, err)
	assert.Equal(t, []string{"Reg No", "Vehicle Type", "Reg No (2)"}, headers)
	require.Len(t, rows, 2)
	assert.Equal(t, "MH01AA1111", rows[0]["Reg No"])
	assert.Equal(t, "x", rows[0]["Reg No (2)"])
	assert.Equal(t, "MH02BB2222", rows[1]["Reg No"])
}

func TestParseCSV_Errors(t *testing.T) {
	_, _, err := ParseCSV(strings.NewReader(""))
	require.Error(t, err)

	_, _, err = ParseCSV(strings.NewReader("a,b\n1\n"))
	require.ErrorContains(t, err, "expected 2 columns")

	_, _, err = ParseCSV(strings.NewReader("a,b\n"))
	require.ErrorContains(t, err, "no data rows")
}

func TestSuggestMapping(t *testing.T) {
	headers := []string{"Vehicle Reg. No.", "Type", "Insurance Valid Till", "Fuel"}
	got := SuggestMapping(headers, EntityVehicle)
	assert.Equal(t, "registration_number", got["Vehicle Reg. No."])
	assert.Equal(t, "vehicle_type", got["Type"])
	assert.Equal(t, "insurance_expiry", got["Insurance Valid Till"])
	assert.Equal(t, "fuel_type", got["Fuel"])

	// A field is only suggested once; the first matching header wins.
	got = SuggestMapping([]string{"Phone", "Mobile Number"}, EntityDriver)
	assert.Equal(t, "phone", got["Phone"])
	_, second := got["Mobile Number"]
	assert.False(t, second)
}

func TestHeaders(t *testing.T) {
	rows := []*Row{{Raw: map[string]string{"b": "1", "a": "2"}}}
	assert.Equal(t, []string{"a", "b"}, Headers(rows))
}
