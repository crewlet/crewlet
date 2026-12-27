// Package redeliver catches up the webhook deliveries a vendor holds as
// failed while this engine's edge was away, and remembers which deliveries
// the fleet took for as long as a vendor can send one again (ADR-0193).
//
// # Why the engine asks
//
// Webhooks reach the engine directly and nothing in front of it stores them.
// A delivery that arrives while a node drains or boots is answered 503 and
// waits at its vendor. Slack and Jira send such a delivery again on their own;
// others do not, but keep a log of what they tried and offer an API that sends
// a logged delivery again, so a node that begins to serve asks them to, through
// [CatchUp]:
//
//   - GitHub keeps an app's, an organization's and a repository's hook
//     deliveries for three days, and redelivers one through the REST API.
//   - GitLab keeps a group's and a project's hook events for seven days, and
//     resends one through the REST API (GitLab 17.4 and later).
//   - An installed module says it of its app, with for how long (`webhook.missed`),
//     and its program reads the log and has one sent again
//     (internal/module/connection). Each address of the connection is a [Target],
//     whose webhooks at the app only the program tells apart ([Failure.Hook]).
//
// Nothing a vendor's API returns is ever published as a delivery. A
// redelivery re-enters through the signed edge like the original, verified
// against the vendor's own signature, so a catch-up adds no path by which an
// unsigned payload reaches a seat, and no relay's word decides when or
// whether a delivery arrived.
//
// # What counts as failed
//
// Only a failure a redelivery can cure: a delivery that got no answer at all
// (a refused connection, a timeout) or a 5xx. A 4xx is the edge refusing the
// delivery itself (a signature that did not verify, a body too large), and
// sending it again earns the same answer, so it is never asked again. A
// delivery whose id the fleet remembers ([coord.Deliveries]) was taken, by a
// later attempt or by a person's own redelivery, and is skipped. A delivery
// already redelivered [MaxAsks] times is left for a person.
//
// A failure whose newest attempt came before the memory began is left too
// ([coord.EdgeRecord.RememberedSince], set when the edge record is first
// written, so also when the bucket was lost): a person may have resent it
// while nothing remembered, and GitLab lists failures only, so no success
// of it would show.
//
// # Who asks, and when
//
// A node asks once its own readiness verdict holds (configured, not
// draining, and able to serve from the estate), so a redelivery reaches a
// node that can take it, and again one claim's life later ([SecondRound]): a
// redelivery that met a claim another node held is answered 503 (below) and
// is asked again by the second round, once the claim has lapsed. The hooks
// of one vendor credential are drained under one fleet claim ([coord.Claims],
// [coord.MaxClaimTTL]) at one pace, since a vendor limits the credential, so
// of the nodes starting together one asks with it, and each round ends
// inside its claim. A rate limit ends the credential's round, and the
// credential rests for the wait its vendor names; a rest past the second
// round leaves the rest to the next start. A rolling restart asks once per
// node; the memory makes every repeat a skip.
//
// Not in the integration loop's pass: a pass runs on the one node holding
// the loop under a deadline its lease is not renewed past, and a node that
// restarts cannot wake another node's pass. GitLab's resend allows five asks
// a minute for every hook of a group, so a drain takes minutes.
//
// A round stops a hook at its first failed ask, and no other. GitLab counts
// every failed delivery toward switching the hook off (four in a row for a
// minute at first, forty for good), so a catch-up that kept asking a hook that
// still fails would switch it off itself. A synchronous vendor (GitLab answers a
// resend once the engine has) is held to the memory: a resend the fleet did
// not take is a failed ask.
//
// # A hook its vendor switched off
//
// GitLab stops calling a hook that failed four times in a row, for a minute
// at first and longer with every failure, and for good after forty. A round
// wakes such a hook first, with a test delivery, the one call that switches
// it back on, because GitLab refuses to resend through a hook it holds off.
// What GitLab did not send while the hook was off it never logged, and no
// API reads it back: the engine reports the span instead of inventing the
// events.
//
// # The memory
//
// A redelivery keeps its delivery id, so the edge remembers every delivery it
// took of a vendor that is asked, by that id, for [coord.DeliveryRetention], past
// the longest window a vendor redelivers in. A delivery the fleet remembers
// is answered `duplicate`, and the record restarts its age, since a resend
// is a fresh log entry with its own window. A claim another node holds and
// nobody remembers yet is a delivery in flight, or one whose node stopped
// before it published: the edge answers 503 with a Retry-After, never
// `duplicate`, so a delivery is never lost to a node that died holding it.
//
// GitLab's delivery id is the signed `webhook-id`, the same value as its
// `Idempotency-Key` and the same on a resend. `X-Gitlab-Event-UUID` is not
// signed and names the request that caused the event, so two events of one
// request share it while a resend of one event does not.
//
// # Slack
//
// Slack switches a busy app's events off after an hour in which its
// deliveries failed, and only a person can switch them on again; no API
// reports it. So every serving node keeps one record of when the fleet's edge
// last served ([Heartbeat]), and the first node to serve after an hour or
// more in which none did records the absence. Each Slack app's last taken
// delivery is remembered too, and [QuietApps] names the apps that have taken
// none since the edge came back, which the Integrations page reports as
// events that may be off. An absence longer than the memory's age leaves no
// record to measure it by, and is not reported.
package redeliver

import (
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strconv"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
)

// MaxAsks is how many redeliveries of one delivery a catch-up asks for
// across every start before it leaves the delivery for a person.
const MaxAsks = 3

// DeliveryKey is the fleet's key for the vendor delivery id from source, sent to
// agent's own address or to the company's where none is named: the edge's claim and
// memory key, and the catch-up's.
//
// THE AGENT IS IN IT, since a vendor may give each app's copy of one event the same
// id: the agent whose copy came second would never hear of it. None is named where the
// first copy wakes everybody the event names, as GitHub's does. An id too long for the
// memory stands by its digest.
func DeliveryKey(source, agent, id string) string {
	if agent != "" {
		source += "/" + agent
	}
	if key := source + "|" + id; len(key) <= coord.MaxDeliveryKeyBytes {
		return key
	}
	sum := sha256.Sum256([]byte(id))
	return source + "|sha256:" + hex.EncodeToString(sum[:])
}

// AppKey is the memory key of the last delivery a per-seat app took.
func AppKey(source, handle string) string { return "app|" + source + "|" + handle }

// WokenKey is the memory key of when the hook named hookID at source was
// last switched back on after its vendor stopped calling it.
func WokenKey(source, hookID string) string { return "woken|" + source + "|" + hookID }

// Attempt is one try a vendor logged at sending a delivery.
type Attempt struct {
	// ID is the vendor's delivery id, the same on every attempt.
	ID string
	// Attempt is the vendor's id of this try, which a redelivery names.
	Attempt string
	// Hook is which of a target's hooks made it, empty for a target that is one.
	Hook string
	// At is when the vendor made this try.
	At time.Time
	// Status is the HTTP status the engine answered, zero for no answer.
	Status int
	// Redelivery is whether this try was asked for after the first.
	Redelivery bool
}

// Failure is one delivery a vendor holds as failed for a reason a
// redelivery can cure.
type Failure struct {
	// Key is the delivery's memory key ([DeliveryKey]).
	Key string
	// Attempt is the vendor's id of the newest try, the one asked again, and Hook
	// what made it.
	Attempt, Hook string
	// At is when the newest try was made.
	At time.Time
	// Asked is how many redeliveries of it were already made.
	Asked int
}

// Pending folds attempts from source at one address ([DeliveryKey]) into the
// deliveries still owed: by delivery id, a delivery no try of which succeeded and
// whose newest try failed retryably, newest first.
func Pending(source, agent string, attempts []Attempt) []Failure {
	type folded struct {
		newest    Attempt
		succeeded bool
		asked     int
	}
	byID := map[string]*folded{}
	for _, a := range attempts {
		if a.ID == "" {
			continue
		}
		f := byID[a.ID]
		if f == nil {
			f = &folded{newest: a}
			byID[a.ID] = f
		}
		if a.At.After(f.newest.At) {
			f.newest = a
		}
		if a.Redelivery {
			f.asked++
		}
		f.succeeded = f.succeeded || Taken(a.Status)
	}
	var out []Failure
	for id, f := range byID {
		if f.succeeded || !Retryable(f.newest.Status) {
			continue
		}
		out = append(out, Failure{
			Key: DeliveryKey(source, agent, id), Attempt: f.newest.Attempt, Hook: f.newest.Hook,
			At: f.newest.At, Asked: f.asked,
		})
	}
	slices.SortFunc(out, func(a, b Failure) int { return b.At.Compare(a.At) })
	return out
}

// Taken reports whether status is the answer of an engine that took a delivery.
func Taken(status int) bool { return status >= 200 && status < 400 }

// Retryable reports whether a delivery answered status may succeed when sent
// again: no answer at all, or a 5xx.
func Retryable(status int) bool { return status == 0 || status >= 500 }

// ParseStatus reads a vendor's recorded status: a number, or zero for a
// recorded failure to get any answer (GitLab writes "internal error").
func ParseStatus(s string) int {
	n, err := strconv.Atoi(s)
	if err != nil || n < 100 || n > 599 {
		return 0
	}
	return n
}
