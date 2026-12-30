package executor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// memoryFacts is what a launch reads of its box to place a row's placed
// scopes ([memoryScope.Place]): the box's paths and the realpath of the
// harness's start directory, and, for a row that reads them
// ([memoryStore.Reads]), the checkout above it, the harness's release, the
// run's environment as the harness sees it and each settings source's file.
type memoryFacts struct {
	Paths    Paths
	Realpath string

	// GitRoot is the nearest directory at or above Realpath holding a `.git`,
	// "" where none does.
	GitRoot string

	// Release is the harness's bare release, "" where it printed none.
	Release string

	// Prerelease is the release a pre-release it printed builds toward, its
	// MAJOR.MINOR.PATCH (0.30.9 of 0.30.9-nightly.20261220.15911151), ""
	// where it printed none ([prereleaseOf]).
	Prerelease string

	// Env is each variable the row reads that the run's environment sets,
	// as its pins and the box's login shell leave it, before any settings
	// source's own.
	Env map[string]string

	// Settings is each settings file the row reads that the box holds, by its
	// path, as read: at most [executorkeep.HarnessFileMaxBytes] of it.
	Settings map[string][]byte
}

// memoryReads is what a row's launch reads beside the realpath of the
// harness's start directory to place its scopes.
type memoryReads struct {
	// Version is the command printing the harness's release.
	Version string

	// Env are the variables read, as the run's environment sets them.
	Env []string

	// Settings are the settings files read, by a launch alone: they are staged in
	// the box for their read ([Paths.memorySettingsRead]), where nothing else runs yet.
	Settings func(p Paths) []memorySettingsFile
}

// memorySettingsFile is a settings file a launch reads: a path, under the
// start directory's realpath where InStart; a glob over one directory's names
// where Path's last name holds a `*`.
type memorySettingsFile struct {
	Path    string
	InStart bool
}

// memoryFactsWait bounds the read of a launch's facts: a login shell, the
// harness's `--version` and a few small files ([harnessVersionWait] and room
// for the rest).
const memoryFactsWait = harnessVersionWait + 10*time.Second

// memorySettingsRead is where the settings files a launch reads are staged for
// that read. STAGED, NOT PRINTED: a command's output holds less than one of them
// may, and what it drops would take the facts beside it.
func (p Paths) memorySettingsRead() string { return p.WorkDir() + "/harness-memory-settings" }

// memorySettingsEnd ends them: a file read without it is gone or was cut short,
// never one that says the harness has no settings. No path begins so.
const memorySettingsEnd = "."

// errFactsUnread is a box that answered a read of its facts with a failure, or
// not in time, rather than one that could not be asked.
var errFactsUnread = errors.New("the box answered no facts")

// readMemoryFacts reads what row places its scopes by, in box: under the
// run's own environment where the row reads more than the realpath (env, the
// launch's, the box's login shell, then switches, the harness's launch's own
// [harnessSwitches], over them), as the run's harness starts.
func readMemoryFacts(ctx context.Context, box sandbox.Sandbox, paths Paths, row memoryStore,
	env map[string]string, switches string) (memoryFacts, error) {
	dir := path.Join(paths.Home, sandbox.WorkspaceSubdir)
	if row.StartsIn != nil {
		dir = row.StartsIn(paths)
	}
	if row.Reads == nil {
		realpath, err := boxRealpath(ctx, box, dir, "the harness's working directory")
		return memoryFacts{Paths: paths, Realpath: realpath}, err
	}
	opts := sandbox.ExecOptions{Env: env, TimeoutSec: memoryFactsWait.Seconds()}
	res, err := box.Exec(ctx, shellword.Login(memoryFactsCommand(paths, dir, *row.Reads, switches)), opts)
	said, ready := shellword.LoginSaid(res.Stdout)
	switch {
	case err != nil:
	case !ready:
		err = fmt.Errorf("%w: %s", errFactsUnread, loginShellEnded(ctx, box, paths, res, opts))
	case res.ExitCode != 0:
		err = fmt.Errorf("%w: exit %d: %s", errFactsUnread, res.ExitCode, firstLine(res.Stderr, transcriptDetailLimit))
	}
	if err != nil {
		return memoryFacts{}, fmt.Errorf("executor: reading where the harness keeps its memory: %w", err)
	}
	f, err := parseMemoryFacts(paths, said)
	if err != nil || row.Reads.Settings == nil {
		return f, err
	}
	staged, err := box.ReadFile(ctx, paths.memorySettingsRead())
	if err == nil {
		f.Settings, err = parseMemorySettings(staged)
	}
	if err != nil {
		return memoryFacts{}, fmt.Errorf("executor: reading the harness's settings files for where it keeps its memory: %w", err)
	}
	return f, nil
}

// memoryFactsCommand prints a launch's facts, each record a letter, its
// words and a NUL: `R` the realpath, `G` the checkout above it, `V` the
// version's first line, and `E` a set variable's name, `=` and value. It stages
// the settings files ([Paths.memorySettingsRead]), each its path, a NUL, its bytes
// and a NUL (one of its own is dropped, which no file the harness reads holds),
// and then [memorySettingsEnd].
func memoryFactsCommand(paths Paths, dir string, reads memoryReads, switches string) string {
	q := shellword.Quote
	var b strings.Builder
	b.WriteString(`PATH=` + q(paths.BinDir()) + `:"$PATH"; export PATH; ` + switches + `
mkdir -p -- ` + q(dir) + ` && cd -- ` + q(dir) + ` || exit 1
mr=$(pwd -P) || exit 1; printf 'R%s\0' "$mr"
` + dirUp + `mg=$mr; while :; do [ ! -e "$mg/.git" ] || { printf 'G%s\0' "$mg"; break; }; [ "$mg" != / ] || break; dirup "$mg"; mg=$dru; done
printf 'V%s\0' "$(` + reads.Version + ` < /dev/null 2> /dev/null | head -n 1)"
`)
	for _, name := range reads.Env {
		b.WriteString(`[ -z "${` + name + `+set}" ] || printf 'E%s=%s\0' ` + name + ` "$` + name + `"` + "\n")
	}
	if reads.Settings == nil {
		return b.String()
	}
	staged := paths.memorySettingsRead()
	b.WriteString("(" + clearLaunchFiles(paths.WorkDir(), staged) + ") && mkdir -p -- " + q(path.Dir(staged)) + ` || exit 1
mf() { [ -f "$1" ] && [ -r "$1" ] || return 0; printf '%s\0' "$1"; head -c ` +
		strconv.Itoa(executorkeep.HarnessFileMaxBytes) + ` -- "$1" | tr -d '\000'; printf '\0'; }
{ for mfp in`)
	for _, f := range reads.Settings(paths) {
		dir, name := path.Split(f.Path)
		at := q(dir)
		if f.InStart {
			at = `"$mr"/` + q(dir)
		}
		// A GLOB'S NAME STAYS UNQUOTED for the shell to expand; one
		// matching nothing names itself, which is no file.
		if strings.Contains(name, "*") {
			at += name
		} else {
			at += q(name)
		}
		b.WriteString(" " + at)
	}
	b.WriteString(`; do mf "$mfp"; done; printf %s ` + q(memorySettingsEnd) + `; } > ` + q(staged) + " || exit 1\n")
	return b.String()
}

// parseMemoryFacts reads [memoryFactsCommand]'s output: each record ends with a
// NUL, so what follows the last is none, as a profile's EXIT trap prints it.
func parseMemoryFacts(paths Paths, out string) (memoryFacts, error) {
	f := memoryFacts{Paths: paths, Env: map[string]string{}, Settings: map[string][]byte{}}
	words := strings.Split(out, "\x00")
	for _, w := range words[:len(words)-1] {
		if w == "" {
			continue
		}
		switch at := w[1:]; w[0] {
		case 'R':
			f.Realpath = at
		case 'G':
			f.GitRoot = at
		case 'V':
			f.Release, f.Prerelease = releaseOf(at), prereleaseOf(at)
		case 'E':
			if name, value, ok := strings.Cut(at, "="); ok {
				f.Env[name] = value
			}
		}
	}
	if !strings.HasPrefix(f.Realpath, "/") {
		return memoryFacts{}, fmt.Errorf("executor: the harness's working directory resolved to %q, no absolute path",
			f.Realpath)
	}
	return f, nil
}

// parseMemorySettings reads what [memoryFactsCommand] staged: each settings file, by its path.
func parseMemorySettings(staged []byte) (map[string][]byte, error) {
	files := map[string][]byte{}
	for rest := staged; string(rest) != memorySettingsEnd; {
		name, after, _ := bytes.Cut(rest, []byte{0})
		content, next, whole := bytes.Cut(after, []byte{0})
		if !whole {
			return nil, errors.New("the box's copy of them is gone or cut short")
		}
		files[string(name)], rest = content, next
	}
	return files, nil
}

// prereleaseOf is the MAJOR.MINOR.PATCH of the pre-release a harness's
// `--version` printed, read as [releaseOf] reads a release, the word cut at
// its first hyphen; "" where the word is a bare release or no pre-release.
func prereleaseOf(printed string) string {
	for _, word := range strings.Fields(printed) {
		word = strings.TrimSuffix(strings.TrimPrefix(word, "v"), ".")
		if word == "" || word[0] < '0' || word[0] > '9' {
			continue
		}
		if base, _, cut := strings.Cut(word, "-"); cut {
			return releaseOf(base)
		}
		return ""
	}
	return ""
}

// memoryPlaces is where row's placed scopes lie in a box whose launch read
// facts, by each scope's Dir, and why each the launch places nowhere is left
// out ([memoryStore.settle]).
func (row memoryStore) memoryPlaces(f memoryFacts) (map[string]string, map[string]executorkeep.LeftOutReason) {
	places, left := map[string]string{}, map[string]executorkeep.LeftOutReason{}
	for _, s := range row.Scopes {
		if !s.placed() {
			continue
		}
		at := s.place(f)
		if at.Left != "" {
			left[s.Dir] = at.Left
			continue
		}
		places[s.Dir] = at.Dir
	}
	row.settle(places, left)
	return places, left
}

// recordedPlaces is what of a launch record's places and reasons applies:
// each place its scope may lie in, apart from every other scope's directory,
// and each reason a placed scope's that the record names no place for. The
// record is the box's to rewrite, so a place is held to what a launch's own
// is; a reason this build does not know is [executorkeep.LeftUnkeyed].
func (row memoryStore) recordedPlaces(recorded map[string]string,
	reasons map[string]executorkeep.LeftOutReason) (map[string]string, map[string]executorkeep.LeftOutReason) {
	places, left := map[string]string{}, map[string]executorkeep.LeftOutReason{}
	for _, s := range row.Scopes {
		if !s.placed() {
			continue
		}
		if d, ok := recorded[s.Dir]; ok {
			places[s.Dir] = d
			continue
		}
		left[s.Dir] = executorkeep.LeftUnkeyed
		if why := reasons[s.Dir]; why.Valid() {
			left[s.Dir] = why
		}
	}
	row.settle(places, left)
	return places, left
}

// settle moves into left each place in places its scope may not lie in
// ([memoryScope.refuses]), and each that holds or lies in another scope's
// directory (executorkeep.LeftHoldsHarnessFiles): two scopes over one file
// would restore and take it twice. An unplaced scope's directory is fixed,
// so the placed one gives way; of two placed ones, the later in the row. A folder
// around others goes around each wherever it lies.
func (row memoryStore) settle(places map[string]string, left map[string]executorkeep.LeftOutReason) {
	var taken []string
	for _, s := range row.Scopes {
		if !s.placed() && !s.Around {
			taken = append(taken, s.at())
		}
	}
	for _, s := range row.Scopes {
		d, ok := places[s.Dir]
		if !ok {
			continue
		}
		why := s.refuses(d)
		if why == "" && slices.ContainsFunc(taken, func(t string) bool { return within(d, t) || within(t, d) }) {
			why = executorkeep.LeftHoldsHarnessFiles
		}
		if why != "" {
			delete(places, s.Dir)
			left[s.Dir] = why
			continue
		}
		taken = append(taken, d)
	}
}

// homeRelative is abs, an absolute path, as a path under root, and false for
// one outside it or root itself.
func homeRelative(root, abs string) (string, bool) {
	rel, ok := strings.CutPrefix(abs, root+"/")
	return rel, ok && rel != ""
}

// settingsEnv is the `env` block of each of sources in turn over env, a later
// one's value winning, as the harness assigns them after it starts; a source
// that does not read, or a value that is no string, sets nothing.
func settingsEnv(env map[string]string, sources ...[]byte) map[string]string {
	out := maps.Clone(env)
	for _, raw := range sources {
		var s struct {
			Env map[string]json.RawMessage `json:"env"`
		}
		if raw == nil || json.Unmarshal(raw, &s) != nil {
			continue
		}
		for name, v := range s.Env {
			var value string
			if json.Unmarshal(v, &value) == nil {
				out[name] = value
			}
		}
	}
	return out
}
