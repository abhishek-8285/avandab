package payout

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestNormalizeMode(t *testing.T) {
	assert.Equal(t, ModeIMPS, NormalizeMode(""), "empty defaults to the historical IMPS rail")
	assert.Equal(t, ModeIMPS, NormalizeMode("  "))
	assert.Equal(t, ModeUPI, NormalizeMode("upi"))
	assert.Equal(t, ModeNEFT, NormalizeMode(" Neft "))
	assert.Equal(t, ModeRTGS, NormalizeMode("rtgs"))
	// Unknown values are canonicalized, not silently remapped: Valid rejects them.
	assert.Equal(t, Mode("SWIFT"), NormalizeMode("swift"))
}

func TestModeValid(t *testing.T) {
	for _, m := range []Mode{ModeIMPS, ModeNEFT, ModeRTGS, ModeUPI} {
		assert.True(t, m.Valid(), "%s is a supported rail", m)
	}
	for _, m := range []Mode{"", "swift", "imps"} {
		assert.False(t, m.Valid(), "%q is not a supported rail", m)
	}
}

func TestModeIsUPI(t *testing.T) {
	assert.True(t, ModeUPI.IsUPI())
	for _, m := range []Mode{ModeIMPS, ModeNEFT, ModeRTGS, ""} {
		assert.False(t, m.IsUPI())
	}
}
