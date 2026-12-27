package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strings"
)

// errNotRenewed is a launch that ended as it read its box's credentials anew:
// nothing the box did.
var errNotRenewed = errors.New("sandbox: what the run's box is given could not be read anew")

// notHanded reports whether err is of what a launch hands its box, not read anew or not
// recorded: no box is at fault for it, so none is counted as tried.
func notHanded(err error) bool {
	return errors.Is(err, errNotRenewed) || errors.Is(err, errUnrecorded)
}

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
		err = r.handed.add(ctx, handedSecrets(got, nil, nil))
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
// one not written is the poll's to write ([CoordinatorOptions.Refresh]), but
// where its exec was never opened: the job's start would only ask in vain again.
func (r *givenRenewal) forJob(ctx context.Context, box Sandbox) error {
	if err := r.again(ctx); err != nil {
		return err
	}
	if r.ran == nil {
		return nil
	}
	// was is every file the setup wrote, and is what each would hold by now.
	was, is := setupFiles(r.ran), setupFiles(r.given.Setup)
	paths := maps.Clone(was)
	maps.Copy(paths, is)
	for _, p := range slices.Sorted(maps.Keys(paths)) {
		if was[p] == is[p] {
			continue
		}
		if is[p] == "" {
			if err := emptyCredential(ctx, box, p); err != nil {
				return err
			}
			continue
		}
		if err := ReplaceCredentialFile(ctx, box, p, []byte(is[p])); errors.Is(err, errKubeUnopened) {
			return fmt.Errorf("%w: writing %s: %w", errNotRenewed, p, err)
		} else if err != nil {
			log.WarnContext(ctx, "sandbox_launch_file_not_renewed", "sandbox_id", box.ID(), "file", p,
				"error", err.Error(), "detail", "the job starts with the file as its setup wrote it")
		}
	}
	return nil
}

// emptyWithdrawn empties, in the turn's own box, each file an earlier job was handed an
// issued credential in ([HandedFiles]) and this launch has none for: taken away,
// or its agent, its integration or its step gone since ([Given.IssuedFiles]). The box
// runs no setup, and its poll leaves alone a file it has no token for. ONLY OF WHAT IT
// WAS HANDED THERE: anything else is somebody's own, a person's home linked into the box
// among them. A RECORD THAT WAS LOST ([HandedFiles.Whole]) may not tell: a file of a
// clear no is emptied all the same, and one of what is gone since stays. One that cannot
// be emptied is [errNotEmptied], and the job must not start. One whose read was never
// opened is not written either: that exec would wait as long in vain.
func (c *Coordinator) emptyWithdrawn(ctx context.Context, box Sandbox, req LaunchRequest, prior PriorBox) error {
	files := req.handed.set.Files.with(prior.HandedFiles)
	kept, refused, paths := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for p, keeps := range req.given.IssuedFiles {
		p = homeRel(p)
		kept[p], refused[p], paths[p] = keeps, !keeps, true
	}
	for p := range files.Digests {
		paths[p] = true
	}
	for _, p := range slices.Sorted(maps.Keys(paths)) {
		if kept[p] {
			continue
		}
		held, err := ReadHomeFile(ctx, box, p)
		if errors.Is(err, errKubeUnopened) {
			return fmt.Errorf("%w: emptying %s: %w", errNotEmptied, p, err)
		}
		content := strings.TrimSpace(string(held))
		ours := err != nil || files.names(p, content) || refused[p] && !prior.HandedFiles.Whole
		if errors.Is(err, fs.ErrNotExist) || err == nil && content == "" || !ours {
			continue
		}
		if err = emptyCredential(ctx, box, p); err != nil {
			return err
		}
	}
	return nil
}

// errNotEmptied is a file that keeps a credential the seat no longer has: no job may
// start in its box, so the box is given up where it refused ([launchOpening.unfit]).
var errNotEmptied = errors.New("sandbox: a credential the seat no longer has stays in its file")

// emptyCredential empties p, whose credential the seat no longer has.
func emptyCredential(ctx context.Context, box Sandbox, p string) error {
	if err := ReplaceCredentialFile(ctx, box, p, []byte{}); err != nil {
		return fmt.Errorf("%w: emptying %s: %w", errNotEmptied, p, err)
	}
	return nil
}

// homeRel is p, a file as a setup step names it, relative to the box's home.
func homeRel(p string) string { return path.Clean(strings.TrimPrefix(p, "~/")) }

// setupFiles is each file steps write to what it holds once all have run.
func setupFiles(steps []SetupStep) map[string]string {
	files := map[string]string{}
	for _, step := range steps {
		for p, content := range step.Files {
			files[homeRel(p)] = content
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
