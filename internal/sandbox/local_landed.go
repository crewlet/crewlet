package sandbox

import (
	"bytes"
	"context"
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
// operator's (run_args), which outlasts the box. Its path, never its value, is
// recorded in the box's records on the engine host, out of the run's reach,
// before the write; the keep and the box's end empty what the record names, and
// clear the stage a write cut short left beside it. A kubernetes box's go with
// its pod, and a direct box's are the person's own files, left as written.

// landedRecord is that record, a JSON list of paths in the container.
const landedRecord = "landed.json"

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
func (b *containerBox) recordLanding(at string, content []byte, credential bool) (func(), error) {
	if !credential && !slices.ContainsFunc(b.secrets, func(v string) bool {
		return len(v) >= landedMinValue && bytes.Contains(content, []byte(v))
	}) {
		return nil, nil
	}
	landings.Lock()
	defer landings.Unlock()
	paths, err := landedIn(b.layout)
	if err == nil && slices.Contains(paths, at) {
		return nil, nil
	}
	if err == nil {
		err = recordLanded(b.layout, append(paths, at))
	}
	if err != nil {
		return nil, fmt.Errorf("sandbox: recording that a credential lands at %s in box %s, before it does: %w", at,
			b.layout.id, err)
	}
	return func() {
		landings.Lock()
		defer landings.Unlock()
		paths, err := landedIn(b.layout)
		if err == nil {
			err = recordLanded(b.layout, slices.DeleteFunc(paths, func(p string) bool { return p == at }))
		}
		if err != nil {
			localLog.Warn("local_sandbox_landing_not_dropped", "sandbox_id", b.layout.id, "path", at, "error",
				err.Error(), "detail", "the file is emptied as the box is kept or ends, though nothing was written to it")
		}
	}, nil
}

// landedIn is the paths l's record names, none where it has none.
func landedIn(l boxLayout) ([]string, error) {
	raw, err := readRecord(l, landedRecord)
	if absent(err) {
		return nil, nil
	}
	var paths []string
	if err == nil {
		err = json.Unmarshal(raw, &paths)
	}
	return paths, err
}

func recordLanded(l boxLayout, paths []string) error {
	if len(paths) == 0 {
		return removeRecord(l, landedRecord)
	}
	raw, err := json.Marshal(paths)
	if err != nil {
		return err
	}
	return writeRecord(l, landedRecord, raw)
}

// landedElsewhere is the paths every other box of this node records: one a
// mounted file may be shared with, whose run reads it still. A record that does
// not read counts for nothing, as its box's own end says.
func (b *containerBox) landedElsewhere() []string {
	boxes := filepath.Dir(b.layout.root)
	entries, err := os.ReadDir(boxes)
	if err != nil {
		return nil
	}
	var all []string
	for _, e := range entries {
		if e.Name() == filepath.Base(b.layout.root) || !e.IsDir() {
			continue
		}
		paths, err := landedIn(boxLayout{root: filepath.Join(boxes, e.Name()), id: e.Name()})
		if err == nil {
			all = append(all, paths...)
		}
	}
	return all
}

// landedShared marks a path another box records too for [landedEmptyScript].
const landedShared = "+"

// landedEmptyScript empties each file its arguments name after one character,
// in place, so its owner and mode stay; one the run closed to writes is opened
// for it. One gone, or no regular file by now, holds nothing the engine wrote,
// and is gone only where the nearest directory left on its way can be searched:
// one nobody could look for fails. One marked [landedShared] is emptied only on
// the container's own layer (its filesystem is the root's), and left in a
// volume, where another box reads it. A file that fails is named, and the rest
// are emptied before the script fails.
const landedEmptyScript = `no() { printf '%s: %s\n' "$f" "$1" >&2; bad=1; }
for a; do
	f=${a#?}
	d=${f%/*}
	while [ -n "$d" ] && [ ! -d "$d" ]; do d=${d%/*}; done
	( cd -- "${d:-/}" ) 2> /dev/null || { no 'its directory cannot be searched'; continue; }
	if [ ! -f "$f" ] || [ -L "$f" ]; then continue; fi
	case $a in
	` + landedShared + `*) case $(df -P -- "$f" | tail -n 1) in *' /') ;; *) continue ;; esac ;;
	esac
	( : > "$f" ) 2> /dev/null && continue
	chmod u+w -- "$f" && ( : > "$f" ) && chmod u-w -- "$f" || no 'it could not be emptied'
done
[ -z "$bad" ]
`

// landedScript is the shell that clears the home's recorded stages
// ([homeClearScript]) and empties paths, those in elsewhere marked: a write
// killed before its rename left its whole value in its stage, beside the file,
// so the stage goes whoever else records the path. Its answer is
// [landedAnswer]'s to read.
func landedScript(home string, paths, elsewhere []string) string {
	args := make([]string, 0, len(paths))
	for _, p := range paths {
		mark := "="
		if slices.Contains(elsewhere, p) {
			mark = landedShared
		}
		args = append(args, shellword.Quote(mark+p))
	}
	at := path.Join(WorkDirName, homeRecordsDir)
	return "bad=\n(\n" + homeDirVar + "=" + shellword.Quote(home) + "\n" +
		homeRecordsVar + "=" + shellword.Quote(path.Join(home, at)) + "\n" +
		homeRecordsAt + "=" + shellword.Quote(at) + "\n" + homeClearScript +
		") || { echo 'a staged write was not cleared' >&2; bad=1; }\n" +
		"set -- " + strings.Join(args, " ") + "\n" + landedEmptyScript
}

// landedAnswer is why a [landedScript] left a credential, nil where it left
// none.
func landedAnswer(res ExecResult, err error) error {
	switch {
	case err != nil:
		return err
	case res.ExitCode != 0:
		return fmt.Errorf("exit %d: %s", res.ExitCode, strings.TrimSpace(res.Stderr))
	case !slices.Contains(strings.Split(res.Stdout, "\n"), homeCleared):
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
	paths, err := landedIn(b.layout)
	if err != nil {
		return fmt.Errorf("sandbox: reading where box %s's credentials landed beyond its home: %w", b.layout.id, err)
	}
	if len(paths) == 0 {
		return nil
	}
	err = landedAnswer(b.Exec(ctx, landedScript(b.Home(), paths, b.landedElsewhere()),
		ExecOptions{Cwd: DefaultHome, TimeoutSec: ControlTimeout.Seconds()}))
	if err != nil {
		return fmt.Errorf("sandbox: emptying the credential files of box %s beyond its home (%s): %w", b.layout.id,
			strings.Join(paths, ", "), err)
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
	paths, err := landedIn(b.layout)
	if err == nil && len(paths) > 0 {
		err = landedAnswer(b.inItsVolumes(ctx, landedScript(b.Home(), paths, b.landedElsewhere())))
		if err == nil {
			err = recordLanded(b.layout, nil)
		}
	}
	if err != nil {
		localLog.Warn("local_sandbox_landings_not_emptied", "sandbox_id", b.layout.id, "paths", paths, "error",
			err.Error(), "detail", "a credential file the box's setup or token refresh wrote through a link may "+
				"still hold its value in a volume run_args mounts, or a write of it cut short may, in a "+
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
