package assetops

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGuards(t *testing.T) {
	require.NoError(t, GuardTrailer(AssetClassTrailer))
	assert.ErrorIs(t, GuardTrailer(AssetClassPrimeMover), ErrNotTrailer)
	assert.ErrorIs(t, GuardTrailer(AssetClassMachinery), ErrNotTrailer)

	require.NoError(t, GuardPrimeMover(AssetClassPrimeMover))
	assert.ErrorIs(t, GuardPrimeMover(AssetClassTrailer), ErrNotPrimeMover)
	assert.ErrorIs(t, GuardPrimeMover(AssetClassMachinery), ErrNotPrimeMover)

	require.NoError(t, GuardMachinery(AssetClassMachinery, SubtypeCrane))
	require.NoError(t, GuardMachinery(AssetClassMachinery, ""))
	assert.ErrorIs(t, GuardMachinery(AssetClassTrailer, ""), ErrNotMachinery)
	assert.ErrorIs(t, GuardMachinery(AssetClassMachinery, "bulldozer"), ErrInvalidSubtype)
}

func TestOdometerOnUncouple(t *testing.T) {
	got, err := OdometerOnUncouple(100, 1000, 1250)
	require.NoError(t, err)
	assert.Equal(t, 350.0, got)

	// Zero distance is legal.
	got, err = OdometerOnUncouple(100, 1000, 1000)
	require.NoError(t, err)
	assert.Equal(t, 100.0, got)

	_, err = OdometerOnUncouple(100, 1000, 900)
	assert.ErrorIs(t, err, ErrOdometerReversed)

	_, err = OdometerOnUncouple(-1, 1000, 1100)
	assert.ErrorIs(t, err, ErrNegativeReading)
}

func TestEngineDelta(t *testing.T) {
	got, err := EngineDelta(100, 110.5)
	require.NoError(t, err)
	assert.InDelta(t, 10.5, got, 1e-9)

	_, err = EngineDelta(110, 100)
	assert.ErrorIs(t, err, ErrHoursReversed)

	_, err = EngineDelta(-1, 100)
	assert.ErrorIs(t, err, ErrNegativeReading)
}

func TestValidateSessionMetrics(t *testing.T) {
	require.NoError(t, ValidateSessionMetrics(10, 4, 30))
	assert.ErrorIs(t, ValidateSessionMetrics(4, 5, 0), ErrIdleExceedsHours)
	assert.ErrorIs(t, ValidateSessionMetrics(-1, 0, 0), ErrNegativeReading)
}

func TestNextHourDue(t *testing.T) {
	// Last service at 1000h, every 250h, now 1240h, full horizon: not yet.
	next, due := NextHourDue(250, 1000, 1240, 100)
	assert.False(t, due)
	assert.Equal(t, 1250.0, next)

	// At the due point it fires.
	next, due = NextHourDue(250, 1000, 1250, 100)
	assert.True(t, due)
	assert.Equal(t, 1250.0, next)

	// 90% call horizon pulls the trigger at 1225h.
	next, due = NextHourDue(250, 1000, 1230, 90)
	assert.True(t, due)
	assert.Equal(t, 1250.0, next)

	// Past due rolls to the next interval instead of staying overdue.
	next, due = NextHourDue(250, 1000, 1600, 100)
	assert.True(t, due)
	assert.Equal(t, 1750.0, next)

	// No interval = no plan.
	next, due = NextHourDue(0, 0, 100, 100)
	assert.False(t, due)
	assert.Zero(t, next)
}

func TestValidClasses(t *testing.T) {
	assert.True(t, ValidAssetClass(AssetClassTrailer))
	assert.True(t, ValidAssetClass(AssetClassMachinery))
	assert.False(t, ValidAssetClass(""))
	assert.True(t, ValidMachinerySubtype(SubtypeDGSet))
	assert.False(t, ValidMachinerySubtype(""))
}
