package engine

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/providers/llm/harness"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
)

// WHAT A HARNESS'S OWN MODEL NAMES RUN ("opus" is Claude Code's latest Opus) is
// asked of the harness installed on this node ([harness.ReadModels]), the one
// its model checks run, when a page first wants it. The answer is this node's
// alone, in memory: two nodes on two releases answer differently, and both are
// right.
//
// ASKED AGAIN WHEN THE INSTALL MOVES, since a release is what changes the
// answer, and after [harnessNamesFresh] for a wrapper whose target moved under
// it. A read that failed stands for [harnessNamesRetry], so a harness that does
// not answer is not started again by every page view.

const (
	// harnessNamesFresh is how long an install that has not moved is not asked
	// again: a day, as the model catalogue's copy is kept beside it.
	harnessNamesFresh = 24 * time.Hour

	// harnessNamesRetry is how long a failed read stands: ten minutes, as a
	// catalogue that could not be fetched does.
	harnessNamesRetry = 10 * time.Minute

	// harnessNamesWait is how long a page waits for a read: three times the
	// slowest measured (1.6 s), and half of what the dashboard waits for the
	// question, so a harness that hangs never costs a page the catalogue's
	// list (internal/api's TestTheDashboardWaitsPastEveryReadAQueryWaitsOn).
	// The read goes on, and answers the next page.
	harnessNamesWait = 5 * time.Second
)

// HarnessNamesWait is how long [Engine.HarnessNames] waits at most.
func HarnessNamesWait() time.Duration { return harnessNamesWait }

// harnessNames is what each harness on this node was asked last, by its name.
type harnessNames struct {
	mu    sync.Mutex
	asked map[string]*harnessNamesRead

	// read is [harness.ReadModels] outside a test.
	read func(context.Context, harnessprofile.Profile) ([]harness.NamedModel, error)
}

// harnessNamesRead is one read of one install. What it answered, when, and why
// it could not are written before done closes and only read after.
type harnessNamesRead struct {
	install string
	done    chan struct{}

	at    time.Time
	names []harness.NamedModel
	err   error
}

// standing reports whether r still answers for install: a read under way, or
// one that ended inside its time.
func (r *harnessNamesRead) standing(install string) bool {
	if r == nil || r.install != install {
		return false
	}
	select {
	case <-r.done:
	default:
		return true
	}
	if r.err != nil {
		return time.Since(r.at) < harnessNamesRetry
	}
	return time.Since(r.at) < harnessNamesFresh
}

// HarnessNames answers the names the harness called name resolves itself, each
// with the model it runs, as the one installed on this node says; none where it
// has no such names. An error says why this node cannot answer, for a person.
func (e *Engine) HarnessNames(ctx context.Context, name string) ([]harness.NamedModel, error) {
	profile, install, err := e.installedReader(name)
	if err != nil || profile.ModelRead == nil {
		return nil, err
	}
	//nolint:contextcheck // the read runs on the node's lifetime (modelChecks.base), never the page's: one that gave up leaves the next an answer
	read, err := e.askHarnessNames(name, install, profile)
	if err != nil {
		return nil, err
	}
	wait := time.NewTimer(harnessNamesWait)
	defer wait.Stop()
	select {
	case <-read.done:
		return slices.Clone(read.names), read.err
	case <-wait.C:
		return nil, fmt.Errorf("%s is still being asked: ask again in a moment", profile.Binary)
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// askHarnessNames is the read that answers for install, started where none
// stands. ON THE NODE'S LIFETIME, as a model check runs, never the page's: a
// page that gave up leaves the next one an answer.
func (e *Engine) askHarnessNames(name, install string, profile harnessprofile.Profile) (*harnessNamesRead, error) {
	h := &e.harnessNames
	ask := harness.ReadModels
	if h.read != nil {
		ask = h.read
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if had := h.asked[name]; had.standing(install) {
		return had, nil
	}
	ctx, err := e.modelChecks.begin()
	if err != nil {
		return nil, err
	}
	read := &harnessNamesRead{install: install, done: make(chan struct{})}
	if h.asked == nil {
		h.asked = map[string]*harnessNamesRead{}
	}
	h.asked[name] = read
	go func() {
		defer e.modelChecks.running.Done()
		defer close(read.done)
		read.names, read.err = ask(ctx, profile)
		read.at = time.Now()
		if read.err != nil && ctx.Err() == nil {
			log.WarnContext(ctx, "harness_model_names_unread", "harness", name,
				"binary", string(profile.Binary), "error", read.err, "retry_after", harnessNamesRetry)
		}
	}()
	return read, nil
}

// installedReader is the profile the harness called name is asked with, and
// which install of it this node has: the first active entry's whose binary is
// here, since an entry may name one outside PATH (`overrides.binary`), else the
// built-in's. The zero profile where none can be asked.
func (e *Engine) installedReader(name string) (harnessprofile.Profile, string, error) {
	var profiles []harnessprofile.Profile
	if c := e.Company(); c != nil && c.Config != nil {
		for _, key := range slices.Sorted(maps.Keys(c.Config.Providers.LLM)) {
			spec := c.Config.Providers.LLM[key]
			if spec.HarnessName() != name {
				continue
			}
			if p, err := harnessprofile.Load(name, spec.Overrides); err == nil {
				profiles = append(profiles, p)
			}
		}
	}
	if p, ok := harnessprofile.Builtin(name); ok {
		profiles = append(profiles, p)
	}
	var missing error
	for _, p := range profiles {
		if p.ModelRead == nil {
			continue
		}
		install, err := installOf(string(p.Binary))
		if err == nil {
			return p, install, nil
		}
		missing = err
	}
	return harnessprofile.Profile{}, "", missing
}

// installOf names the install a binary resolves to: another release is another
// file, or the same path rewritten.
func installOf(binary string) (string, error) {
	path, err := exec.LookPath(binary)
	if errors.Is(err, exec.ErrNotFound) {
		return "", fmt.Errorf("%s is not installed on this node", binary)
	}
	if err != nil {
		return "", fmt.Errorf("%s cannot be run on this node: %w", binary, err)
	}
	if target, linkErr := filepath.EvalSymlinks(path); linkErr == nil {
		path = target
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("%s cannot be read on this node: %w", binary, err)
	}
	return fmt.Sprintf("%s %d %d", path, info.Size(), info.ModTime().UnixNano()), nil
}
