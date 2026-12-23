package advisordomain_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/advisordomain"
	"github.com/crewlet/crewlet/internal/fleettime"
)

// The runs that look, in the order the cases begin them.
const (
	firstLook  = "1f0e9d8c-7b6a-4594-8372-615041302f1e"
	secondLook = "2a1f0e9d-8c7b-4a65-9483-72615041302f"
)

// lookInto is what the first of them found in o, standing for span.
func lookInto(o advisordomain.Opening, span time.Duration) advisordomain.Look {
	return advisordomain.Look{Episode: o.Episode, Run: firstLook, Severity: o.Severity, VerdictDigest: o.VerdictDigest,
		Outcome: advisordomain.LookSetting, Cause: "The seat waits for a tool nobody gave it.",
		Advice: "Give the seat the tool.", Read: []string{"the seat's tools", "what changed the day before"}, For: span}
}

// AN EPISODE OPENS WITH ITS KEY'S LAST LOOK WHILE THAT STANDS, a span counted on
// the log's clock from the look's own stamp: a condition that comes and goes is
// looked into once in it, however often it comes back, and then again.
//
// Mutations, each red: carry a look whatever its span; carry none; and copy the
// look of the episode that closed last, which moves the span with each return.
func TestAnEpisodeOpensWithItsKeysLastLookWhileThatStands(t *testing.T) {
	t.Parallel()
	const span = 7 * 24 * time.Hour
	e := newEstate(t)
	at := func(o advisordomain.Opening) advisordomain.FindingRow {
		t.Helper()
		row, _, err := e.reader().Finding(t.Context(), o.Episode, stale)
		if err != nil {
			t.Fatalf("read the episode: %v", err)
		}
		return row
	}
	episode := opening(idleKey, advisordomain.SeverityCosts, t0)
	e.apply(record(t, idleKey, advisordomain.OpOpen, "open", episode), t0)
	if row := at(episode); row.Look != nil || !row.LookedAt.IsZero() {
		t.Fatalf("an episode nobody looked into holds %+v, at %v", row.Look, row.LookedAt)
	}
	want, looked := lookInto(episode, span), t0.Add(time.Hour)
	e.apply(record(t, idleKey, advisordomain.OpLook, "look", want), looked)
	for i, back := range []struct {
		label  string
		after  time.Duration
		stands bool
	}{
		{"a day after the look", 24 * time.Hour, true},
		{"a microsecond before its span is out", span - time.Microsecond, true},
		{"as its span is out", span, false},
	} {
		returns := looked.Add(back.after)
		e.apply(record(t, idleKey, advisordomain.OpMove, fmt.Sprintf("close-%d", i), closing(episode.Episode)), returns)
		episode = opening(idleKey, advisordomain.SeverityCosts, returns)
		e.apply(record(t, idleKey, advisordomain.OpOpen, fmt.Sprintf("open-%d", i), episode), returns)
		row := at(episode)
		switch {
		case back.stands && (row.Look == nil || !reflect.DeepEqual(*row.Look, want) || !row.LookedAt.Equal(looked)):
			t.Errorf("back %s, it opens with %+v, looked into at %v; want the look into the first episode, "+
				"dated %v", back.label, row.Look, row.LookedAt, looked)
		case !back.stands && (row.Look != nil || !row.LookedAt.IsZero()):
			t.Errorf("back %s, it opens with %+v, want a finding nobody has looked into", back.label, row.Look)
		}
	}
}

// A LOOK IS KEPT ON AN EPISODE THAT CLOSED MEANWHILE, since a fault often passes
// while the model reads, and on no other key's: it says who looked, and it moves
// nothing else of the episode.
//
// Mutation: refuse a closed episode's, as an explanation's is, and what the look
// cost is spent again when the fault comes back.
func TestALookIsKeptOnAnEpisodeThatClosedMeanwhile(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openAdvisorLog(t), "data-1")
	o, other := opening(idleKey, advisordomain.SeverityCosts, writerClock), opening(starvedKey, advisordomain.SeverityBlocks, writerClock)
	n.open(o)
	n.open(other)
	n.move(engineCall(), idleKey, closing(o.Episode))
	look := lookInto(o, time.Hour)
	if _, err := n.writer.Look(t.Context(), engineCall(), idleKey, look); err != nil {
		t.Fatalf("a look into an episode that closed: %v", err)
	}
	row, lines := n.finding(o.Episode)
	if row.Look == nil || !reflect.DeepEqual(*row.Look, look) || row.LookedAt.IsZero() ||
		row.State != advisordomain.StateResolved {
		t.Errorf("the episode reads %+v with the look %+v, want it resolved still, with the look", row, row.Look)
	}
	if last := lines[len(lines)-1]; last.Event != advisordomain.EventLooked || last.ByName != "engine" {
		t.Errorf("its history ends %+v, want the engine's look", last)
	}
	for label, key := range map[string]string{"another finding's": starvedKey, "one never recorded": poolKey} {
		if _, err := n.writer.Look(t.Context(), engineCall(), key, look); !errors.Is(err, advisordomain.ErrNotFound) {
			t.Errorf("the look written on %s: %v, want ErrNotFound", label, err)
		}
	}
	if row, _ := n.finding(other.Episode); row.Look != nil {
		t.Errorf("the other finding holds %+v, a look into this one", row.Look)
	}
}

// A LOOK'S RUN IS READ AS A LOOK ALONE, from the moment it begins: it names the
// episodes it is into, before it has spent anything and once it has ended, and is
// neither a press somebody made nor when the company was last checked.
//
// Mutations, each red: leave the looks in the pending requests, or in the latest
// run; read them oldest first; and drop the findings from the begin's row.
func TestALooksRunIsReadAsALookAlone(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openAdvisorLog(t), "data-1")
	const checked = "4c7d2e91-3b5a-4f60-8e1d-9a2b7c6d5e4f"
	record := func(run string, trigger advisordomain.Trigger, kind advisordomain.RunKind, ended time.Time) {
		t.Helper()
		if _, err := n.writer.RecordRun(t.Context(), engineCall(), advisordomain.RunRecord{Run: run, Trigger: trigger,
			StartedAt: fleettime.StoredStarted(ended.Add(-time.Minute)), EndedAt: fleettime.StoredStarted(ended),
			Status: advisordomain.RunFailed, Classes: json.RawMessage(`[]`), RunKind: kind}); err != nil {
			t.Fatalf("record %s: %v", run, err)
		}
	}
	record(checked, advisordomain.TriggerSchedule, "", writerClock)
	into := []string{advisordomain.EpisodeID(idleKey, writerClock), advisordomain.EpisodeID(starvedKey, writerClock)}
	begin := func(run string) error {
		_, err := n.writer.BeginRun(t.Context(), engineCall(), advisordomain.RunBegun{Run: run,
			Trigger: advisordomain.TriggerEvent, RunKind: advisordomain.RunKindLook, Findings: into})
		return err
	}
	if err := begin(firstLook); err != nil {
		t.Fatalf("begin: %v", err)
	}
	if err := begin(firstLook); !errors.Is(err, advisordomain.ErrExists) {
		t.Errorf("a run begun twice: %v, want ErrExists", err)
	}
	r := n.reader()
	looks, err := r.Looks(t.Context(), stale)
	if err != nil || len(looks) != 1 || looks[0].ID != firstLook || looks[0].Status != "" ||
		looks[0].Trigger != advisordomain.TriggerEvent || looks[0].Kind != advisordomain.RunKindLook ||
		looks[0].RequestedAt.IsZero() || !slices.Equal(looks[0].Findings, into) {
		t.Fatalf("the looks are %+v (%v), want the one begun, still running, into %v", looks, err, into)
	}
	if pending, pendingErr := r.PendingRequests(t.Context(), stale); pendingErr != nil || len(pending) != 0 {
		t.Errorf("the pending requests are %+v (%v): nobody pressed anything", pending, pendingErr)
	}
	record(firstLook, advisordomain.TriggerEvent, advisordomain.RunKindLook, writerClock.Add(time.Hour))
	if err := begin(secondLook); err != nil {
		t.Fatalf("begin the second: %v", err)
	}
	looks, err = r.Looks(t.Context(), stale)
	if err != nil || len(looks) != 2 || looks[0].ID != secondLook || looks[1].ID != firstLook ||
		looks[1].Status != advisordomain.RunFailed || !slices.Equal(looks[1].Findings, into) {
		t.Errorf("the looks are %+v (%v), want the second over the first, which failed and still names what "+
			"it was into", looks, err)
	}
	latest, found, err := r.LatestRun(t.Context(), stale)
	if err != nil || !found || latest.ID != checked {
		t.Errorf("the latest run is %+v (%v, %v), want the last check: a look checks one finding", latest, found, err)
	}
}

// THE WRITER REFUSES A LOOK THE LOG CANNOT KEEP, and a run of one a person asks
// for or that is into nothing: the applier judges neither.
func TestTheWriterRefusesALookTheLogCannotKeep(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openAdvisorLog(t), "data-1")
	o := opening(idleKey, advisordomain.SeverityCosts, writerClock)
	n.open(o)
	end, _ := n.log.End(t.Context())
	for label, edit := range map[string]func(l *advisordomain.Look){
		"no run":                    func(l *advisordomain.Look) { l.Run = "" },
		"an unknown severity":       func(l *advisordomain.Look) { l.Severity = "urgent" },
		"a verdict not a digest":    func(l *advisordomain.Look) { l.VerdictDigest = "sha256:abc" },
		"an unknown outcome":        func(l *advisordomain.Look) { l.Outcome = "solved" },
		"a cause past its bound":    func(l *advisordomain.Look) { l.Cause = strings.Repeat("x", advisordomain.MaxExplanationBytes+1) },
		"an advice of two lines":    func(l *advisordomain.Look) { l.Advice = "Give it.\nThe tool." },
		"a read past its bound":     func(l *advisordomain.Look) { l.Read = []string{strings.Repeat("x", advisordomain.MaxLookReadBytes+1)} },
		"too many reads":            func(l *advisordomain.Look) { l.Read = slices.Repeat([]string{"x"}, advisordomain.MaxLookReads+1) },
		"a span that ends before":   func(l *advisordomain.Look) { l.For = -time.Second },
		"an episode that is no one": func(l *advisordomain.Look) { l.Episode = "episode-1" },
	} {
		l := lookInto(o, time.Hour)
		edit(&l)
		if _, err := n.writer.Look(t.Context(), engineCall(), idleKey, l); !errors.Is(err, advisordomain.ErrInvalid) {
			t.Errorf("%s: %v, want ErrInvalid", label, err)
		}
	}
	for label, edit := range map[string]func(r *advisordomain.RunBegun){
		"a run with no id":     func(r *advisordomain.RunBegun) { r.Run = "" },
		"one a person started": func(r *advisordomain.RunBegun) { r.Trigger = advisordomain.TriggerPerson },
		"one of the rules":     func(r *advisordomain.RunBegun) { r.RunKind = advisordomain.RunKindRules },
		"one into nothing":     func(r *advisordomain.RunBegun) { r.Findings = nil },
		"one into more than it may": func(r *advisordomain.RunBegun) {
			r.Findings = slices.Repeat(r.Findings, advisordomain.MaxLookFindings+1)
		},
		"one into no episode": func(r *advisordomain.RunBegun) { r.Findings = []string{"episode-1"} },
	} {
		r := advisordomain.RunBegun{Run: firstLook, Trigger: advisordomain.TriggerEvent,
			RunKind: advisordomain.RunKindLook, Findings: []string{o.Episode}}
		edit(&r)
		if _, err := n.writer.BeginRun(t.Context(), engineCall(), r); !errors.Is(err, advisordomain.ErrInvalid) {
			t.Errorf("%s: %v, want ErrInvalid", label, err)
		}
	}
	if _, err := n.writer.RequestRun(t.Context(), personCall("ada"), advisordomain.RunRequest{Run: firstLook, By: "ada",
		RunKind: advisordomain.RunKindLook}); !errors.Is(err, advisordomain.ErrInvalid) {
		t.Errorf("a person's request of a look: %v, want ErrInvalid: the engine begins them", err)
	}
	if after, _ := n.log.End(t.Context()); after != end {
		t.Errorf("the log took %d records after refusals", after-end)
	}
}
