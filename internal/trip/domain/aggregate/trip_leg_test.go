package aggregate

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"transport-app/internal/shared"
)

func legTestTrip(id, tenant string) *TripAggregate {
	return NewTripAggregate(TripID(id), shared.TenantID(tenant), "TR-"+id, nil, "route-1", time.Now(), "", time.Now())
}

func TestAttachToParent_Guards(t *testing.T) {
	parent := legTestTrip("parent", "tenant-1")
	leg := legTestTrip("leg", "tenant-1")

	require.Error(t, leg.AttachToParent(nil, LegTypeFeeder, 1), "nil parent")

	self := legTestTrip("self", "tenant-1")
	require.Error(t, self.AttachToParent(self, LegTypeFeeder, 1), "self parent")

	crossTenant := legTestTrip("other", "tenant-2")
	require.Error(t, leg.AttachToParent(crossTenant, LegTypeFeeder, 1), "cross tenant")

	require.Error(t, leg.AttachToParent(parent, LegTypePrimary, 1), "primary is not a leg type")
	require.Error(t, leg.AttachToParent(parent, LegTypeFeeder, 0), "sequence must be >= 1")

	require.NoError(t, leg.AttachToParent(parent, LegTypeFeeder, 2))
	require.Equal(t, "parent", *leg.ParentTripID)
	require.Equal(t, LegTypeFeeder, leg.LegType)
	require.Equal(t, 2, leg.LegSequence)
	require.False(t, leg.IsPrimary())

	require.Error(t, leg.AttachToParent(parent, LegTypeOnward, 3), "already attached")

	// A leg can never be a parent: nested legs are rejected.
	nested := legTestTrip("nested", "tenant-1")
	require.Error(t, nested.AttachToParent(leg, LegTypeOnward, 1), "parent must be primary")
}

func TestIsPrimary_Defaults(t *testing.T) {
	trip := legTestTrip("t1", "tenant-1")
	assert.True(t, trip.IsPrimary())
	assert.Equal(t, LegTypePrimary, trip.LegType)
	assert.Equal(t, 1, trip.LegSequence)
}

func TestParseSecondaryLegType(t *testing.T) {
	for _, raw := range []string{"feeder", "ONWARD", " shuttle ", "transshipment", "return"} {
		lt, err := ParseSecondaryLegType(raw)
		require.NoError(t, err, raw)
		assert.True(t, lt.IsSecondary())
	}
	_, err := ParseSecondaryLegType("primary")
	require.Error(t, err)
	_, err = ParseSecondaryLegType("bogus")
	require.Error(t, err)
}
