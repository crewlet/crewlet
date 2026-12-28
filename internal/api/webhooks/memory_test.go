package webhooks_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api/webhooks"
	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/redeliver"
)

// rememberingEdge is an edge with the delivery memory and a clock the case
// moves, so a claim can lapse while the memory holds.
func rememberingEdge(t *testing.T, also ...func(*webhooks.Options)) (*edge, *coordmemory.Fleet, *time.Time) {
	t.Helper()
	memory := coordmemory.NewFleet()
	clock := pinned
	// ONE CLOCK for the edge, its claims and the memory, or a claim that never
	// lapses would answer `duplicate` where nothing was remembered.
	memory.Clock = func() time.Time { return clock }
	e := newEdge(t, append(also, func(o *webhooks.Options) {
		o.Deliveries, o.Claims = memory, memory
		o.Now = func() time.Time { return clock }
	})...)
	e.claims = memory
	return e, memory, &clock
}

// A REDELIVERY DAYS LATER KEEPS ITS ID, long past the claim's five minutes:
// without the memory it was taken as new and woke its seat a second time.
func TestAGitHubRedeliveryDaysLaterIsADuplicateNotANewDelivery(t *testing.T) {
	t.Parallel()
	e, _, clock := rememberingEdge(t)
	if got := e.post(t, "/webhooks/github", issueBody, githubDelivery(issueBody, "gh-secret")).Code; got != http.StatusOK {
		t.Fatalf("the first delivery answered %d", got)
	}
	*clock = pinned.Add(github3Days)
	res := e.post(t, "/webhooks/github", issueBody, githubDelivery(issueBody, "gh-secret"))
	if res.Code != http.StatusOK || e.published.count() != 1 {
		t.Fatalf("the redelivery answered %d and %d deliveries were published, want 200 and 1: %s",
			res.Code, e.published.count(), res.Body)
	}
}

// github3Days is the reach of GitHub's redelivery.
const github3Days = 72 * time.Hour

// A MODULE'S DELIVERY IS REMEMBERED WHERE ITS APP SENDS ONE AGAIN, as the file says, and
// only there: for any other the claim is enough, as for a built-in vendor's.
func TestAModulesDeliverySentAgainDaysLaterIsADuplicate(t *testing.T) {
	t.Parallel()
	const missed = "  missed: {by: program, horizon: 72h}\n"
	for keeps, taken := range map[string]int{missed: 1, "": 2} {
		d, err := module.Parse([]byte(strings.Replace(moduletest.Apps(), missed, keeps, 1)))
		if err != nil {
			t.Fatal(err)
		}
		company := &connections{made: map[string]*module.Definition{"robots": d}, places: map[string]string{"ana/agent.hook": "the-secret-of-anas-app"}}
		e, _, clock := rememberingEdge(t, company.option)
		body := []byte(`{"type": "comment", "text": "@ana look", "by": "u-x", "on": "7"}`)
		for _, at := range []time.Time{pinned, pinned.Add(github3Days)} {
			*clock = at
			if code := e.post(t, "/webhooks/robots/ana", body, map[string]string{"X-Robots-Delivery": "d-1",
				"X-Robots-Signature": "sha256=" + hexMAC("the-secret-of-anas-app", body)}).Code; code != http.StatusOK {
				t.Errorf("the delivery is answered %d", code)
			}
		}
		if got := len(e.published.wakes()); got != taken {
			t.Errorf("a module that says %q takes %d of a delivery sent twice, days apart, and should take %d", keeps, got, taken)
		}
	}
}

// A CLAIM NOBODY REMEMBERS IS A DELIVERY IN FLIGHT, or one whose node stopped
// before it published: answered 503, never duplicate, so it is not lost.
func TestADeliveryAnotherRequestHoldsAndNobodyTookIsAnswered503(t *testing.T) {
	t.Parallel()
	e, memory, _ := rememberingEdge(t)
	key := redeliver.DeliveryKey("github", "", "delivery-1")
	if won, err := e.claims.Claim(t.Context(), key, coord.ClaimTTL); err != nil || !won {
		t.Fatalf("the other request's claim: %v, %v", won, err)
	}
	res := e.post(t, "/webhooks/github", issueBody, githubDelivery(issueBody, "gh-secret"))
	if res.Code != http.StatusServiceUnavailable || res.Header().Get("Retry-After") != "300" {
		t.Fatalf("answered %d with Retry-After %q, want 503 and 300: %s",
			res.Code, res.Header().Get("Retry-After"), res.Body)
	}
	if err := memory.RememberDelivery(t.Context(), key); err != nil {
		t.Fatal(err)
	}
	if res := e.post(t, "/webhooks/github", issueBody, githubDelivery(issueBody, "gh-secret")); res.Code != http.StatusOK {
		t.Fatalf("once taken, it answered %d, want 200 duplicate", res.Code)
	}
	if e.published.count() != 0 {
		t.Fatalf("%d deliveries were published by requests that did not hold the claim", e.published.count())
	}
}

// A SLACK APP'S DELIVERY IS REMEMBERED, which is what tells an app taking
// events from one whose events Slack switched off.
func TestASlackAppsDeliveryIsRemembered(t *testing.T) {
	t.Parallel()
	e, memory, clock := rememberingEdge(t)
	body := []byte(`{"type":"event_callback","event_id":"Ev1","event":{"type":"message"}}`)
	if got := e.post(t, "/webhooks/slack/ceo", body, slackDelivery(body, "slack-secret", *clock)).Code; got != http.StatusOK {
		t.Fatalf("the delivery answered %d", got)
	}
	at, ok, err := memory.DeliveryTaken(t.Context(), redeliver.AppKey("slack", "ceo"))
	if err != nil || !ok || !at.Equal(coord.StoredOn[coord.InDeliveries](pinned)) {
		t.Fatalf("the app's delivery read (%v, %v, %v), want remembered at %v", at, ok, err, pinned)
	}
}

// AN ADDRESS THAT TAKES MANY IS WRITTEN DOWN ONCE IN TEN MINUTES, since each write is the
// fleet's. A write that failed is none: until the next one the address would pass for quiet,
// and its app for one that gave up.
func TestAnAddressIsWrittenDownNowAndThen(t *testing.T) {
	t.Parallel()
	clock, memory := pinned, &refusingMemory{Fleet: coordmemory.NewFleet()}
	e := newEdge(t, func(o *webhooks.Options) {
		o.Deliveries = memory
		o.Now = func() time.Time { return clock }
	})
	for i, step := range []struct {
		after  time.Duration
		refuse bool
		writes int // by now
	}{
		{0, true, 1},
		{time.Minute, false, 2},
		{10 * time.Minute, false, 2},
		{11 * time.Minute, false, 3},
	} {
		clock, memory.refuse = pinned.Add(step.after), step.refuse
		body := fmt.Appendf(nil, `{"type":"event_callback","event_id":"Ev%d","event":{"type":"message"}}`, i)
		if got := e.post(t, "/webhooks/slack/ceo", body, slackDelivery(body, "slack-secret", clock)).Code; got != http.StatusOK {
			t.Fatalf("the delivery after %v answered %d", step.after, got)
		}
		if memory.writes != step.writes {
			t.Errorf("after %v the address was written down %d times, want %d", step.after, memory.writes, step.writes)
		}
	}
}

// refusingMemory is a delivery memory that counts its writes, and takes none while it refuses.
type refusingMemory struct {
	*coordmemory.Fleet
	refuse bool
	writes int
}

func (m *refusingMemory) RememberDelivery(ctx context.Context, key string) error {
	m.writes++
	if m.refuse {
		return errors.New("broker unreachable")
	}
	return m.Fleet.RememberDelivery(ctx, key)
}

// THAT A MODULE'S ADDRESS TOOK A DELIVERY IS REMEMBERED WHERE ITS APP GIVES UP, as the file
// says, for the company's and each agent's apart, and which delivery it was is not: the app
// is never asked to send one again.
func TestThatAnAddressTookADeliveryIsRememberedWhereItsAppGivesUp(t *testing.T) {
	t.Parallel()
	const missed, givesUp = "  missed: {by: program, horizon: 72h}\n", "  gives_up: {after: 5h, remedy: Switch it on again.}\n"
	for says, noted := range map[string]bool{givesUp: true, "": false} {
		d, err := module.Parse([]byte(strings.Replace(moduletest.Apps(), missed, says, 1)))
		if err != nil {
			t.Fatal(err)
		}
		company := &connections{made: map[string]*module.Definition{"robots": d},
			places: map[string]string{"/company.hook": "the-secret-of-the-company", "ana/agent.hook": "the-secret-of-anas-app"}}
		e, memory, clock := rememberingEdge(t, company.option)
		body := []byte(`{"type": "comment", "text": "@ana look", "by": "u-x", "on": "7"}`)
		send := func(agent, secret, id string) {
			t.Helper()
			if code := e.post(t, "/webhooks/robots"+agent, body, map[string]string{"X-Robots-Delivery": id,
				"X-Robots-Signature": "sha256=" + hexMAC(secret, body)}).Code; code != http.StatusOK {
				t.Fatalf("the delivery is answered %d", code)
			}
		}
		took := func(key string) (coord.Stored[coord.InDeliveries], bool) {
			t.Helper()
			at, ok, err := memory.DeliveryTaken(t.Context(), key)
			if err != nil {
				t.Fatal(err)
			}
			return at, ok
		}
		send("/ana", "the-secret-of-anas-app", "d-1")
		if _, ok := took(redeliver.AppKey("robots", "ana")); ok != noted {
			t.Errorf("a module that says %q: that ana's address took one is remembered: %v", says, ok)
		}
		if _, ok := took(redeliver.AppKey("robots", "")); ok {
			t.Errorf("a module that says %q: ana's delivery passed for the company's", says)
		}
		*clock = pinned.Add(time.Hour)
		send("", "the-secret-of-the-company", "d-2")
		if at, ok := took(redeliver.AppKey("robots", "")); ok != noted || ok && !at.Equal(coord.StoredOn[coord.InDeliveries](*clock)) {
			t.Errorf("a module that says %q: that the company's address took one is remembered: %v, at %v", says, ok, at)
		}
		for _, key := range []string{redeliver.DeliveryKey("robots", "ana", "d-1"), redeliver.DeliveryKey("robots", "", "d-2")} {
			if _, ok := took(key); ok {
				t.Errorf("a module that says %q: %s is remembered", says, key)
			}
		}
	}
}

// unreadableMemory is a delivery memory whose reads fail.
type unreadableMemory struct{ *coordmemory.Fleet }

func (unreadableMemory) DeliveryTaken(context.Context, string) (coord.Stored[coord.InDeliveries], bool, error) {
	return coord.Stored[coord.InDeliveries]{}, false, errors.New("broker unreachable")
}

// AN UNREADABLE MEMORY READS AS NOT TAKEN, like the claim: refusing every
// delivery while the memory is down would lose them all, where taking one
// twice is the rarer harm.
func TestAnUnreadableMemoryTakesTheDelivery(t *testing.T) {
	t.Parallel()
	e := newEdge(t, func(o *webhooks.Options) {
		o.Deliveries = unreadableMemory{coordmemory.NewFleet()}
		o.Now = func() time.Time { return pinned }
	})
	res := e.post(t, "/webhooks/github", issueBody, githubDelivery(issueBody, "gh-secret"))
	if res.Code != http.StatusOK || e.published.count() != 1 {
		t.Fatalf("with the memory unreadable the delivery answered %d with %d published, want 200 and 1: %s",
			res.Code, e.published.count(), res.Body)
	}
}
