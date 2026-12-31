package webhooks_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/api/webhooks"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/textcut"
)

// TestAnOversizedDeliveryIsRefusedPermanently pins the difference between the
// two ways a publish can fail.
//
// A broker that is down comes back, so its refusal answers 503. A delivery that
// does not fit on the wire will not fit on the next attempt either: answering
// THAT as an outage asks the provider to repeat a request that can never
// succeed, claiming and releasing forever.
//
// Asserted through the real HTTP edge, because the status code is the entire
// observable.
func TestAnOversizedDeliveryIsRefusedPermanently(t *testing.T) {
	t.Parallel()
	e := newEdge(t)
	e.published.fail(fmt.Errorf("publish: %w", queue.ErrTooLarge))

	res := e.post(t, "/webhooks/tracker", commentBody, signed(commentBody))
	if res.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("got %d, want 413: a delivery too large to publish must not be "+
			"reported as a transient outage, or the provider retries it forever",
			res.Code)
	}
	// No Retry-After: there is nothing to come back for.
	if got := res.Header().Get("Retry-After"); got != "" {
		t.Errorf("Retry-After = %q on a permanent refusal", got)
	}
}

// TestATransientPublishFailureStillAsksForARetry is the other half, and the
// reason the case above cannot simply refuse every publish failure: a broker
// blip must still be retried.
func TestATransientPublishFailureStillAsksForARetry(t *testing.T) {
	t.Parallel()
	e := newEdge(t)
	e.published.fail(errors.New("nats: connection closed"))

	res := e.post(t, "/webhooks/tracker", commentBody, signed(commentBody))
	if res.Code != http.StatusServiceUnavailable {
		t.Fatalf("got %d, want 503 — a broker that is down comes back", res.Code)
	}
}

// WHATEVER IS READ CAN BE QUEUED, up to what its headers take, and whatever is in it:
// a vendor's long issue is as welcome with a page of markup in it as with plain words.
// Its row in the event log is there too, without the payload where that is too large
// for a row, and says so with the payload's size.
//
// Mutations: carry the parsed body beside the bytes, and neither is queued; leave the
// record at its first refusal, and the delivery of markup has no row; leave the row's
// text as it was, and it doesn't say why it is empty.
func TestWhateverIsReadCanBeQueued(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		filler string
		whole  bool
	}{"plain words": {filler: "word ", whole: true}, "markup": {filler: "<&>"}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEdge(t)
			const headers = 8 << 10
			long := strings.Repeat(c.filler, (webhooks.MaxBodyBytes-headers)/len(c.filler))
			body := []byte(`{"action":"opened","text":"` + long + `"}`)
			if res := e.post(t, "/webhooks/tracker", body, signed(body)); res.Code != http.StatusOK {
				t.Fatalf("a delivery of %d bytes is answered %d, want 200: %s", len(body), res.Code, res.Body)
			}
			if e.published.count() != 1 {
				t.Fatalf("%d wakes were queued, want one", e.published.count())
			}
			rows := e.rows(t)
			if len(rows) != 1 || rows[0].Type != "webhook:tracker" {
				t.Fatalf("the event log has %d rows, want the delivery's", len(rows))
			}
			row, err := e.events.ByID(t.Context(), rows[0].ID, time.Now())
			if err != nil {
				t.Fatalf("read the row: %v", err)
			}
			if whole := bytes.Equal(row.Payload, body); whole != c.whole || len(row.Payload) == 0 {
				t.Errorf("the row's payload is the delivery's %d bytes: %v (it has %d), want %v", len(body), whole, len(row.Payload), c.whole)
			}
			left := "its payload of " + textcut.Size(len(body)) + " is left out"
			if says := strings.Contains(rows[0].Summary, left); says == c.whole {
				t.Errorf("the row reads %q; says %q: %v, want %v", rows[0].Summary, left, says, !c.whole)
			}
		})
	}
}

// EVERY 413 ON THIS SURFACE ANSWERS ONE CODE.
//
// `httpjson.CodeBodyTooLarge`'s own doc calls itself "the single spelling of a
// 413, whether what overflowed was a config document, a secret value or a
// webhook delivery" — and a webhook delivery was the case that did not. Both
// sites here answered prose (`delivery too large to queue`, `body too large`)
// where every other surface answers `body_too_large`, so a client branching on
// the code saw a 413 it could not classify from exactly the route the doc
// names.
func TestBothOversizeRefusalsAnswerTheOneCode(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		body func(*edge) ([]byte, map[string]string)
	}{
		{"too large to publish", func(e *edge) ([]byte, map[string]string) {
			e.published.fail(fmt.Errorf("publish: %w", queue.ErrTooLarge))
			return commentBody, signed(commentBody)
		}},
		{"too large to read", func(*edge) ([]byte, map[string]string) {
			big := []byte(strings.Repeat("x", webhooks.MaxBodyBytes+1))
			return big, signed(big)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newEdge(t)
			body, headers := tc.body(e)
			res := e.post(t, "/webhooks/tracker", body, headers)
			if res.Code != http.StatusRequestEntityTooLarge {
				t.Fatalf("got %d, want 413: %s", res.Code, res.Body.String())
			}
			var got map[string]any
			if err := json.Unmarshal(res.Body.Bytes(), &got); err != nil {
				t.Fatalf("the refusal is not JSON: %q", res.Body.String())
			}
			if got["error"] != string(httpjson.CodeBodyTooLarge) {
				t.Errorf("error = %v, want %q — a client cannot classify a 413 "+
					"whose code is prose", got["error"], httpjson.CodeBodyTooLarge)
			}
		})
	}
}
