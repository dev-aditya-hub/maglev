package restapi

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// blockRunCount counts the consecutive runs of equal block ID, which is how
// selectBlockAnchors groups the spans it is given.
func blockRunCount(blockIDs []string) int {
	runs := 0
	for i := range blockIDs {
		if i == 0 || blockIDs[i] != blockIDs[i-1] {
			runs++
		}
	}
	return runs
}

// TestTripSpansForBlocksServingStopsGroupsEachBlockOnce pins the ordering
// selectBlockAnchors depends on: every block's spans must arrive as one
// contiguous run, whatever the batch size.
//
// The DISTINCT in GetBlockIDsForStops applies per batch, so a block serving
// stops in two stop batches is returned once per batch. Without dedup those
// copies can land in different batches of the spans query, and one block's
// spans then come back in two separate chunks of the concatenated result.
//
// The batch size shrinks by the number of service IDs the same statement
// binds, which QueryInBatchesReserving documents can fall to a single ID per
// batch on a day with hundreds of active services. Padding the service IDs
// reaches that documented case without a fixture of several hundred blocks,
// which no test feed has.
func TestTripSpansForBlocksServingStopsGroupsEachBlockOnce(t *testing.T) {
	api := createTestApi(t)
	defer api.Shutdown()

	ctx := context.Background()

	// Pick a real block with more than one trip, and two stops it serves.
	var serviceID string
	err := api.GtfsManager.GtfsDB.DB.QueryRowContext(ctx, `
		SELECT t.service_id
		FROM trips t
		WHERE t.block_id IS NOT NULL
		GROUP BY t.block_id, t.service_id
		HAVING COUNT(DISTINCT t.id) > 1
		ORDER BY COUNT(DISTINCT t.id) DESC
		LIMIT 1`).Scan(&serviceID)
	require.NoError(t, err, "fixture needs a block with more than one trip")

	rows, err := api.GtfsManager.GtfsDB.DB.QueryContext(ctx, `
		SELECT DISTINCT st.stop_id
		FROM stop_times st
		JOIN trips t ON t.id = st.trip_id
		WHERE t.service_id = ? AND t.block_id IS NOT NULL
		ORDER BY st.stop_id
		LIMIT 2`, serviceID)
	require.NoError(t, err)
	defer rows.Close()

	var stopIDs []string
	for rows.Next() {
		var stopID string
		require.NoError(t, rows.Scan(&stopID))
		stopIDs = append(stopIDs, stopID)
	}
	require.NoError(t, rows.Err())
	require.Len(t, stopIDs, 2, "fixture needs two stops served by a block")

	// One real service ID plus padding, so each batch carries a single ID and
	// the two stops are queried separately.
	serviceIDs := []string{serviceID}
	for i := len(serviceIDs); i < 899; i++ {
		serviceIDs = append(serviceIDs, fmt.Sprintf("synthetic_service_%04d", i))
	}

	spans, err := api.tripSpansForBlocksServingStops(ctx, stopIDs, serviceDay{serviceIDs: serviceIDs})
	require.NoError(t, err)
	require.NotEmpty(t, spans, "the chosen stops must yield spans")

	blockIDs := make([]string, len(spans))
	distinct := make(map[string]struct{})
	seenSpan := make(map[string]struct{})
	for i, span := range spans {
		blockID := span.BlockID.String
		blockIDs[i] = blockID
		distinct[blockID] = struct{}{}

		key := blockID + "\x00" + span.ID
		_, repeated := seenSpan[key]
		assert.False(t, repeated, "trip %s of block %s returned more than once", span.ID, blockID)
		seenSpan[key] = struct{}{}
	}

	assert.Equal(t, len(distinct), blockRunCount(blockIDs),
		"each block's spans must form one contiguous run, or selectBlockAnchors measures a block against the window on partial spans")
}
