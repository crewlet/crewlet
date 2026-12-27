package types

import (
	"encoding/json"
	"time"

	"github.com/crewlet/crewlet/internal/events"
)

// The inbound edge's envelope: one provider delivery, verified at the API and
// republished for the transports to route — and the record that it arrived.

func init() {
	events.Register[RawWebhook]()
	events.Register[InboundDelivery]()
}

// RawWebhook is one authenticated provider delivery, on its way from the API's
// webhook edge to the transport that understands it.
//
// The BODY AND THE BYTES BOTH TRAVEL: the parsed body is what routing reads,
// and re-serializing it would not reproduce the raw bytes a signature covers
// (key order, whitespace and number formatting are free in JSON).
//
// Verification has ALREADY happened when this is published: the API refuses an
// unsigned delivery at the edge, and nothing downstream checks again. The raw
// bytes are kept because a parser needs the delivery exactly as sent.
type RawWebhook struct {
	// Body is the delivery's JSON where that is an object. A module's vendor
	// may send a list, which is in BodyRaw alone.
	Body map[string]any `json:"body"`

	// Headers are the request's, with the credential-bearing ones
	// redacted. Providers put half the delivery's meaning in headers —
	// X-GitHub-Event, X-Gitlab-Event, and the signature that proves who
	// sent it.
	Headers map[string]string `json:"headers"`

	// Query is what the address carried beyond its path, where a module's
	// file may read an event from it, WITHOUT the value that proves the
	// delivery. Absent from every built-in vendor's.
	Query map[string]string `json:"query,omitempty"`

	// BodyRaw is the exact bytes signed. Marshals as base64.
	BodyRaw []byte `json:"body_raw"`

	// Handle names the seat a per-seat delivery was addressed to. Slack
	// gives each agent its own app, so the URL path carries the seat and
	// nothing in the body does.
	Handle string `json:"handle,omitempty"`

	// ForgeAtlassianID is the Atlassian account behind a Forge-relayed
	// event. Forge strips the actor from the payload it relays and states
	// it once at the top level, so a transport that only read Body would
	// attribute every Cloud event to nobody.
	ForgeAtlassianID string `json:"forge_atlassian_id,omitempty"`

	// Trigger is where on its log the record a FIRST-PARTY delivery was
	// derived from was committed — the engine's own change feed sets it,
	// as the position token (`<stream>@<generation>:<sequence>`), and no
	// vendor's delivery carries one. The seat it wakes reads no older than
	// it: the wake carries it on, and the turn hands it to its node's
	// read-your-writes floors before its first read.
	//
	// A TOKEN RATHER THAN A POSITION, because this package is below the
	// state log's and a position's three fields travel as one value.
	// Absent on a vendor's delivery, which has no floor to observe.
	Trigger string `json:"trigger,omitempty"`

	// FirstParty marks a delivery the engine's OWN producer made — a change
	// feed's relay of a committed record, an alarm transition's wake, an
	// access review's ask, an atlas entry's drift wake — and never a
	// vendor's, which the API edge builds from a request and never marks. A
	// node whose build has no parser for the delivery's source tells by it a
	// source a NEWER build added, whose wake a peer on that build reads, from
	// a vendor's webhook nothing here parses (internal/notify's Service).
	FirstParty bool `json:"first_party,omitempty"`

	// SettingsAt is when the settings the API edge took the delivery under
	// were activated. A node on older ones tells by it an app connected since,
	// whose events a peer routes, from one the company no longer has. Zero
	// where the engine's own producer made the delivery, or no activation named
	// the edge's settings.
	SettingsAt time.Time `json:"settings_at,omitzero"`

	// Replayed marks a delivery a REPLAY relayed — a change feed's of its
	// dead letters, which a node's start publishes one after another — rather
	// than one its source made as it happened. Its wakes piled up while no
	// node could read them and arrive in a burst the live path would have
	// spread, so the notification service paces it by the rate valve, as it
	// paces its own replay's copies, rather than skip a wake the valve
	// refuses (internal/notify's Service).
	Replayed bool `json:"replayed,omitempty"`
}

// EventType is the wire name every transport subscribes under.
func (RawWebhook) EventType() string { return "raw_webhook" }

// SummaryFor names the SOURCE rather than the actor, and takes it from the
// envelope: the delivery has not been routed yet, so no seat owns it and the
// actor resolves to the API itself.
//
// The source is deliberately not a payload field. "source" is an envelope key,
// and a payload field that collides with one is silently dropped on the wire —
// so the fact would have travelled on some builds and not on others, with
// nothing failing either way.
func (e RawWebhook) SummaryFor(actor string) string {
	if actor == "" {
		return "received a webhook"
	}
	return "received a " + actor + " webhook"
}

// InboundDelivery is the RECORD that one inbound delivery reached this
// company, the row Company › Integrations counts and lists. [RawWebhook] is
// the wake and is not stored (internal/events says why); this is the audit row.
//
// The webhook edge publishes it and the store's listener files it (through
// custody on a node without `data`, whose scratch store would lose a direct
// write), under [InboundDelivery.Label] as its type with [InboundDelivery.Body]
// as payload (internal/observe).
//
// A delivery is ONE PRESENTATION TO ONE SEAT, counted once across the fleet: a
// message two agents' apps both receive is two, while a redelivery the fleet
// already claimed is none.
type InboundDelivery struct {
	// Label is what the delivery is filed under: `webhook:<event>` from a
	// webhook route and `forge:<event>` from the Forge relay.
	Label string `json:"label"`

	// Route is the INGRESS that authenticated the delivery, which is not
	// always the integration it belongs to (the envelope's source): the
	// Forge relay hands Jira and Confluence events on under its own token,
	// so a relayed Jira event has source `jira` and route `forge`.
	Route string `json:"route"`

	// Text is the one-line account a listing shows.
	Text string `json:"summary"`

	// Recipient is the seat a per-seat delivery was addressed to — a Slack
	// or GitHub app's seat. Empty for a company-wide delivery, which the
	// notification spine routes rather than the URL addresses.
	Recipient string `json:"recipient,omitempty"`

	// DeliveryKey is the provider's own identity for the delivery, the id it
	// sends in a header: what an operator has in front of them in the
	// provider's console. Empty when the provider sends none.
	DeliveryKey string `json:"delivery_key,omitempty"`

	// Body is what the provider sent, exactly: a webhook's signed bytes.
	Body json.RawMessage `json:"body,omitempty"`
}

// EventType is the wire name.
func (InboundDelivery) EventType() string { return "inbound_delivery" }

// Summary is the delivery's own one-line account.
func (e InboundDelivery) Summary() string { return e.Text }
