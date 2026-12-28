package webhooks_test

import (
	"context"
	"errors"
	"net/http"
	"strconv"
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

// gitlabSigned is a signed GitLab delivery under id at the instant at.
func gitlabSigned(t *testing.T, id, event, uuid string, at time.Time, body []byte) map[string]string {
	t.Helper()
	ts := strconv.FormatInt(at.Unix(), 10)
	return map[string]string{
		"webhook-id":          id,
		"webhook-timestamp":   ts,
		"webhook-signature":   gitlabSignature(t, gitlabSecret, id, ts, body),
		"X-Gitlab-Event":      event,
		"X-Gitlab-Event-UUID": uuid,
	}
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

// THE GITLAB KEY IS THE SIGNED webhook-id. Two events of one request share
// X-Gitlab-Event-UUID and are two deliveries; a resend of one event carries
// a fresh UUID and is one delivery.
func TestAGitLabDeliveryIsKnownByItsSignedWebhookIDNotItsRequestUUID(t *testing.T) {
	t.Parallel()
	e, _, clock := rememberingEdge(t)
	body := []byte(`{"object_kind":"note"}`)
	for _, id := range []string{"msg-a", "msg-b"} {
		if got := e.post(t, "/webhooks/gitlab", body, gitlabSigned(t, id, "Note Hook", "request-1", *clock, body)).Code; got != http.StatusOK {
			t.Fatalf("event %s answered %d", id, got)
		}
	}
	if e.published.count() != 2 {
		t.Fatalf("%d of two events sharing a request were published, want both", e.published.count())
	}
	*clock = pinned.Add(6 * 24 * time.Hour)
	resend := e.post(t, "/webhooks/gitlab", body, gitlabSigned(t, "msg-a", "Note Hook", "request-2", *clock, body))
	if resend.Code != http.StatusOK || e.published.count() != 2 {
		t.Fatalf("a resend six days later answered %d with %d published, want 200 and 2",
			resend.Code, e.published.count())
	}
}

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

// THE WAKE IS A TEST PUSH: GitLab switches a hook back on only when the
// engine answers it 2xx, though no route reads a push, and the edge
// remembers it.
func TestAGitLabTestPushIsAnswered2xx(t *testing.T) {
	t.Parallel()
	e, memory, clock := rememberingEdge(t)
	body := []byte(`{"object_kind":"push","ref":"refs/heads/main"}`)
	got := e.post(t, "/webhooks/gitlab", body, gitlabSigned(t, "test-push", "Push Hook", "u", *clock, body)).Code
	if got < 200 || got > 299 {
		t.Fatalf("a signed test push answered %d, so GitLab would keep the hook switched off", got)
	}
	// Remembered like any delivery: a catch-up holds a resend answered 2xx to the memory.
	if _, ok, err := memory.DeliveryTaken(t.Context(), redeliver.DeliveryKey("gitlab", "", "test-push")); err != nil || !ok {
		t.Fatalf("the test push answered %d and was not remembered (%v, %v)", got, ok, err)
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
