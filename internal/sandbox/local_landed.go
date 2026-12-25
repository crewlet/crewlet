package sandbox

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/crewlet/crewlet/internal/shellword"
)

// A CREDENTIAL FILE KEPT AS A LINK MAY LAND BEYOND A CONTAINER'S HOME, where
// neither the keep's scan of the home nor the box's deletion takes it: in the
// container's writable layer, which a kept box keeps, or in a volume of the
// operator's (run_args), which outlasts the box. Its path and the digest of
// what is written, never its value, are recorded in the box's records on the
// engine host, out of the run's reach, before the write. The keep and the box's
// end empty what the record names, in a volume only where it still is what the
// engine wrote, and clear the stage a write cut short left beside it. A
// kubernetes box's go with its pod, and a direct box's are the person's own
// files, left as written.

// landedRecord is that record, a JSON list of [landing] values.
const landedRecord = "landed.json"

// landing is one file beyond a container's home the engine writes a credential
// to: Path in the container, and in Sums the SHA-256 of each content it was
// about to be given, in hex. Written is set once such a write returned: until
// then the file there may be the person's own. Beside is set where another box
// that recorded Path, and is done with it, had written it.
type landing struct {
	Path    string   `json:"path"`
	Sums    []string `json:"sums"`
	Written bool     `json:"written,omitempty"`
	Beside  bool     `json:"beside,omitempty"`
}

// landedMinValue is the shortest value a file is known for a credential by, the
// home cache's own bound ([homecache.Scrub]): a shorter one is found in any
// file.
const landedMinValue = 8

// landings holds this node's records of landings one reader or writer at a
// time, over what each does with them: of two boxes ending together with one
// mounted file between them, the second finds itself the last.
var landings sync.Mutex

// recordLanding implements [landingBox]: a file holding no value the box's run
// was handed is no credential unless the caller says so.
func (b *containerBox) recordLanding(at string, content []byte, credential bool) (func(error), error) {
	if !credential {
		var handed []string
		if b.secrets != nil {
			handed = b.secrets()
		}
		if !slices.ContainsFunc(handed, func(v string) bool {
			return len(v) >= landedMinValue && bytes.Contains(content, []byte(v))
		}) {
			return nil, nil
		}
	}
	digest := sha256.Sum256(content)
	sum := hex.EncodeToString(digest[:])
	known := false
	if err := relandAt(b.layout, at, func(l *landing) {
		if known = slices.Contains(l.Sums, sum); !known {
			l.Sums = append(l.Sums, sum)
		}
	}); err != nil {
		return nil, fmt.Errorf("sandbox: recording that a credential lands at %s in box %s, before it does: %w", at,
			b.layout.id, err)
	}
	return func(wrote error) {
		if wrote != nil && (known || !linkRefused(wrote)) {
			// IT MAY HAVE LANDED, or an earlier write of the same content did.
			return
		}
		if err := relandAt(b.layout, at, func(l *landing) {
			if wrote == nil {
				l.Written = true
				return
			}
			l.Sums = slices.DeleteFunc(l.Sums, func(s string) bool { return s == sum })
		}); err != nil {
			localLog.Warn("local_sandbox_landing_not_settled", "sandbox_id", b.layout.id, "path", at, "error",
				err.Error(), "detail", "the box's record does not say whether a credential was written there, so "+
					"its end does not log a file it leaves there for holding something else")
		}
	}, nil
}

// relandAt makes l's record name path at as change has it, and not at all where
// change leaves it no digest.
func relandAt(l boxLayout, at string, change func(*landing)) error {
	landings.Lock()
	defer landings.Unlock()
	landed, err := landedIn(l)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(landed, func(in landing) bool { return in.Path == at })
	if i < 0 {
		i, landed = len(landed), append(landed, landing{Path: at})
	}
	change(&landed[i])
	if len(landed[i].Sums) == 0 {
		landed = slices.Delete(landed, i, i+1)
	}
	return recordLanded(l, landed)
}

// landedIn is what l's record names, nothing where it has none.
func landedIn(l boxLayout) ([]landing, error) {
	raw, err := readRecord(l, landedRecord)
	if absent(err) {
		return nil, nil
	}
	var landed []landing
	if err == nil {
		err = json.Unmarshal(raw, &landed)
	}
	return landed, err
}

func recordLanded(l boxLayout, landed []landing) error {
	if len(landed) == 0 {
		return removeRecord(l, landedRecord)
	}
	raw, err := json.Marshal(landed)
	if err != nil {
		return err
	}
	return writeRecord(l, landedRecord, raw)
}

// landedPaths is the paths landed names.
func landedPaths(landed []landing) []string {
	paths := make([]string, 0, len(landed))
	for _, l := range landed {
		paths = append(paths, l.Path)
	}
	return paths
}

// leaveLanded is which of landed other boxes of this node record too: a mounted
// file they may share, whose runs read it still. Each of those is handed the
// digests this box, which is done with the file, knows it by, so the last of
// them knows the file whichever wrote it last. A record that does not read
// counts for nothing, as its box's own end says.
func (b *containerBox) leaveLanded(landed []landing) ([]string, error) {
	boxes := filepath.Dir(b.layout.root)
	entries, err := os.ReadDir(boxes)
	if err != nil {
		return nil, err
	}
	var shared []string
	for _, e := range entries {
		if e.Name() == filepath.Base(b.layout.root) || !e.IsDir() {
			continue
		}
		other := boxLayout{root: filepath.Join(boxes, e.Name()), id: e.Name()}
		theirs, err := landedIn(other)
		if err != nil {
			continue
		}
		handed := false
		for _, l := range landed {
			i := slices.IndexFunc(theirs, func(t landing) bool { return t.Path == l.Path })
			if i < 0 {
				continue
			}
			handed, shared = true, append(shared, l.Path)
			theirs[i].Beside = theirs[i].Beside || l.Written || l.Beside
			for _, sum := range l.Sums {
				if !slices.Contains(theirs[i].Sums, sum) {
					theirs[i].Sums = append(theirs[i].Sums, sum)
				}
			}
		}
		if !handed {
			continue
		}
		if err = recordLanded(other, theirs); err != nil {
			return nil, fmt.Errorf("handing box %s the files it shares: %w", other.id, err)
		}
	}
	return shared, nil
}

// The marks of a path for [landedEmptyScript]: one another box records too, and
// one a write of the engine's landed in ([landing.Written]).
const (
	landedShared  = "s"
	landedWritten = "w"
)

// landedLeft begins the line on which [landedEmptyScript] names a file it left
// for holding something else.
const landedLeft = "crewlet-landed-left:"

// landedEmptyScript empties each file its arguments name as MARKS:DIGESTS:PATH,
// in place, so its owner and mode stay, one the run closed being opened for it.
// IN THE CONTAINER'S OWN LAYER (its filesystem is the root's) one the engine
// wrote goes whatever it holds by now: nobody outside the box has a file there.
// Any other goes where it holds one of the digests and is else left, answered
// ([landedLeft]) but in that layer; in a volume, one another box records is that
// box's. One gone, or no regular file by now, holds nothing the engine wrote,
// and is gone only where the nearest directory left can be searched. WHAT CANNOT
// BE TOLD FAILS (its directory, digest or filesystem), or a credential would
// stay unsaid: it is named, and the script fails once the rest were tried.
const landedEmptyScript = `no() { printf '%s: %s\n' "$f" "$1" >&2; bad=1; }
crs=
if command -v sha256sum > /dev/null 2>&1; then crs=sha256sum
elif command -v shasum > /dev/null 2>&1; then crs='shasum -a 256'; fi
for a; do
	f=${a#*:*:} k=${a#*:}
	k=${k%%:*}
	d=${f%/*}
	while [ -n "$d" ] && [ ! -d "$d" ]; do d=${d%/*}; done
	( cd -- "${d:-/}" ) 2> /dev/null || { no 'its directory cannot be searched'; continue; }
	if [ ! -f "$f" ] || [ -L "$f" ] || [ ! -s "$f" ]; then continue; fi
	at=$(df -P -- "$f" 2> /dev/null) || at=
	case $at in *' /') at=:own ;; *' /'*) at=:volume ;; *) at=:unknown ;; esac
	at=${a%%:*}$at
	case $at in
	` + landedShared + `*:volume) continue ;;
	` + landedShared + `*:unknown) no 'whether a volume holds it could not be told'; continue ;;
	*` + landedWritten + `:own) ;;
	*)
		[ -n "$crs" ] || { no 'neither sha256sum nor shasum is here to tell what it holds'; continue; }
		o=
		[ -r "$f" ] || { chmod u+r -- "$f" && o=u-r; }
		s=$($crs < "$f") || s=
		[ -z "$o" ] || chmod "$o" -- "$f"
		s=${s%% *}
		case $s in '' | *[!0-9a-f]*) no 'what it holds could not be told'; continue ;; esac
		case ,$k, in
		*",$s,"*) ;;
		*)
			case $at in
			*` + landedWritten + `:unknown) no 'whether a volume holds it could not be told' ;;
			*:own) ;;
			*) printf '%s\n' "` + landedLeft + `$f" ;;
			esac
			continue ;;
		esac ;;
	esac
	( : > "$f" ) 2> /dev/null && continue
	chmod u+w -- "$f" && ( : > "$f" ) && chmod u-w -- "$f" || no 'it could not be emptied'
done
[ -z "$bad" ]
`

// landedScript is the shell that clears the home's recorded stages
// ([homeClearScript]) and empties landed, those in shared marked: a write cut
// short left its whole value in its stage, beside the file, so the stage goes
// whoever else records the path. Its answer is [containerBox.landedAnswer]'s to
// read.
func landedScript(home string, landed []landing, shared []string) string {
	args := make([]string, 0, len(landed))
	for _, l := range landed {
		marks := ""
		if slices.Contains(shared, l.Path) {
			marks = landedShared
		}
		if l.Written {
			marks += landedWritten
		}
		args = append(args, shellword.Quote(marks+":"+strings.Join(l.Sums, ",")+":"+l.Path))
	}
	at := path.Join(WorkDirName, homeRecordsDir)
	return "bad=\n(\n" + homeDirVar + "=" + shellword.Quote(home) + "\n" +
		homeRecordsVar + "=" + shellword.Quote(path.Join(home, at)) + "\n" +
		homeRecordsAt + "=" + shellword.Quote(at) + "\n" + homeClearScript +
		") || { echo 'a staged write was not cleared' >&2; bad=1; }\n" +
		"set -- " + strings.Join(args, " ") + "\n" + landedEmptyScript
}

// landedAnswer is why a [landedScript] over landed left a credential, nil where
// it left none it knows of. A file it left in a volume for holding something
// else is logged where a write of the engine's had landed, this box's or
// another's: what is there now is somebody else's, and may hold the credential
// still.
func (b *containerBox) landedAnswer(landed []landing, res ExecResult, err error) error {
	if err != nil {
		return err
	}
	said := strings.Split(res.Stdout, "\n")
	for _, l := range landed {
		if (l.Written || l.Beside) && slices.Contains(said, landedLeft+l.Path) {
			localLog.Warn("local_sandbox_landing_left", "sandbox_id", b.layout.id, "path", l.Path, "detail",
				"the credential file the box's setup or token refresh wrote there through a link was changed "+
					"since, in a volume run_args mounts, so it was left as it is: if it still holds the credential, "+
					"remove that by hand")
		}
	}
	switch {
	case res.ExitCode != 0:
		return fmt.Errorf("exit %d: %s", res.ExitCode, strings.TrimSpace(res.Stderr))
	case !slices.Contains(said, homeCleared):
		return fmt.Errorf("~/%s, where the box records its staged writes, leads elsewhere, so none was cleared",
			path.Join(WorkDirName, homeRecordsDir))
	}
	return nil
}

// emptyLanded empties what the running container's record names, for its keep:
// an error is a box that may still hold a credential, which is not kept.
func (b *containerBox) emptyLanded(ctx context.Context) error {
	landings.Lock()
	defer landings.Unlock()
	landed, err := landedIn(b.layout)
	if err != nil {
		return fmt.Errorf("sandbox: reading where box %s's credentials landed beyond its home: %w", b.layout.id, err)
	}
	if len(landed) == 0 {
		return nil
	}
	shared, err := b.leaveLanded(landed)
	if err == nil {
		var res ExecResult
		res, err = b.Exec(ctx, landedScript(b.Home(), landed, shared),
			ExecOptions{Cwd: DefaultHome, TimeoutSec: ControlTimeout.Seconds()})
		err = b.landedAnswer(landed, res, err)
	}
	if err != nil {
		return fmt.Errorf("sandbox: emptying the credential files of box %s beyond its home (%s): %w", b.layout.id,
			strings.Join(landedPaths(landed), ", "), err)
	}
	return recordLanded(b.layout, nil)
}

// emptyMounted empties what an ending box's record names in the volumes its
// container mounts, by a container of its own over them: the box's may be
// paused or stopped, and running it again would run its job. What lies in the
// box's own layer goes with it, and what another box records is that one's to
// empty. One that cannot be emptied stays, said, and never keeps the box.
func (b *containerBox) emptyMounted(ctx context.Context) {
	landings.Lock()
	defer landings.Unlock()
	landed, err := landedIn(b.layout)
	if err == nil && len(landed) > 0 {
		var shared []string
		if shared, err = b.leaveLanded(landed); err == nil {
			var res ExecResult
			res, err = b.inItsVolumes(ctx, landedScript(b.Home(), landed, shared))
			err = b.landedAnswer(landed, res, err)
		}
		if err == nil {
			err = recordLanded(b.layout, nil)
		}
	}
	if err != nil {
		localLog.Warn("local_sandbox_landings_not_emptied", "sandbox_id", b.layout.id, "paths", landedPaths(landed),
			"error", err.Error(), "detail", "a credential file the box's setup or token refresh wrote through a "+
				"link may still hold its value in a volume run_args mounts, or a write of it cut short may, in a "+
				homeStagedPrefix+"* file beside it: empty the one and delete the other by hand")
	}
}

// inItsVolumes runs script as the box's user in a container of the box's image
// over its volumes, removed as it exits.
func (b *containerBox) inItsVolumes(ctx context.Context, script string) (ExecResult, error) {
	res, err := runHost(ctx, b.cli.command(0, "container", "inspect", "--format", "{{.Image}} {{.Config.User}}",
		b.container))
	if err != nil || res.ExitCode != 0 {
		return ExecResult{}, errors.Join(err, fmt.Errorf("reading its container (exit %d): %s", res.ExitCode,
			strings.TrimSpace(res.Stderr)))
	}
	image, user, _ := strings.Cut(strings.TrimSpace(res.Stdout), " ")
	args := []string{"run", "--rm", "--network", "none", "--volumes-from", b.container}
	if user != "" {
		args = append(args, "--user", user)
	}
	return runHost(ctx, b.cli.command(ControlTimeout, append(args, "--entrypoint", "/bin/sh", image, "-c",
		script)...))
}
