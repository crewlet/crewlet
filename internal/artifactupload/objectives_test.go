package artifactupload_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/artifacts/manifest"
	"github.com/crewlet/crewlet/internal/artifactsdomain"
	"github.com/crewlet/crewlet/internal/artifactupload"
	"github.com/crewlet/crewlet/internal/artifactupload/edits"
	"github.com/crewlet/crewlet/internal/objectives"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
)

// judged is the objective meter as the pipeline sees it, keeping every event.
type judged struct {
	mu     sync.Mutex
	events []judgedEvent
	left   []objectives.Name
}

type judgedEvent struct {
	name     objectives.Name
	answered bool
}

func (j *judged) Record(n objectives.Name, _ time.Duration, answered bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.events = append(j.events, judgedEvent{n, answered})
}

func (j *judged) Abandon(n objectives.Name, _ time.Duration) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.left = append(j.left, n)
}

// take answers the events since the last take, and forgets them.
func (j *judged) take() []judgedEvent {
	j.mu.Lock()
	defer j.mu.Unlock()
	out := j.events
	j.events = nil
	return out
}

// takeLeft answers the events abandoned since the last take, and forgets them.
func (j *judged) takeLeft() []objectives.Name {
	j.mu.Lock()
	defer j.mu.Unlock()
	out := j.left
	j.left = nil
	return out
}

// EVERY CREATE AND PUBLISH IS ONE PUBLISH SUCCESS EVENT, a client's own refusal
// answered; only a publish that moves no new bytes is a latency event, and a
// refusal is none. A publish the object store had no room for is refused too,
// but for the deployment's reason rather than the client's: its answer is a
// 5xx (507), and a bucket left full is exactly what the objective's budget is
// there to burn, so it is judged unanswered. Mutation: count a refusal as
// unanswered, count a full store as answered, or time a publish that uploaded
// bytes, and a case fails.
func TestEveryPublishIsOneObjectiveEvent(t *testing.T) {
	t.Parallel()
	h := newHarness(t, options{fillable: true})
	created := h.create(h.person("ada", h.opKey("create")), map[string]string{"index.html": page})
	success := judgedEvent{objectives.PublishSuccess, true}
	applied := judgedEvent{objectives.PublishApplied, true}
	expect := func(what string, want ...judgedEvent) {
		t.Helper()
		got := h.judged.take()
		if len(got) != len(want) {
			t.Fatalf("%s: events %+v, want %+v", what, got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Errorf("%s: event %d is %+v, want %+v", what, i, got[i], want[i])
			}
		}
	}
	expect("a create with uploaded bytes", success)

	if _, _, err := h.svc.Publish(t.Context(), h.person("ada", h.opKey("edit")), artifactupload.PublishRequest{
		Artifact: created.Artifact, Base: 1, Mode: manifest.ModePatch,
		Edits: []edits.Edit{{Old: `<script>function go()`, New: `<script>function go2()`}},
	}); err != nil {
		t.Fatal(err)
	}
	expect("an edit", applied, success)

	if _, _, err := h.svc.Publish(t.Context(), h.person("ada", h.opKey("inline")), artifactupload.PublishRequest{
		Artifact: created.Artifact, Base: 2, Mode: manifest.ModePatch,
		Files: []artifactupload.FileSpec{{Path: "a.txt", Inline: []byte("a")}},
	}); err != nil {
		t.Fatal(err)
	}
	expect("a publish with new bytes", success)

	if _, _, err := h.svc.Publish(t.Context(), h.person("ada", h.opKey("rollback")), artifactupload.PublishRequest{
		Artifact: created.Artifact, Base: 3, RestoreFrom: 1,
	}); err != nil {
		t.Fatal(err)
	}
	expect("a rollback", applied, success)

	_, _, err := h.svc.Publish(t.Context(), h.person("ada", h.opKey("moved")), artifactupload.PublishRequest{
		Artifact: created.Artifact, Base: 1, Mode: manifest.ModePatch,
		Edits: []edits.Edit{{Old: "Quarterly", New: "Annual"}},
	})
	var moved *artifactsdomain.VersionMoved
	if !errors.As(err, &moved) {
		t.Fatalf("the publish on a moved head answered %v", err)
	}
	expect("a publish on a moved head", success)

	h.fill(true)
	_, _, err = h.svc.Publish(t.Context(), h.person("ada", h.opKey("full")), artifactupload.PublishRequest{
		Artifact: created.Artifact, Base: 4, Mode: manifest.ModePatch,
		Files: []artifactupload.FileSpec{{Path: "b.txt", Inline: []byte("b")}},
	})
	var full *artifactupload.StoreFull
	if !errors.As(err, &full) {
		t.Fatalf("the publish the store had no room for answered %v", err)
	}
	expect("a publish the store had no room for", judgedEvent{objectives.PublishSuccess, false})
}

// A PUBLISH ITS CALLER WENT AWAY FROM IS ABANDONED, NOT A FAILED PUBLISH: a
// page closed or a turn stopped ended it, not the pipeline. A publish that ran
// past a deadline failed a bound, and is unanswered.
//
// Mutation: drop objectives.Abandoned from judge, and the first publish is a
// bad event.
func TestAPublishItsCallerWentAwayFromIsAbandoned(t *testing.T) {
	t.Parallel()
	h := newHarness(t, options{})
	created := h.create(h.person("ada", h.opKey("create")), map[string]string{"index.html": page})
	h.judged.take()
	edit := artifactupload.PublishRequest{
		Artifact: created.Artifact, Base: 1, Mode: manifest.ModePatch,
		Edits: []edits.Edit{{Old: `<script>function go()`, New: `<script>function go2()`}},
	}

	gone, leave := context.WithCancel(t.Context())
	leave()
	if _, _, err := h.svc.Publish(gone, h.person("ada", h.opKey("gone")), edit); err == nil {
		t.Fatal("a publish whose caller had gone published")
	}
	if got, left := h.judged.take(), h.judged.takeLeft(); len(got) != 0 ||
		!slices.Contains(left, objectives.PublishSuccess) {
		t.Errorf("events %+v, abandoned %v: want the publish abandoned and nothing counted", got, left)
	}

	late, expire := context.WithDeadline(t.Context(), time.Unix(0, 0))
	defer expire()
	if _, _, err := h.svc.Publish(late, h.person("ada", h.opKey("late")), edit); err == nil {
		t.Fatal("a publish past its deadline published")
	}
	got, left := h.judged.take(), h.judged.takeLeft()
	if !slices.Contains(got, judgedEvent{objectives.PublishSuccess, false}) || len(left) != 0 {
		t.Errorf("events %+v, abandoned %v: want an unanswered publish, a deadline being no caller "+
			"leaving", got, left)
	}
}

// A PUBLISH STILL RUNNING IS NO OBJECTIVE EVENT: the attempt holding its
// operation judges it, and a client following Retry-After past a dead node's
// run would otherwise burn the publish budget once a renewal. Its duration is
// labelled `still_running`, neither refused nor failed.
//
// Mutation: judge it like a failure, or label it `failed`, and this fails.
func TestAPublishStillRunningIsNoObjectiveEvent(t *testing.T) {
	t.Parallel()
	h := newHarness(t, options{})
	ctx := t.Context()
	id := h.create(h.person("ada", h.opKey("create")), map[string]string{"index.html": page}).Artifact
	c := h.person("ada", h.opKey("publish"))
	req := artifactupload.PublishRequest{Artifact: id, Base: 1, Mode: manifest.ModePatch,
		Files: []artifactupload.FileSpec{{Path: "notes.txt", Inline: []byte("notes")}}}
	if err := artifactupload.HoldPublishLease(ctx, h.svc, c, req); err != nil {
		t.Fatalf("premise: hold the publish's lease: %v", err)
	}
	h.judged.take()
	if _, _, err := h.svc.Publish(ctx, c, req); !errors.Is(err, artifactupload.ErrStillRunning) {
		t.Fatalf("premise: the retry beside a held lease answered %v", err)
	}
	if got := h.judged.take(); len(got) != 0 {
		t.Errorf("a publish still running was judged %+v, want no event", got)
	}
	for outcome, want := range map[string]uint64{"still_running": 1, "failed": 0, "refused": 0} {
		if got := h.meter.count(metrics.ArtifactsPublishDuration, metrics.Attrs{"outcome": outcome}); got != want {
			t.Errorf("its duration is counted %d times as %s, want %d", got, outcome, want)
		}
	}
}
