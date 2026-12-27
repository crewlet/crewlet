package assistanttest

import (
	"context"
	"sync"

	"github.com/crewlet/crewlet/internal/assistant"
	"github.com/crewlet/crewlet/internal/providers/llm"
)

// Boxes is a node that makes a box for each run of a turn's model
// ([evals.RigOptions.Boxed]): it does with a [assistant.Box] what the engine and the
// harness do, but for the container.
type Boxes struct {
	// Refused is why no box is made, "" for a node that makes one.
	Refused string
	// Leave is what a run leaves in the place of what it began with, or why that is lost;
	// nil leaves what it began with.
	Leave func(began []byte) (left []byte, lost string)
	// Ended, where set, is told once what a run left was handed on.
	Ended func()

	mu    sync.Mutex
	began []string
}

// Run is run with each of its runs in a box of its own.
func (b *Boxes) Run(run llm.Provider, box *assistant.Box) llm.Provider {
	return &boxedRun{Provider: run, boxes: b, box: box}
}

// Began is what each run so far began with.
func (b *Boxes) Began() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.began...)
}

type boxedRun struct {
	llm.Provider
	boxes *Boxes
	box   *assistant.Box
}

// Complete implements [llm.Provider].
func (r *boxedRun) Complete(ctx context.Context, req llm.Request) (*llm.Completion, error) {
	if why := r.boxes.Refused; why != "" {
		return r.Provider.Complete(ctx, r.box.Without(req, why))
	}
	req = r.box.Within(req)
	files := r.box.Files.Laid()
	r.boxes.mu.Lock()
	r.boxes.began = append(r.boxes.began, string(files))
	r.boxes.mu.Unlock()
	out, err := r.Provider.Complete(ctx, req)
	lost := ""
	if r.boxes.Leave != nil {
		files, lost = r.boxes.Leave(files)
	}
	r.box.Files.Left(files, lost)
	if r.boxes.Ended != nil {
		r.boxes.Ended()
	}
	return out, err
}
