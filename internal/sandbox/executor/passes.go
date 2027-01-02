package executor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// finisher is a harness whose run's script says when its agent is done and only
// the harness's own passes run ([sandbox.PassRunner]). OPTIONAL: the job of one
// without it is WORKING until its harness exits.
type finisher interface {
	// passBound is the most its passes run from the marker: the harness's own
	// timeout for the longest of them, with a margin for its last answer.
	passBound() time.Duration
}

// Finishing is the marker the job's harness writes, whole, as its agent's turn
// ends with only its own passes left to run ([finishingMarker]). No file is a job
// still working, or one that runs no passes.
func (p Paths) Finishing() string { return p.WorkDir() + "/finishing" }

// PassesEnded is the box's record of how each of the job's passes ended
// ([sandbox.PassReport]), written whole once the last ends or is cut; no file
// is passes whose harness went before it said.
func (p Paths) PassesEnded() string { return p.WorkDir() + "/passes-ended" }

// passFiles is what a job's passes leave in its box, cleared before the next: an
// earlier job's marker would read as this one's FINISHING.
func (p Paths) passFiles() []string {
	return []string{p.Finishing(), p.Finishing() + ".next", p.PassesEnded(), p.PassesEnded() + ".next"}
}

// memoryPassBegan is the shell of a script whose harness has only its memory's pass
// left ([sandbox.PassMemory]), its turn gone well: [Paths.Finishing], bound the most
// that pass runs.
func memoryPassBegan(paths Paths, bound time.Duration) string {
	marker := shellword.Quote(paths.Finishing())
	mark, _ := json.Marshal(finishingMarker{V: markerVersion, Code: new(0), Passes: []sandbox.HarnessPass{sandbox.PassMemory},
		BoundS: waitSeconds(bound)}) // strings and ints cannot fail to encode
	return fmt.Sprintf(`printf '%%s\n' %s > %s.next && mv -f %s.next %s`, shellword.Quote(string(mark)), marker, marker, marker)
}

// memoryPassEnded is the shell that says how that pass ended, in [Paths.PassesEnded],
// outcome a shell word.
func memoryPassEnded(paths Paths, outcome string) string {
	ended := shellword.Quote(paths.PassesEnded())
	return fmt.Sprintf(`printf '{"v":%d,"passes":[{"pass":"%s","outcome":"%%s"}]}\n' %s > %s.next && mv -f %s.next %s`,
		passesEndedVersion, sandbox.PassMemory, outcome, ended, ended, ended)
}

// markerVersion is the marker's shape this build writes and reads; one of
// another shape is no marker to it ([sandbox.PassRunner.PassMark]).
const markerVersion = 1

// finishingMarker is [Paths.Finishing]'s one JSON line: the exit status the harness
// will end with, the passes running, and the bound the box holds them to, in
// whole seconds.
type finishingMarker struct {
	V      int                   `json:"v"`
	Code   *int                  `json:"code"`
	Passes []sandbox.HarnessPass `json:"passes"`
	BoundS int                   `json:"bound_s"`
}

// errFinishingMarker is a marker this build cannot read as one.
var errFinishingMarker = errors.New("executor: the box's finishing marker is not one this build reads")

// parseFinishingMarker reads a marker, capping its bound at ceiling: a box states
// less than its runner's bound, never more.
func parseFinishingMarker(raw []byte, ceiling time.Duration) (sandbox.PassMark, error) {
	var m finishingMarker
	dec := json.NewDecoder(bytes.NewReader(raw))
	if err := dec.Decode(&m); err != nil {
		return sandbox.PassMark{}, fmt.Errorf("%w: %w", errFinishingMarker, err)
	}
	switch {
	case m.V != markerVersion:
		return sandbox.PassMark{}, fmt.Errorf("%w: version %d", errFinishingMarker, m.V)
	case m.Code == nil:
		return sandbox.PassMark{}, fmt.Errorf("%w: no exit status", errFinishingMarker)
	case len(m.Passes) == 0 || len(m.Passes) > sandbox.PassesMax:
		return sandbox.PassMark{}, fmt.Errorf("%w: %d passes", errFinishingMarker, len(m.Passes))
	case m.BoundS <= 0:
		return sandbox.PassMark{}, fmt.Errorf("%w: a bound of %d s", errFinishingMarker, m.BoundS)
	}
	named := sandbox.NamedPasses(m.Passes)
	if len(named) == 0 {
		return sandbox.PassMark{}, fmt.Errorf("%w: no pass this build names", errFinishingMarker)
	}
	return sandbox.PassMark{Code: *m.Code, Passes: named,
		Bound: min(time.Duration(m.BoundS)*time.Second, ceiling)}, nil
}

// PassBound is [sandbox.PassRunner]: the harness's bound, 0 for a harness with
// no passes, whose runner the engine never asks.
func (r *Runner) PassBound() time.Duration {
	f, ok := r.harness.(finisher)
	if !ok {
		return 0
	}
	return f.passBound()
}

// PassMark is [sandbox.PassRunner], read off [Paths.Finishing]. A marker this
// build does not read leaves the job WORKING, logged: its harness ends as one
// with no passes does, its passes and all.
func (r *Runner) PassMark(ctx context.Context, box sandbox.Sandbox, _ sandbox.RunHandle) (sandbox.PassMark, bool, error) {
	box = homeFiles(box)
	f, ok := r.harness.(finisher)
	if !ok {
		return sandbox.PassMark{}, false, nil
	}
	raw, err := readMarker(ctx, box, PathsFor(box).Finishing())
	if err != nil {
		return sandbox.PassMark{}, false, fmt.Errorf("executor: reading the box's finishing marker: %w", err)
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return sandbox.PassMark{}, false, nil
	}
	mark, err := parseFinishingMarker(raw, f.passBound())
	if err != nil {
		log.WarnContext(ctx, "finishing_marker_unread", "harness", r.harness.Name(), "error", err.Error())
		return sandbox.PassMark{}, false, nil
	}
	return mark, true, nil
}

// passesEndedVersion is [Paths.PassesEnded]'s shape.
const passesEndedVersion = 1

// passesEnded is [Paths.PassesEnded]'s one JSON line.
type passesEnded struct {
	V      int               `json:"v"`
	Passes []sandbox.PassEnd `json:"passes"`
}

// parsePassesEnded reads the box's record of its passes, nil for none, keeping
// each named pass's first named outcome ([sandbox.NamedPasses]). One this build
// cannot read is an error the collection reports beside what it read.
func parsePassesEnded(raw []byte) (*sandbox.PassReport, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, nil
	}
	var e passesEnded
	if err := json.NewDecoder(bytes.NewReader(raw)).Decode(&e); err != nil {
		return nil, fmt.Errorf("executor: the box's record of its passes does not read: %w", err)
	}
	if e.V != passesEndedVersion || len(e.Passes) > sandbox.PassesMax {
		return nil, fmt.Errorf("executor: the box's record of its passes is version %d with %d passes, "+
			"not one this build reads", e.V, len(e.Passes))
	}
	var ends []sandbox.PassEnd
	for _, end := range e.Passes {
		taken := slices.ContainsFunc(ends, func(e sandbox.PassEnd) bool { return e.Pass == end.Pass })
		if end.Pass.Valid() && end.Outcome.Valid() && !taken {
			ends = append(ends, end)
		}
	}
	return &sandbox.PassReport{Passes: ends}, nil
}

// markerMaxBytes bounds a read of the job's markers ([Paths.Finishing],
// [Paths.PassesEnded]): one JSON line of at most [sandbox.PassesMax] named
// values, so a box read's budget gives them no time of their own
// ([sandbox.CollectWholePieces]) and a file the agent grew is refused unread.
const markerMaxBytes = 4 << 10

// readMarker reads a marker whole, nothing for none, refusing one past
// [markerMaxBytes].
func readMarker(ctx context.Context, box sandbox.Sandbox, path string) ([]byte, error) {
	body, size, err := box.OpenRange(ctx, path, 0, markerMaxBytes+1)
	if err != nil {
		return nil, fmt.Errorf("executor: opening %s: %w", path, err)
	}
	defer body.Close()
	if size > markerMaxBytes {
		return nil, fmt.Errorf("executor: %s holds %d bytes, past the %d a marker holds", path, size, markerMaxBytes)
	}
	raw, err := io.ReadAll(io.LimitReader(body, markerMaxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("executor: reading %s: %w", path, err)
	}
	return raw, nil
}

// exitStatus is the status the run is judged by, and the one its wrapper recorded
// for its harness, "" while it runs: one status, but for a job that entered its
// passes ([sandbox.RunHandle.InPasses]), which is judged by the one its marker
// states, whatever its harness's passes, or an end asked of them, exited with.
// Trimmed, with a refusal of the piece judged by, as a piece's ([piece.text]).
func (r *Runner) exitStatus(ctx context.Context, box sandbox.Sandbox, pieces *collectionPieces,
	handle sandbox.RunHandle) (code, wrapped, refusal string, err error) {
	if !handle.Finishing {
		if wrapped, refusal, err = pieces.exitCode.text(); err != nil {
			return "", "", "", err
		}
		wrapped = strings.TrimSpace(wrapped)
	}
	if !handle.InPasses {
		return wrapped, wrapped, refusal, nil
	}
	code, refusal = r.markedExit(ctx, box)
	return code, wrapped, refusal, nil
}

// markedExit is the exit status the job's finishing marker states, or why it
// cannot be read: a refusal of the piece, never an error of the collection.
func (r *Runner) markedExit(ctx context.Context, box sandbox.Sandbox) (text, refusal string) {
	raw, err := readMarker(ctx, box, PathsFor(box).Finishing())
	if err == nil {
		var mark sandbox.PassMark
		if mark, err = parseFinishingMarker(raw, r.PassBound()); err == nil {
			return strconv.Itoa(mark.Code), ""
		}
	}
	return "", err.Error()
}
