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

// GitHubSecretForTest exposes which credential a delivery to one path is
// checked against.
//
// Asserted directly because the two deployments it decides between cannot be
// told apart from outside: an agent's own app and one organization app
// pointed at a seat both POST to the same route, and picking the wrong
// credential refuses every delivery with a 503 the third-party app's own
// settings page reports as healthy.
func GitHubSecretForTest(s Secrets, handle string) string { return githubSecret(s, handle) }

// DatadogSummaryForTest exposes the gloss one alert gets in the feed.
//
// Asserted directly because the two things that were wrong with it are
// invisible from a route: the priority is read by this function and by
// [datadog.decode], and they disagreed about whether the wire value carries
// its own "P" — which a delivery test cannot see, because both readings
// accept the same payload.
func DatadogSummaryForTest(body map[string]any) string { return datadogSummary(body) }

// DeliveryRecordForTest exposes the record one accepted delivery publishes.
//
// Asserted directly because the thing it decides is invisible from a route:
// what a listing can say about a delivery WITHOUT reading its payload. A
// deliveries screen pages the log, and the payload is deliberately not in a
// listing — so a dimension missing here is one an operator can only get by
// fetching a payload per row, which is the pattern the tags exist to retire.
func DeliveryRecordForTest(route, label, handle, key string, raw []byte) types.InboundDelivery {
	return deliveryRecord(route,
		delivery{label: label, handle: handle, key: key, raw: raw})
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
