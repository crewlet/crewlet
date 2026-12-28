package ask

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/module/ask/asktest"
	"github.com/crewlet/crewlet/internal/module/host"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/redeliver"
)

// since is how far back the tests look, by a clock that is not in UTC.
var since = time.Date(2026, 12, 24, 7, 0, 0, 0, time.FixedZone("CET", 3600))

// aboutDeliveries asks each question about the deliveries to agent's address once, and
// answers its error.
var aboutDeliveries = map[Do]func(ctx context.Context, b *bench, agent string) error{
	DoMissed: func(ctx context.Context, b *bench, agent string) error {
		return second(b.Missed(ctx, agent, address, since))
	},
	DoResend: func(ctx context.Context, b *bench, agent string) error {
		return b.Resend(ctx, agent, address, "12", "projects/7", new(vault).keep)
	},
}

// TestAProgramIsAskedWhatWasNotTaken holds both questions as a program gets them, for the
// company's address and for an agent's, and the log it answers as the engine reads it.
func TestAProgramIsAskedWhatWasNotTaken(t *testing.T) {
	b, asked := newBench(t), ""
	hears := func(q string) { asked = q }
	b.answering(DoMissed, `{"tries":[{"delivery":"d-1","id":"11","at":"2026-12-26T10:00:00Z","status":0},
		{"delivery":"d-1","id":"12","hook":"projects/7","at":"2026-12-26T12:00:00+01:00","status":503,"again":true}]}`, hears)
	got, err := b.Missed(t.Context(), "", address, since)
	at := func(hour int) time.Time { return time.Date(2026, 12, 26, hour, 0, 0, 0, time.UTC) }
	want := []redeliver.Attempt{{ID: "d-1", Attempt: "11", At: at(10)},
		{ID: "d-1", Attempt: "12", Hook: "projects/7", At: at(11), Status: 503, Redelivery: true}}
	if err != nil || !slices.EqualFunc(got, want, func(a, b redeliver.Attempt) bool {
		same := a.At.Equal(b.At)
		a.At, b.At = time.Time{}, time.Time{}
		return same && a == b
	}) {
		t.Errorf("the log reads %+v, %v", got, err)
	}
	const there = `"address":"` + address + `"`
	if !strings.HasSuffix(asked, there+`,"since":"2026-12-24T06:00:00Z"}`) || strings.Contains(asked, `"agent"`) {
		t.Errorf("of the company's address it is asked %s", asked)
	}

	const ada = `"agent":{"handle":"ada","name":"Ada","short":"ada-fdee43","settings":{"token":true}},`
	for do, asks := range map[Do]string{DoMissed: `,"since":"2026-12-24T06:00:00Z"}`, DoResend: `,"id":"12","hook":"projects/7"}`} {
		b.answering(do, `{"tries":[]}`, hears)
		if do == DoResend {
			b.answering(do, `{}`, hears)
		}
		if err := aboutDeliveries[do](t.Context(), b, "ada"); err != nil || !strings.HasSuffix(asked, ada+there+asks) {
			t.Errorf("of ada's address it is asked %s (%v)", asked, err)
		}
	}
}

// TestOnlySendingAgainChangesSomething holds that a look at the log changes nothing at the
// vendor, and that an agent's own account is used for its own address alone.
func TestOnlySendingAgainChangesSomething(t *testing.T) {
	for _, c := range []struct {
		do    Do
		agent string
		as    string
		goes  bool
	}{{DoMissed, "", "company", false}, {DoResend, "", "company", true}, {DoResend, "ada", "agent", true}, {DoResend, "ada", "company", true}, {DoResend, "", "agent", false}} {
		b := newBench(t)
		b.program[string(c.do)] = func(ctx context.Context, q asktest.Question) (any, error) {
			_, err := q.Post(ctx, api+"/v1/deliveries/12/again", c.as, map[string]any{}, nil)
			return rawJSON(map[Do]string{DoMissed: `{"tries":[]}`, DoResend: `{}`}[c.do]), err
		}
		if err := aboutDeliveries[c.do](t.Context(), b, c.agent); (err == nil) != c.goes || (b.requests() != "") != c.goes {
			t.Errorf("%s of %q as %s: the vendor got %q, and it came to %v", c.do, c.agent, c.as, b.requests(), err)
		}
	}
}

// TestAVendorThatAsksToWaitIsNotAskedOn holds that the engine sees it by itself and for how
// long, whatever the program makes of it, and that no other failure is taken for it.
func TestAVendorThatAsksToWaitIsNotAskedOn(t *testing.T) {
	for do, ask := range aboutDeliveries {
		b := newBench(t)
		b.answer = func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Retry-After", "3600")
			w.WriteHeader(http.StatusTooManyRequests)
		}
		ends := func(end func() (any, error)) (time.Duration, bool) {
			b.program[string(do)] = func(ctx context.Context, q asktest.Question) (any, error) {
				_, _ = q.Get(ctx, api+"/v1/deliveries", "company")
				return end()
			}
			limited, ok := errors.AsType[*redeliver.RateLimited](ask(t.Context(), b, ""))
			if !ok {
				return 0, false
			}
			return limited.After, true
		}
		if wait, ok := ends(func() (any, error) { return nil, errors.New("too many requests") }); !ok || wait != time.Hour {
			t.Errorf("%s: it waits %s, %t, and the vendor said an hour", do, wait, ok)
		}
		// The next is not even sent while the vendor waits.
		if wait, ok := ends(func() (any, error) { return rawJSON(`{"refused":{"said":"later"}}`), nil }); !ok || wait < 59*time.Minute || wait > time.Hour {
			t.Errorf("%s: the next one waits %s, %t", do, wait, ok)
		}
		b.program[string(do)] = func(context.Context, asktest.Question) (any, error) { return nil, errors.New("a bug") }
		if err := ask(t.Context(), b, ""); failed(t, err).Reason != host.Failed || errors.As(err, new(*redeliver.RateLimited)) {
			t.Errorf("%s: any other failure is %v", do, err)
		}
	}
}

// TestADeliveryThatFailsAgainSaysSo holds that the engine hears from a vendor that waits for
// its answer whether a delivery was taken, and of any why it won't send one.
func TestADeliveryThatFailsAgainSaysSo(t *testing.T) {
	b := newBench(t)
	for said, taken := range map[string]bool{`{}`: true, `{"status":202}`: true, `{"status":0}`: false, `{"status":401}`: false, `{"status":503}`: false} {
		b.answering(DoResend, said, nil)
		if err := b.Resend(t.Context(), "", address, "12", "", new(vault).keep); taken != (err == nil) || !taken && !errors.Is(err, redeliver.ErrStillFailing) {
			t.Errorf("%s is %v", said, err)
		}
	}
	for do, ask := range aboutDeliveries {
		b.answering(do, `{"refused":{"said":"The webhook is gone"}}`, nil)
		if no, ok := errors.AsType[*Refused](ask(t.Context(), b, "")); !ok || no.Said != "The webhook is gone" {
			t.Errorf("%s: the vendor's no is %v", do, no)
		}
	}
}

const (
	// woke is what a program keeps that switched a webhook on to have an event sent again,
	// and woken is where.
	woke  = `"keep":{"woken":"2026-12-27T05:00:00Z"}`
	woken = "    woken: {label: Switched on, by: program}\n"
)

// wakes is the robots' service whose program keeps when it switched on the company's webhook,
// and each agent's.
func wakes() string {
	const hook = "    hook: {"
	return strings.ReplaceAll(moduletest.Apps(), hook, woken+hook)
}

// TestWhatSendingAgainChangedIsKept holds that the engine remembers what the program says it
// changed for that, whatever came of the delivery: the company's at its address, and an
// agent's at that agent's.
func TestWhatSendingAgainChangedIsKept(t *testing.T) {
	const gone = `"refused":{"said":"The event is gone"}`
	away := errors.New("the store is away")
	for _, agent := range []string{"", "ada"} {
		for said, fails := range map[string]bool{`{` + woke + `}`: false, `{"status":503,` + woke + `}`: true, `{` + gone + `,` + woke + `}`: true} {
			b, sealed := benchOf(t, []byte(wakes())), &vault{}
			b.answering(DoResend, said, nil)
			err := b.Resend(t.Context(), agent, address, "12", "", sealed.keep)
			if want := map[string]string{agent + "/woken": "2026-12-27T05:00:00Z"}; (err != nil) != fails || !maps.Equal(sealed.what, want) {
				t.Errorf("%s at the address of %q: the engine kept %v, and it came to %v", said, agent, sealed.what, err)
			}
			lost := b.Resend(t.Context(), agent, address, "12", "", (&vault{fail: away}).keep)
			if !errors.Is(lost, away) || fails && !strings.Contains(lost.Error(), err.Error()) {
				t.Errorf("%s at the address of %q: with a store that is away it comes to %v", said, agent, lost)
			}
		}
	}
}

// TestOnlyWhatItsAddressHasIsKept holds that an answer about one address changes nothing of
// another's, and that one the engine does not take changes nothing at all.
func TestOnlyWhatItsAddressHasIsKept(t *testing.T) {
	last := strings.LastIndex(wakes(), woken)
	companys, agents := wakes()[:last]+wakes()[last+len(woken):], strings.Replace(wakes(), woken, "", 1)
	for name, c := range map[string]struct{ file, agent, said, why string }{
		"an agent's for the company":   {agents, "", `{` + woke + `}`, "which is no value of the company's the program brings"},
		"the company's for an agent":   {companys, "ada", `{` + woke + `}`, "which is no value of an agent's the program brings"},
		"a secret":                     {agents, "ada", `{"keep":{"token":"t-2"}}`, "a secret: the request that brings it says so"},
		"nothing under a name":         {agents, "ada", `{"keep":{"woken":""}}`, "keeps no id or name"},
		"beside a status that is none": {agents, "ada", `{"status":7,` + woke + `}`, "has a status that is none"},
		"beside a no without a reason": {agents, "ada", `{"refused":{"said":""},` + woke + `}`, "refuses without a word"},
	} {
		b, sealed := benchOf(t, []byte(c.file)), &vault{}
		b.answering(DoResend, c.said, nil)
		no := failed(t, b.Resend(t.Context(), c.agent, address, "12", "", sealed.keep))
		if no.Reason != host.Broke || !strings.Contains(no.Why, c.why) || sealed.what != nil {
			t.Errorf("%s: the engine kept %v, and it is %s: %s", name, sealed.what, no.Reason, no.Why)
		}
	}
	b := newBench(t)
	b.answering(DoMissed, `{"tries":[],"keep":{"org":"acme inc"}}`, nil)
	if _, err := b.Missed(t.Context(), "", address, since); failed(t, err).Reason != host.Broke {
		t.Errorf("a look at the log that keeps something is %v", err)
	}
}

// TestALogThatSaysTooLittleIsNone holds that nothing is sent again on a word left out: a try
// without its end would be taken for one that failed.
func TestALogThatSaysTooLittleIsNone(t *testing.T) {
	const whole = `{"delivery":"d-1","id":"11","at":"2026-12-26T10:00:00Z","status":503}`
	tries := func(old, by string) string { return `{"tries":[` + strings.Replace(whole, old, by, 1) + `]}` }
	for name, c := range map[string]struct {
		do   Do
		said string
	}{
		"no list":        {DoMissed, `{}`},
		"no delivery":    {DoMissed, tries(`"d-1"`, `""`)},
		"no id":          {DoMissed, tries(`"id":"11",`, ``)},
		"a long id":      {DoMissed, tries(`"11"`, `"`+strings.Repeat("1", maxName+1)+`"`)},
		"a long webhook": {DoMissed, tries(`"id"`, `"hook":"`+strings.Repeat("h", maxName+1)+`","id"`)},
		"no time":        {DoMissed, tries(`"at":"2026-12-26T10:00:00Z",`, ``)},
		"no end":         {DoMissed, tries(`,"status":503`, ``)},
		"an odd end":     {DoMissed, tries(`503`, `7`)},
		"a longer log":   {DoMissed, `{"tries":[` + strings.Repeat(whole+",", 1000) + whole + `]}`}, // and the SDK's kit takes 1000 too
		"an odd answer":  {DoResend, `{"status":7}`},
		"no reason":      {DoResend, `{"refused":{"said":""}}`},
	} {
		b := newBench(t)
		b.answering(c.do, c.said, nil)
		if no := failed(t, aboutDeliveries[c.do](t.Context(), b, "")); no.Reason != host.Broke {
			t.Errorf("%s: it is %s: %s", name, no.Reason, no.Why)
		}
	}
	b := newBench(t)
	b.answering(DoMissed, `{"tries":[`+strings.Repeat(whole+",", 999)+whole+`]}`, nil)
	if got, err := b.Missed(t.Context(), "", address, since); err != nil || len(got) != 1000 {
		t.Errorf("a whole one has %d tries, %v", len(got), err)
	}
}
