package engine

import (
	"slices"
	"strings"
	"testing"
	"time"

	natsjs "github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/emaildomain"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/words"
	"github.com/crewlet/crewlet/internal/worklet"
)

// NO EMAIL GOES OUT AFTER ITS LOG WENT ON WITHOUT RECORDS IT HAD, until a person has looked: a lost claim or "sent" is an
// answer that stands waiting again. The stop is there before the log serves, takes a person's place and names them, and
// gives the engine's own its reason too, so that whoever has looked for that one looks anew. It stays where the reanchor fails after it. A reanchor that
// gives nothing up stops nothing, nor does one that is refused, one of another log, or one of a company with no email.
//
// Mutations: leave out the stop; stop at every reanchor, of any log, or of an empty book; keep a person's stop, or leave
// the restore's as it is or replace it, or take its date; look into the rows alone; leave EmailStopped out beside an error.
func TestAReanchorThatGivesEmailsUpStopsEmail(t *testing.T) {
	t.Parallel()
	e, js := aRunningNodeOf(t, emailSettingsDoc(2))
	quietRetention(t, e)
	stream, fleet := emaildomain.Domain{}.Stream(), e.backends.Fleet
	stands := func() coord.EmailStop {
		t.Helper()
		stop, _, err := fleet.EmailStop(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return stop
	}
	reanchor := func(spec statelog.StreamSpec, force bool) (Reanchored, error) {
		t.Helper()
		view, err := e.ReanchorStatus(t.Context(), spec.Name)
		if err != nil {
			t.Fatal(err)
		}
		return e.Reanchor(t.Context(), ReanchorRequest{Stream: spec.Name, Confirm: statelog.ConfirmationOf(view.CreatedAt),
			By: reanchorOperator, Force: force})
	}
	// rebuilt builds the log anew and re-anchors it, and holds the answer to whether that stopped email.
	rebuilt := func(what string, spec statelog.StreamSpec, force, stops bool) {
		t.Helper()
		rebuildLog(t, js, spec)
		e.core.Load().log.publishPositions(t.Context())
		stood := stands().By != ""
		done, err := reanchor(spec, force)
		if err != nil || done.EmailStopped != stops || done.EmailStoppedAlready != stood || (stands().By != "") != stops {
			t.Fatalf("%s: %+v, %v, and the stop is %+v; want email stopped=%v", what, done, err, stands(), stops)
		}
	}
	lift := func() {
		t.Helper()
		if lifted, err := fleet.DeleteEmailStop(t.Context(), stands().Version); err != nil || !lifted {
			t.Fatalf("lift the stop: %v, %v", lifted, err)
		}
	}

	rebuilt("a company with no email", stream, true, false)
	// ONE NODE'S COPY IS PUT BACK INTO SERVICE after its log has caught up, so the first emails can be refused unwritten.
	waitUntil(t, 20*time.Second, "an email to be accepted", func() bool {
		s, err := emailBook(t, e).Take(t.Context(), emailToSWE(t, 1))
		return err == nil && s.State == email.StateAccepted
	})
	rebuilt("a reanchor that gives nothing up", stream, false, false)
	rebuilt("one of another log", worklet.Domain{}.Stream(), true, false)

	if _, stopped, err := fleet.CreateEmailStop(t.Context(), omarsStop); err != nil || !stopped {
		t.Fatalf("stop email: %v, %v", stopped, err)
	}
	if _, err := e.Reanchor(t.Context(), ReanchorRequest{Stream: stream.Name, Confirm: "2020-01-01T00:00:00Z", By: reanchorOperator,
		Force: true}); err == nil || stands().By != omarsStop.By {
		t.Fatalf("a refused reanchor answers %v and leaves %+v, want Omar's stop", err, stands())
	}
	rebuilt("one that is forced, over a person's stop", stream, true, true)
	stop := stands()
	if stop.By != reanchorStopsAs || stop.ByKind != iam.ActorSystem || !strings.Contains(stop.Reason, "`crewlet email resume`") ||
		!strings.Contains(stop.Reason, "Ask omar.ali too") || strings.Contains(stop.Reason, omarsStop.Reason) {
		t.Errorf("whoever asks is told: %+v", stop)
	}
	lift()

	if _, err := stopEmailAnew(t.Context(), fleet, restoresStop(time.Now())); err != nil {
		t.Fatal(err)
	}
	restores := stands()
	rebuilt("one over a restore's stop", stream, true, true)
	// THE STOP THAT SOMEBODY HAS READ IS NOT THE ONE THAT STANDS, so they can't lift it on what they saw.
	if lifted, err := fleet.DeleteEmailStop(t.Context(), restores.Version); err != nil || lifted {
		t.Errorf("whoever looked before the reanchor lifts its stop: %v, %v", lifted, err)
	}
	// AND A SECOND ONE leaves one sentence, of the newest: a reason has a bound.
	rebuilt("another over it", stream, true, true)
	both := stands()
	if both.By != restores.By || !both.At.Equal(restores.At) || !strings.HasPrefix(both.Reason, restores.Reason+lookAnew+string(byReanchor)) ||
		strings.Count(both.Reason, lookAnew) != 1 {
		t.Errorf("a restore's stop stands as %+v, want it as it was and with the reanchor", both)
	}
	lift()

	// A LOG THAT IS MADE ANEW under a node that has just re-anchored it lost nothing that these rows lack.
	rebuildLog(t, js, stream)
	e.core.Load().log.publishPositions(t.Context())
	if stop := stands(); stop.By != "" {
		t.Errorf("with every node at the reanchor's own record, email is stopped for a loss: %+v", stop)
	}

	// THE BROKER TAKES NO MORE RECORDS, so the reanchor fails at its own.
	seal(t, js, stream.Name)
	if done, err := reanchor(stream, true); err == nil || !done.EmailStopped || stands().By != reanchorStopsAs {
		t.Errorf("one that fails at its record answers %+v, %v, with the stop %+v; want email stopped", done, err, stands())
	}
}

// AN EMAIL THAT ONLY THE LOG HOLDS COUNTS, since the rows take it once the log is read on.
//
// Mutation: look into the rows alone.
func TestAnEmailOnlyTheLogHoldsStopsEmailToo(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	e, _ := aRunningNodeOf(t, emailSettingsDoc(2))
	running := e.core.Load().log.Domain(emaildomain.Domain{}.Name())
	if stopped, _, err := e.stopReanchoredEmail(ctx, running); err != nil || stopped {
		t.Fatalf("the premise: with no email it says %v, %v", stopped, err)
	}
	if _, _, err := running.log.Append(ctx, emaildomain.BookSubject().Wire(), "op-only-there", nil, []byte("sealed")); err != nil {
		t.Fatal(err)
	}
	if stopped, _, err := e.stopReanchoredEmail(ctx, running); err != nil || !stopped {
		t.Fatalf("with one on the log alone it says %v, %v", stopped, err)
	}
}

// EVERY REASON HAS ROOM FOR THE LONGEST NAME AND FOR WHAT IS LOST AFTER IT, in whichever order and however often, or the
// stop is refused, and with it the reanchor, or every email that waits for the stop. No cause is lost with it.
//
// Mutations: gain a sentence for each loss, or name the newest cause alone.
func TestAReasonHasRoomForTheLongestNameAndEveryLossAfterIt(t *testing.T) {
	t.Parallel()
	longest := omarsStop
	longest.By = strings.Repeat("o", coord.MaxActorBytes)
	longest.At = time.Date(2026, time.September, 30, 0, 0, 0, 0, time.UTC)
	loss := coord.EmailLoss{After: longest.At, Upto: longest.At.Add(time.Minute)}
	for name, reason := range map[string]string{
		"a reanchor's":            reanchoredEmailReason(longest.At, longest),
		"a restore's":             restoredEmailReason(longest.At, longest),
		"a loss's":                lossStops(loss)(longest).Reason,
		"a log's that began anew": lossStops(coord.EmailLoss{Upto: loss.Upto})(longest).Reason,
	} {
		if !strings.Contains(reason, "Ask "+longest.By+" too") {
			t.Errorf("%s names nobody to ask: %s", name, reason)
		}
		stood := coord.EmailStop{By: reanchorStopsAs, ByKind: iam.ActorSystem, At: longest.At, Reason: reason}
		for _, order := range [][]words.Said{{byReanchor}, {byBroker}, {byReanchor, byBroker}, {byBroker, byReanchor, byBroker}} {
			stop := stood
			for _, by := range order {
				stop = lostAgain(stop, by, longest.At)
			}
			if err := stop.Validate(); err != nil {
				t.Errorf("%s with %s after it: %v (%d characters)", name, words.And(order), err, len(stop.Reason))
			}
			said, since, _ := strings.Cut(stop.Reason, lookAnew)
			if said != reason || strings.Contains(since, string(byReanchor)) != slices.Contains(order, byReanchor) ||
				strings.Contains(since, string(byBroker)) != slices.Contains(order, byBroker) {
				t.Errorf("%s with %s after it says: %s", name, words.And(order), stop.Reason)
			}
		}
	}
}

// ONE LOSS IS SAID ONCE, WHATEVER THE CLOCK OF WHOEVER STOPPED EMAIL FOR IT SAYS, and to whoever looked before a later one
// that one is the newer: it is dated when it was noticed, by a reanchor or the broker, and never by what was lost.
//
// Mutations: take the stop's own date for how far its loss goes; date a loss of the broker's by its last record.
func TestALossIsSaidOnceAndDatedWhenItWasNoticed(t *testing.T) {
	t.Parallel()
	lost := time.Now().UTC()
	loss := coord.EmailLoss{After: lost.Add(-2 * time.Hour), Upto: lost, Stopped: true}
	stop := lossStops(loss)(coord.EmailStop{})
	stop.At = lost.Add(-time.Hour) // by a clock that is behind the broker's
	for name, again := range map[string]coord.EmailLoss{
		"the same loss, by another node":          loss,
		"the same, by one that had read less far": {After: loss.After, Upto: lost.Add(-time.Minute), Stopped: true},
	} {
		if got := lossStops(again)(stop); got != stop {
			t.Errorf("%s: over %+v stands %+v", name, stop, got)
		}
	}
	further := coord.EmailLoss{After: loss.After, Upto: lost.Add(time.Minute), Stopped: true}
	if got := lossStops(further)(stop); got.Lost != further || !strings.Contains(got.Reason, lookAnew+string(byBroker)) {
		t.Errorf("a loss that goes further leaves %+v", got)
	}

	const minute = "2 January 2006, 15:04 UTC"
	dated := func(s coord.EmailStop) time.Time {
		t.Helper()
		_, last, _ := strings.Cut(s.Reason, " lost more records by ")
		at, err := time.Parse(minute, strings.TrimSuffix(last, "."))
		if err != nil {
			t.Fatalf("the sentence of a later loss has no date: %s", s.Reason)
		}
		return at
	}
	re := lostAgain(stop, byReanchor, time.Now())
	older := coord.EmailLoss{After: lost.Add(-72 * time.Hour), Upto: lost.Add(-48 * time.Hour), Stopped: true}
	if got := lossStops(older)(re); dated(got).Before(dated(re)) {
		t.Errorf("after a reanchor, a loss of older records takes its date back from %s to %s", dated(re), dated(got))
	}
}

// seal has the broker refuse every further record of stream.
func seal(t *testing.T, js natsjs.JetStream, stream string) {
	t.Helper()
	log, err := js.Stream(t.Context(), stream)
	if err != nil {
		t.Fatal(err)
	}
	cfg := log.CachedInfo().Config
	cfg.Sealed = true
	if _, err = js.UpdateStream(t.Context(), cfg); err != nil {
		t.Fatalf("seal %s: %v", stream, err)
	}
}
