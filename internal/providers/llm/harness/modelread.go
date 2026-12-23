package harness

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
	"github.com/crewlet/crewlet/internal/redact"
)

// NamedModel is a name a harness resolves itself, and the model it runs today:
// Claude Code's `opus` is its latest Opus.
type NamedModel struct {
	// ID is what the harness takes as its model argument, and Name how the
	// harness writes it.
	ID, Name string
	// Model is the id of the model it runs.
	Model string
}

// ErrNoModelRead is a harness whose profile cannot ask it for its model names.
var ErrNoModelRead = errors.New("harness: this harness has no read of its own model names")

// modelReadTimeout bounds one read: measured at 0.3 to 1.6 s on a cold start,
// so twenty seconds is headroom on a loaded host.
const modelReadTimeout = 20 * time.Second

// ReadModels asks the harness installed on this host what its own names for a
// model run ([harnessprofile.ModelRead]). It is asked signed in to nothing, in
// a throwaway home, so no entry's login, settings or limit has a part in the
// answer, and with no model call. [ErrNoModelRead] where the profile has no
// such read.
func ReadModels(ctx context.Context, profile harnessprofile.Profile) ([]NamedModel, error) {
	read := profile.ModelRead
	if read == nil {
		return nil, ErrNoModelRead
	}
	dir, err := os.MkdirTemp("", "harness-models-*")
	if err != nil {
		return nil, fmt.Errorf("harness: a home for the model read: %w", err)
	}
	defer func() {
		if rmErr := os.RemoveAll(dir); rmErr != nil {
			log.WarnContext(ctx, "harness_models_home_not_removed", "home", dir, "error", rmErr,
				"detail", "a model read's throwaway home is left on this node's disk; remove it by hand")
		}
	}()
	home := &Checkout{Home: filepath.Join(dir, "home"), Cache: filepath.Join(dir, "cache")}
	if err = prepareHome(home.Home, home.Cache); err != nil {
		return nil, err
	}
	res, err := run(ctx, invocation{
		binary: profile.Binary, args: read.Args, stdin: read.Stdin + "\n",
		dir: home.Home, env: buildEnv(profile, home, read.Fence, Auth{Mode: AuthSubscription}),
		timeout: modelReadTimeout, grace: termGrace, outDir: dir, setting: "TMPDIR", lineStream: true,
	})
	if err != nil {
		return nil, err
	}
	return namedModels(read, res)
}

// namedModels reads a model read's result. An entry that names no other model
// is no name of the harness's own: it is that model's id, which a catalogue
// lists.
func namedModels(read *harnessprofile.ModelRead, res *rawResult) ([]NamedModel, error) {
	switch {
	case res.timedOut:
		return nil, fmt.Errorf("harness: the model read did not answer within %s", modelReadTimeout)
	case res.unfinished() != "":
		return nil, fmt.Errorf("harness: the model read %s", res.unfinished())
	}
	var listed []any
	for line := range strings.SplitSeq(res.stdout, "\n") {
		doc, ok := decodeObject(strings.TrimSpace(line))
		if !ok {
			continue
		}
		if v, found := lookup(doc, read.Models); found {
			listed, _ = v.([]any)
			break
		}
	}
	if listed == nil {
		said := firstLine(ansiEscape.ReplaceAllString(res.stderr, ""))
		return nil, fmt.Errorf("harness: the model read listed no models and exited %d: %s", res.exitCode,
			clipBytes(redact.Secrets(said), maxStatusDetail))
	}
	names := []NamedModel{}
	for _, entry := range listed {
		doc, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		id, _ := textAt(doc, read.ID)
		model, _ := textAt(doc, read.Model)
		if id == "" || model == "" || id == model || slices.Contains(read.Except, id) {
			continue
		}
		name, ok := textAt(doc, read.Name)
		if !ok {
			name = id
		}
		names = append(names, NamedModel{ID: id, Name: name, Model: model})
	}
	return names, nil
}
