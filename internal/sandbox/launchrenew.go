package sandbox

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"
)

// errNotRenewed is a launch that ended as it read its box's credentials anew:
// nothing the box did.
var errNotRenewed = errors.New("sandbox: what the run's box is given could not be read anew")

// givenRenewal is what one launch's box is given as last read ([Given.Renew]):
// for its setup once the box runs, and for its job right before that starts,
// since a cell may take longer to start a box, and a setup to run, than an
// issued credential lasts. A nil one renews nothing.
type givenRenewal struct {
	read   func(context.Context) Given
	handed *launchHanded
	added  LaunchEnv

	// given is the last read, and env its environment with added over it.
	given Given
	env   map[string]string

	// ran is the setup this launch ran in the box, nil for none.
	ran []SetupStep
}

// renewalOf is the renewal of what req's box is given, read once and joined to
// added; nil where nothing of it is issued.
func renewalOf(req LaunchRequest, added LaunchEnv) *givenRenewal {
	if req.given.Renew == nil {
		return nil
	}
	return &givenRenewal{read: req.given.Renew, handed: req.handed, added: added, given: req.given, env: req.Spec.Env}
}

// again reads what the box is given anew. EVERY VALUE IS ON THE BOX'S RECORD
// BEFORE IT IS ANSWERED, and so before any of it is in the box; on an error
// none of it may be written there.
func (r *givenRenewal) again(ctx context.Context) error {
	got := r.read(ctx)
	env, err := r.added.over(got.Env)
	if err == nil {
		err = r.handed.add(ctx, handedSecrets(LaunchRequest{given: got}, nil))
	}
	if err != nil {
		return fmt.Errorf("%w: %w", errNotRenewed, err)
	}
	r.given, r.env = got, env
	return nil
}

// forSetup is [Spec.Renewing]: the whole setup and its environment, read anew.
func (r *givenRenewal) forSetup(ctx context.Context) ([]SetupStep, map[string]string, error) {
	if err := r.again(ctx); err != nil {
		return nil, nil, err
	}
	r.ran = r.given.Setup
	return r.given.Setup, r.env, nil
}

// forJob reads everything anew right before the job starts, and brings the
// files this launch's setup wrote in box up to it: a file whose credential was
// renewed holds the new one, and one whose credential the seat no longer has is
// EMPTIED, which reads as none. That last failing ends the launch; a renewed
// one not written is the poll's to write ([CoordinatorOptions.Refresh]).
func (r *givenRenewal) forJob(ctx context.Context, box Sandbox) error {
	if err := r.again(ctx); err != nil {
		return err
	}
	if r.ran == nil {
		return nil
	}
	was, is := setupFiles(r.ran), setupFiles(r.given.Setup)
	paths := maps.Clone(was)
	maps.Copy(paths, is)
	for _, p := range slices.Sorted(maps.Keys(paths)) {
		if was[p] == is[p] {
			continue
		}
		err := ReplaceCredentialFile(ctx, box, p, []byte(is[p]))
		switch {
		case err != nil && is[p] == "":
			return fmt.Errorf("sandbox: emptying %s, whose credential the seat no longer has: %w", p, err)
		case err != nil:
			log.WarnContext(ctx, "sandbox_launch_file_not_renewed", "sandbox_id", box.ID(), "file", p,
				"error", err.Error(), "detail", "the job starts with the file as its setup wrote it")
		}
	}
	return nil
}

// setupFiles is each file steps write to what it holds once all have run.
func setupFiles(steps []SetupStep) map[string]string {
	files := map[string]string{}
	for _, step := range steps {
		for p, content := range step.Files {
			files[path.Clean(strings.TrimPrefix(p, "~/"))] = content
		}
	}
	return files
}

// over is a launch's environment: run, and what the launch adds to it, which
// wins, written over run where that is not the one it was made over ([LaunchEnv.Over]).
func (a LaunchEnv) over(run map[string]string) (map[string]string, error) {
	added := a.Env
	if a.Over != nil {
		var err error
		if added, err = a.Over(run); err != nil {
			return nil, err
		}
	}
	out := make(map[string]string, len(run)+len(added))
	maps.Copy(out, run)
	maps.Copy(out, added)
	return out, nil
}

// issuedNames is each variable of env whose value holds one of values, alone or
// among other text.
func issuedNames(env map[string]string, values []string) []string {
	var names []string
	for _, name := range slices.Sorted(maps.Keys(env)) {
		if slices.ContainsFunc(values, func(v string) bool { return v != "" && strings.Contains(env[name], v) }) {
			names = append(names, name)
		}
	}
	return names
}

// boxEnv is the environment the box itself is made with: Env less [Spec.Issued].
//
// A cell lays a command's environment OVER its box's, so a credential the box
// kept would come back wherever a later read of the launch left it out, and
// outlast its own life there. Each setup command and the job are handed theirs.
// GIT'S COUNTED ENTRIES GO TOGETHER: with one gone and the count left, git
// refuses every command run on the box's environment alone ([GitEntriesCut]).
func (s Spec) boxEnv() map[string]string {
	if len(s.Issued) == 0 {
		return s.Env
	}
	kept := func(name string) bool { return !slices.Contains(s.Issued, name) }
	cut := GitEntriesCut(s.Env, kept)
	out := make(map[string]string, len(s.Env))
	for name, value := range s.Env {
		counted := name == GitConfigCountVar || strings.HasPrefix(name, gitConfigKey) ||
			strings.HasPrefix(name, gitConfigValue)
		if kept(name) && (!cut || !counted) {
			out[name] = value
		}
	}
	return out
}

// handedNow answers what the run of the box has been handed so far.
func (s Spec) handedNow() func() []string {
	if s.Handed != nil {
		return s.Handed
	}
	return func() []string { return s.Secrets }
}
