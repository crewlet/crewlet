package engine

import (
	"context"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/mcp"
)

// A NODE'S STATUS RECORD CARRIES WHAT ITS GROWTH PRODUCTS MET, so every node's
// notices read it: a deprecation a product reports is on the record with the
// date its vendor gave, and a node whose products met nothing carries none.
//
// Mutation: leave Growth out of statusRecordRows' rows, and the notice never
// opens.
func TestANodesStatusRecordCarriesWhatItsGrowthProductsMet(t *testing.T) {
	t.Parallel()
	e := &Engine{}
	e.mcp = mcp.NewBridge(nil, e.sharedSupervision())
	t.Cleanup(func() { _, _ = e.mcp.StopAll(context.Background()) })
	rowsOf := func() *coord.GrowthSignals { return e.statusRecordRows(t.Context()).Growth }
	if rows := rowsOf(); rows != nil {
		t.Fatalf("a node whose products met nothing carries %+v", rows)
	}
	retires := time.Date(2027, 2, 1, 0, 0, 0, 0, time.UTC)
	e.GrowthSignals().Deprecated("metaads", "v23.0", retires)
	rows := rowsOf()
	if rows == nil || len(rows.Deprecations) != 1 || rows.Deprecations[0].Product != "metaads" ||
		rows.Deprecations[0].Version != "v23.0" || !rows.Deprecations[0].Retires.Equal(retires) {
		t.Fatalf("the record carries %+v", rows)
	}
}
