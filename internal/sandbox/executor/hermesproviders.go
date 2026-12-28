package executor

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// errProvidersAnswer is an ask Hermes did not answer in its words.
var errProvidersAnswer = errors.New("Hermes Agent did not say which providers it knows")

var _ sandbox.ProviderNamer = (*Runner)(nil)

// providersNamed is a harness that can be asked which provider a name is, and where it
// calls one.
type providersNamed interface {
	providerIDs(ctx context.Context, box sandbox.Sandbox, names []string) (map[string]string, error)
	providerHomes(ctx context.Context, box sandbox.Sandbox, ids []string) (map[string]string, error)
}

// ProviderIDs is [sandbox.ProviderNamer]: none known for a harness that cannot be asked.
func (r *Runner) ProviderIDs(ctx context.Context, box sandbox.Sandbox, names []string) (map[string]string, error) {
	box = homeFiles(box)
	if h, ok := r.harness.(providersNamed); ok {
		return h.providerIDs(ctx, box, names)
	}
	return nil, nil
}

// HarnessRelease is [sandbox.ProviderNamer]: "" for a harness whose release is not read.
func (r *Runner) HarnessRelease(ctx context.Context, box sandbox.Sandbox) (string, error) {
	box = homeFiles(box)
	carries, ok := r.harness.(carrier)
	if !ok {
		return "", nil
	}
	release, silent, err := r.boxRelease(ctx, box, carries)
	if err == nil && release == "" {
		err = errors.New("executor: " + cmp.Or(silent, "the box's "+r.harness.Name()+" named no release"))
	}
	return release, err
}

// ProviderHomes is [sandbox.ProviderNamer]: none known for a harness that cannot be asked.
func (r *Runner) ProviderHomes(ctx context.Context, box sandbox.Sandbox, ids []string) (map[string]string, error) {
	box = homeFiles(box)
	if h, ok := r.harness.(providersNamed); ok {
		return h.providerHomes(ctx, box, ids)
	}
	return nil, nil
}

// providerIDs answers by Hermes's own table of names, its plugins' too.
func (Hermes) providerIDs(ctx context.Context, box sandbox.Sandbox, names []string) (map[string]string, error) {
	return askProviders(ctx, box, "", names)
}

// providerHomes answers by Hermes's own table of addresses. THE SCRIPT READS IT IN A HOME
// AND AN ENVIRONMENT THAT HOLD NOTHING: a settings file, a variable or a plugin of the
// box's could name another, and the files this answer judges are the box's.
func (Hermes) providerHomes(ctx context.Context, box sandbox.Sandbox, ids []string) (map[string]string, error) {
	return askProviders(ctx, box, " addresses", ids)
}

// askProviders runs the script on names, in the box before its job starts and in the home
// its run will have ([hermesInRunHome]). It reads no credential and calls nobody, and has
// as long as the read of the release, since it may be the first start there.
func askProviders(ctx context.Context, box sandbox.Sandbox, what string, names []string) (map[string]string, error) {
	asked, err := json.Marshal(names)
	if err != nil {
		return nil, fmt.Errorf("executor: asking Hermes Agent for its providers: %w", err)
	}
	paths := PathsFor(box)
	if err = box.WriteFile(ctx, paths.HermesProviders(), harnessprofile.ProviderNamesScript); err != nil {
		return nil, fmt.Errorf("executor: %w: writing what asks Hermes Agent for its providers: %w", sandbox.ErrUnheard, err)
	}
	q := shellword.Quote
	wait := Hermes{}.releaseWait()
	res, err := box.Exec(ctx, sandbox.BoundedInBox(shellword.Login("PATH="+q(paths.BinDir())+`:"$PATH"; export PATH`+"\n"+
		hermesInRunHome(paths)+"hermes --run-module cProfile -o /dev/null "+q(paths.HermesProviders())+" "+q(string(asked))+what+
		" < /dev/null"), wait), sandbox.ExecOptions{TimeoutSec: wait.Seconds()})
	if err = heard(ctx, box, paths, res, err); err != nil {
		return nil, fmt.Errorf("executor: asking Hermes Agent for its providers: %w", err)
	}
	said, ok := strings.CutPrefix(hermesCarryAnswer(res), "crewlet-providers ")
	var known map[string]string
	if !ok || json.Unmarshal([]byte(said), &known) != nil {
		return nil, fmt.Errorf("executor: %w: %s", errProvidersAnswer, firstLine(res.Stderr, transcriptDetailLimit))
	}
	return known, nil
}
