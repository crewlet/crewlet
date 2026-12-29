package webhooks

import (
	"errors"
	"fmt"
	"time"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/deliver"
)

// BodyKeyForTest exposes the payload-derived delivery key.
//
// The empty-body case has no route that can reach it — every handler refuses
// a body it could not parse long before the key is derived — and it is the
// one input where getting it wrong is a self-inflicted outage: an empty key
// that claimed would refuse every later delivery from that third-party app for the
// whole TTL. So it is asserted directly rather than left to a route that
// cannot produce it.
func BodyKeyForTest(raw []byte) string { return bodyKey(raw) }

// DeliveryRecordForTest exposes the record one accepted delivery publishes.
//
// Asserted directly because the thing it decides is invisible from a route:
// what a listing can say about a delivery WITHOUT reading its payload. A
// deliveries screen pages the log, and the payload is deliberately not in a
// listing — so a dimension missing here is one an operator can only get by
// fetching a payload per row, which is the pattern the tags exist to retire.
func DeliveryRecordForTest(source, handle, key string, raw []byte) types.InboundDelivery {
	return deliveryRecord(filed{verified{source: source, handle: handle}, delivery{key: key, raw: raw}})
}

// DecoyForTest checks an unsigned delivery with the decoy an unknown agent's
// is checked with, and reports a decoy the check cannot use. From a route the
// two refusals are one answer, which is the point of them.
func DecoyForTest(p module.Proof) error {
	err := deliver.Verify(p, deliver.Delivery{}, moduleDecoy(p), time.Time{})
	if errors.Is(err, deliver.ErrUnproven) {
		return nil
	}
	return fmt.Errorf("the decoy cannot do the check: %w", err)
}
