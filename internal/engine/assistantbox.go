package engine

import (
	"context"
	"errors"
	"io"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/assistant"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/nodebudget"
	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/providers/llm/harness"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/boxrun"
	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/textcut"
)

// ASK CREWLET'S BOX (ADR-3944). Each run of a question goes into a container of its own,
// closed to everything but its model and the engine's tools, where the model's entry has a
// seat's runs made in one ([config.Company.AssistantBoxProblem]) and this node makes one
// now.
//
// A QUESTION IS ANSWERED EITHER WAY, and waits for none of it: not for room beside the
// agents' runs, nor for an image, nor for a runtime that has just failed. Without a box a
// run is what it always was, on this machine with none of the harness's own tools, and its
// model is told why.

const (
	// questionBoxFiles bounds what each directory of the box holds, which counts to its
	// memory ([nodebudget.AssistantBox]).
	questionBoxFiles = 64 << 20

	// questionBoxRest is how long an entry answers without a box once one could not be made.
	// A container runtime that hangs is given up after ten seconds, which one question a
	// minute may spend and not every one.
	questionBoxRest = time.Minute

	// questionBoxOpens is how long a container has to start, take the engine's program and
	// find that it is closed. All of it is a fraction of a second, and a runtime that hangs
	// is not worth a longer wait to whoever asked.
	questionBoxOpens = 30 * time.Second

	// questionBoxWhy bounds what a model is told of why there is none.
	questionBoxWhy = 300
)

// errNoQuestionRoom is a box that this node has no memory for beside its agents' runs.
var errNoQuestionRoom = errors.New("this server has no memory free for one right now")

// answersInBox reports whether this node answers c's questions from a box, as far as c
// says: it takes questions, and it is one of the nodes that make agents' boxes.
func (e *Engine) answersInBox(c *config.Company) bool {
	return e.profile.RunsIngress() && e.profile.RunsSeats() && len(c.AssistantBoxes()) > 0
}

// questionRun is an entry of Ask Crewlet's model, whose runs go into a box where there is
// one for them.
type questionRun struct {
	e     *Engine
	c     *Company
	key   string
	plain llm.Provider
	box   *assistant.Box
	// boxed is plain with its runs in a box ([entryInBox]).
	boxed func(plain llm.Provider, box harness.Box) (llm.Provider, error)
}

// entryInBox is plain, an entry of the company's, with its runs in box. An error is why it
// has none, in words.
func entryInBox(plain llm.Provider, box harness.Box) (llm.Provider, error) {
	p, ok := plain.(*harness.Provider)
	if !ok {
		return nil, errors.New("its model is run by no harness")
	}
	boxed, err := p.Boxed(box)
	if err != nil {
		return nil, err
	}
	return boxed, nil
}

// Model is the entry's.
func (r questionRun) Model() string { return r.plain.Model() }

// Complete is one run, in a box or without one. ONLY A BOX OF WHICH NOTHING RAN is made up
// for by a run without one: anything else has been answered, or has failed as it would have
// there.
func (r questionRun) Complete(ctx context.Context, req llm.Request) (*llm.Completion, error) {
	run, cell, why := r.inBox()
	if why == "" {
		comp, err := run.Complete(ctx, r.box.Within(req))
		none, ok := errors.AsType[*harness.NoBoxError](err)
		if !ok || ctx.Err() != nil {
			return comp, err
		}
		why = r.e.noQuestionBox(ctx, r.c.questionBoxes, cell, r.key, none.Cause)
	}
	return r.plain.Complete(ctx, r.box.Without(req, why))
}

// inBox is r's entry with its runs in a box, and the backend that makes that, or why there
// is none.
func (r questionRun) inBox() (run llm.Provider, cell *sandbox.Local, why string) {
	if why = r.c.Config.AssistantBoxProblem(r.key); why != "" {
		return nil, nil, why
	}
	cell, ok := r.c.catalogue.ClosedBoxes()
	if !ok || !r.e.profile.RunsSeats() {
		return nil, nil, "this server makes no boxes: its agents' run on others"
	}
	if why = r.c.questionBoxes.resting(r.key); why != "" {
		return nil, nil, why
	}
	run, err := r.boxed(r.plain, harness.Box{Open: r.e.openQuestionBox(cell), Files: r.box.Files})
	if err != nil {
		return nil, nil, err.Error()
	}
	return run, cell, ""
}

// openQuestionBox opens a run's box on cell. A CONTAINER HAS NO NETWORK AT ALL, so there is
// no address to try from in it.
func (e *Engine) openQuestionBox(cell *sandbox.Local) func(context.Context, harness.BoxNeeds) (harness.OpenBox, error) {
	return func(ctx context.Context, needs harness.BoxNeeds) (harness.OpenBox, error) {
		ctx, cancel := context.WithTimeout(ctx, questionBoxOpens)
		defer cancel()
		box, err := boxrun.Open(ctx, e.startQuestionBox(cell, needs.Dirs), executor.BoxHelper, nil)
		if err != nil {
			return nil, err
		}
		return box, nil
	}
}

// startQuestionBox runs a command in a box on cell that has dirs, its memory held for as
// long as there is a box and no longer.
func (e *Engine) startQuestionBox(cell *sandbox.Local, dirs []string) boxrun.Exec {
	return func(ctx context.Context, argv []string, stdin io.Reader, stdout, stderr io.Writer) error {
		release, ok := e.roomForQuestion()
		if !ok {
			return errNoQuestionRoom
		}
		defer release()
		return cell.RunClosed(ctx, sandbox.ClosedSpec{Dirs: dirs, FilesBytes: questionBoxFiles,
			MemoryBytes: nodebudget.AssistantBox}, argv, stdin, stdout, stderr)
	}
}

// roomForQuestion holds the memory of one question's box until release: what the node keeps
// for one, and for a second at once room beside the agents' runs, where there is any now.
//
// WHAT RUNS ON THE KEPT MEMORY IS SEEN BESIDE IT, by whoever measures what the node has free
// for its runs ([sandbox.BoxBudget.Observe]), so on a node almost full an agent's launch may
// wait until the question is answered. The other way round it could start in memory that the
// question is about to take.
func (e *Engine) roomForQuestion() (release func(), ok bool) {
	kept := e.boxMemory.Load()
	if kept == nil {
		// A MEMORY THAT COULD NOT BE READ holds nothing back, no agent's run either.
		return func() {}, true
	}
	if kept.assistant > 0 && e.questionOnLine.CompareAndSwap(false, true) {
		return func() { e.questionOnLine.Store(false) }, true
	}
	c := e.sandboxCoordinator()
	if c == nil {
		return nil, false
	}
	room := c.BoxBudget().AdmitNow(sandbox.BoxRoom{Memory: nodebudget.AssistantBox, CPU: firstRunCPU})
	return room.Release, room != nil
}

// noQuestionBox is what the model of entry key is told where a run in a box of cell's, one
// of boxes, came to nothing for cause. The entry answers without one for a while, but for
// want of memory, which the next question may find.
func (e *Engine) noQuestionBox(ctx context.Context, boxes *questionBoxes, cell *sandbox.Local, key string, cause error) string {
	switch {
	case errors.Is(cause, errNoQuestionRoom):
		return errNoQuestionRoom.Error()
	case errors.Is(cause, sandbox.ErrImageAbsent):
		why := boxes.rest("", "the image that it is made from is being fetched to this server")
		e.fetchQuestionImage(boxes, cell) //nolint:contextcheck // under the engine's own lifetime: the image is for the questions after this one
		return why
	}
	why := textcut.Within(redact.Secrets(cause.Error()), questionBoxWhy)
	log.WarnContext(ctx, "assistant_box_not_made", "provider", key, "error", why, "detail",
		"Ask Crewlet answers without a shell of its own, and tries again with a question after a minute")
	return boxes.rest(key, "the last one could not be made: "+why)
}

// prepareQuestionBoxes has this machine hold the image of c's boxes for questions, for the
// first question to find it here.
func (e *Engine) prepareQuestionBoxes(c *Company) {
	if cell, ok := c.catalogue.ClosedBoxes(); ok && e.answersInBox(c.Config) {
		e.fetchQuestionImage(c.questionBoxes, cell)
	}
}

// fetchQuestionImage fetches in the background the image that boxes are made from by cell,
// one fetch at a time.
func (e *Engine) fetchQuestionImage(boxes *questionBoxes, cell *sandbox.Local) {
	ctx := e.teardownSignal()
	if ctx.Err() != nil || !boxes.fetch() {
		return
	}
	e.preparing.Go(func() {
		err := cell.FetchImage(ctx)
		if err != nil && ctx.Err() == nil {
			log.WarnContext(ctx, "assistant_box_image_not_fetched", "error", err, "detail",
				"until it is here Ask Crewlet answers without a shell of its own, and a mail server can't try what an agent's "+
					"container reaches; whoever needs it next asks for it again")
		}
		boxes.fetched(err)
	})
}

// questionBoxes is what this node knows of the boxes that one revision has made for
// questions: the next one's are asked afresh, whatever its last had come to.
type questionBoxes struct {
	mu sync.Mutex
	// rests are the entries that answer without a box for now, "" every one of them.
	rests map[string]boxRest
	// fetching is whether the image is on its way here.
	fetching bool
}

// boxRest is why an entry has no box until then.
type boxRest struct {
	why   string
	until time.Time
}

// resting is why entry key has no box for now, "" where one is tried.
func (q *questionBoxes) resting(key string) string {
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, of := range []string{"", key} {
		if r, ok := q.rests[of]; ok && time.Now().Before(r.until) {
			return r.why
		}
	}
	return ""
}

// rest has entry key, "" every one, answer without a box for a while, and is why.
func (q *questionBoxes) rest(key, why string) string {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.rests == nil {
		q.rests = map[string]boxRest{}
	}
	q.rests[key] = boxRest{why: why, until: time.Now().Add(questionBoxRest)}
	return why
}

// fetch begins a fetch of the image, false where one is under way.
func (q *questionBoxes) fetch() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	begun := !q.fetching
	q.fetching = true
	return begun
}

// fetched is the end of a fetch of the image: boxes are made from it again, or it could not
// be had.
func (q *questionBoxes) fetched(err error) {
	if err != nil {
		q.rest("", "the image that it is made from could not be fetched to this server")
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	q.fetching = false
	if err == nil {
		delete(q.rests, "")
	}
}
