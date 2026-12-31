package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/redact"
)

// THE HOLD CLIENT: every runner's adapter reports its run to the hold route
// (docs/reference/api-endpoints.md) through [holder.hold], which alone holds
// the route's contract: when a report goes out, what is asked again and how
// soon, which answers end the run, and the record of each try the engine reads
// when none reaches it. An adapter only says what its run is doing now
// ([holdSource]) and acts on the word it is given: codex-hold and hermes-hold
// for one turn's end, hold-stdio for a plugin's whole run, by the lines
// [runHoldStdio] names.

// holdConfig is one adapter's way into the client: the route, read from the
// environment and never a command line's; the record of its tries; the last
// note the run's agent was given, its turn over; whether its harness itself
// tells the agent of each sub-agent's end (tells) and whether it can give a
// resting agent no note (deaf); and the adapter's name, for what it says.
type holdConfig struct {
	route, tries string
	said         int
	tells, deaf  bool
	name         string
}

// newHolder is the client for c.
func newHolder(c holdConfig, warn io.Writer) (*holder, error) {
	to, err := newRoute(c.route, "the hold route")
	if err != nil {
		return nil, err
	}
	h := &holder{to: to, c: c, pace: defaultPacing, clock: holdClock, beat: holdBeat, warn: warn}
	h.last, h.away, h.status, h.rested, h.given = lastTries(c.tries)
	return h, nil
}

// holdBeat is the longest between two reports whatever is answered: a box silent
// for three is ended (internal/sandbox's HoldBeat).
const holdBeat = 5 * time.Minute

// holdNameBytes bounds a piece of work's name in a report: the engine keeps less.
const holdNameBytes = 400

// holdAnswerBytes bounds an answer read: a message and its few fields.
const holdAnswerBytes = 256 << 10

// heldWork is one piece of work still running, as a run's script or an adapter
// says it: its id the same in every report of the run, and TurnOpened when the
// main agent's turn that started it opened, in the box's own milliseconds since
// 1970, zero where nothing says (turnage.go). Wakes is a shell whose end its harness
// tells a sub-agent of, one already done too, which then works again.
type heldWork struct {
	ID         string   `json:"id"`
	Kind       string   `json:"kind"`
	Name       string   `json:"name"`
	TurnOpened openedMS `json:"turn_opened_ms,omitzero"`
	Wakes      bool     `json:"wakes,omitempty"`
	// untold is a piece a hook's look found ended with its harness telling the
	// agent nothing: reported by its id alone ([holdReport.Untold]).
	untold bool
}

// holdReport is a report as it is posted, its work as [sentWork] has it, and holdWord its answer. Tells and
// Deaf are the runner's ([holdConfig]), set as each is sent. Untold is the ids
// of what ended and the harness tells the agent nothing of, kept from it by the
// runner or by itself: the engine's next note names them.
type holdReport struct {
	Work      []heldWork `json:"work"`
	Said      int        `json:"said"`
	Tells     bool       `json:"tells"`
	Untold    []string   `json:"untold,omitempty"`
	Deaf      bool       `json:"deaf,omitempty"`
	StepsLeft *int       `json:"steps_left,omitempty"`
	Working   bool       `json:"working,omitempty"`
}

// spent is r saying no step is left once left counts none beside a piece of work that may
// still ask its model: THE ENGINE WAITS FOR NONE PAST THE RUN'S CAP, so a sub-agent that
// spends the last step is a change to report at once. How many are left before is none:
// each report is written to the run's record, and says it as it goes out ([holder.hold]).
func (r *holdReport) spent(ctx context.Context, left func(context.Context) (*int, error)) *holdReport {
	asks := func(w heldWork) bool { return w.Kind != "shell" || w.Wakes }
	if slices.ContainsFunc(r.Work, asks) && stepsSpent(ctx, left) {
		r.StepsLeft = new(0)
	}
	return r
}

type holdWord struct {
	Do          string `json:"do"`
	Say         string `json:"say,omitempty"`
	Said        int    `json:"said,omitempty"`
	WaitSeconds int    `json:"wait_seconds,omitempty"`
	Why         string `json:"why,omitempty"`
	// held is how much work ran in the report the engine said it over: never
	// the engine's, and no field of the wire.
	held int
	// note is the note that ended the ask, where Do is [doNote]: no field of the
	// wire either.
	note takenNote
	// forgot is that the engine no longer knows the run's token, read as an end:
	// no field of the wire either.
	forgot bool
}

// errHoldSourceGone is a run whose own source of what it runs is gone, its
// harness's server dead: what it held is lost, and no answer changes that.
var errHoldSourceGone = errors.New("what the run was holding is gone with its harness's server")

// holdSource is what an adapter says its run is doing now: the report to make,
// nil for nothing to ask, and its changes. A source that is gone for good says
// so ([errHoldSourceGone]) and the client stops.
type holdSource struct {
	mu     sync.Mutex
	report *holdReport
	put    bool
	gone   error
	// changed is closed by the next change, which makes another: handed out
	// with what it follows ([holdSource.now]), it never tells of a change
	// already read, which would send the same report again.
	changed chan struct{}
	// over is closed once the source is gone: it cuts short the pauses a change
	// does not.
	over chan struct{}
}

func newHoldSource() *holdSource {
	return &holdSource{changed: make(chan struct{}), over: make(chan struct{})}
}

// set says r is what the run is doing now, nil for nothing to ask: a change
// only where it is not what was said last.
func (s *holdSource) set(r *holdReport) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.put && reflect.DeepEqual(s.report, r) {
		return
	}
	s.report, s.put = r, true
	s.change()
}

// fail ends the source with err; the first end stands.
func (s *holdSource) fail(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gone != nil {
		return
	}
	s.gone = err
	close(s.over)
	s.change()
}

// change tells whoever read the source before it; s.mu is held.
func (s *holdSource) change() {
	close(s.changed)
	s.changed = make(chan struct{})
}

// now is the report to make and whether one was ever said, or the source's
// end, and what the next change closes.
func (s *holdSource) now() (r *holdReport, put bool, changed <-chan struct{}, gone error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.report != nil {
		said := *s.report
		said.Work = append([]heldWork{}, s.report.Work...)
		r = &said
	}
	return r, s.put, s.changed, s.gone
}

// holder reports one run to its hold route.
type holder struct {
	to *route
	c  holdConfig
	// mu holds the record's fields: a note's delivery is kept from the
	// adapter's reader as tries are from the client ([holder.delivered]).
	mu sync.Mutex
	// away is the last try the engine turned away, and rested the last made with
	// the agent at rest, as the record keeps them; last the last try and status
	// its answer, "" before the first; given the newest note put in front of
	// the agent, 0 for none.
	away, rested, last string
	status             int
	given              int
	pace               pacing
	clock              func() string
	beat               time.Duration
	warn               io.Writer
	// stepsLeft, where set, is what the run has left under its cap, read as a
	// report at rest goes out and not before: it reads the rollout.
	stepsLeft func(context.Context) (*int, error)
	// unkept is whether a try that could not be kept was said.
	unkept bool
	// mine, where set, is nil while the run is still this process's, else why
	// not ([owned]): checked before each try, an error ending the hold, and
	// before the record is written, which it then is not ([holder.write]).
	mine func() error
}

// outlived is why the run is no longer this process's ([holder.mine]), nil
// while it is.
func (h *holder) outlived() error {
	if h.mine == nil {
		return nil
	}
	return h.mine()
}

// hold reports what src says until the engine's word ends it, and is that word:
// `end` (also for a token it no longer knows: the engine's own 401 or 404, never
// a proxy's), or the context's end. A process that decides once (once) is given
// `say` above the last note heard, and `none` where nothing runs and nothing
// holds the run; one that lives as long as its run hands a note to give, false
// where it could not be given, and goes on. Nothing else ends it but a source
// gone ([errHoldSourceGone]) or a run no longer this process's ([holder.mine]):
// what cannot be reached is asked again, and a cap's steps left that cannot be
// read are a try that failed.
func (h *holder) hold(ctx context.Context, src *holdSource, once bool, give func(holdWord) bool) (holdWord, error) {
	var failed time.Duration
	for {
		if err := h.outlived(); err != nil {
			return holdWord{}, err
		}
		r, put, changed, err := src.now()
		switch {
		case err != nil:
			return holdWord{}, err
		case r == nil && once && put:
			return holdWord{Do: "none"}, nil
		case r == nil:
			if !pause(ctx, changed, 0) {
				return holdWord{}, ctx.Err()
			}
			continue
		}
		if !r.Working && h.stepsLeft != nil {
			left, err := h.stepsLeft(ctx)
			switch {
			case errors.Is(err, errHoldSourceGone):
				return holdWord{}, err
			case err != nil:
				h.keep(0, false, false)
				failed = next(failed, h.pace.backoffFirst, h.pace.backoffMost)
				if !pause(ctx, changed, failed) {
					return holdWord{}, ctx.Err()
				}
				continue
			}
			r.StepsLeft = left
		}
		word, after, unknown := h.try(ctx, *r)
		switch {
		case ctx.Err() != nil:
			return holdWord{}, ctx.Err()
		case once && word.Do == "end" && word.Why == "finished" && len(r.Work) == 0 && len(r.Untold) == 0:
			// NOTHING RUNS, so there is nothing to stop: the run ends as one that
			// asks nothing does, its results handed over. ONE THAT LEFT AN END UNTOLD
			// IS ENDED: its harness may yet open a turn to tell of it.
			return holdWord{Do: "none"}, nil
		case word.Do == "end", unknown:
			return holdWord{Do: "end", Why: word.Why, forgot: unknown}, nil
		case word.Do == "say" && once && word.Said > r.Said:
			word.held = len(r.Work)
			return word, nil
		case word.Do == "say" && !once && give != nil && give(word), word.Do == "hold":
			failed = 0
			if !pause(ctx, changed, h.wait(word)) {
				return holdWord{}, ctx.Err()
			}
			continue
		}
		failed = next(failed, h.pace.backoffFirst, h.pace.backoffMost)
		if !pause(ctx, src.over, cmp.Or(after, failed)) {
			return holdWord{}, ctx.Err()
		}
	}
}

// pause waits d (for good with 0), cut short as changed closes (nil for a wait
// nothing cuts short); false where ctx ended first.
func pause(ctx context.Context, changed <-chan struct{}, d time.Duration) bool {
	var timer <-chan time.Time
	if d > 0 {
		t := time.NewTimer(d)
		defer t.Stop()
		timer = t.C
	}
	select {
	case <-timer:
	case <-changed:
	case <-ctx.Done():
		return false
	}
	return true
}

// wait is how long word lets the run go before its next report.
func (h *holder) wait(word holdWord) time.Duration {
	if word.WaitSeconds <= 0 {
		return h.beat
	}
	return min(time.Duration(word.WaitSeconds)*time.Second, h.beat)
}

// try makes one report, and keeps it with its status (0 for no answer): what
// was answered (the zero word for nothing readable), how long it asks to be
// left, and whether the engine no longer knows the run's token (its own 401 or
// 404).
func (h *holder) try(ctx context.Context, r holdReport) (word holdWord, after time.Duration, unknown bool) {
	r.Tells, r.Deaf = h.c.tells, h.c.deaf
	body, err := json.Marshal(struct {
		holdReport
		Work []postedWork `json:"work"`
	}{r, sentWork(r.Work, time.Now())})
	if err != nil {
		return holdWord{}, 0, false // of strings and numbers: never
	}
	status, turnedAway := 0, false
	defer func() { h.keep(status, turnedAway, r.Working) }()
	call, cancel := context.WithTimeout(ctx, h.pace.callBound)
	defer cancel()
	req, err := http.NewRequestWithContext(call, http.MethodPost, h.to.url, bytes.NewReader(body))
	if err != nil {
		return holdWord{}, 0, false
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := h.to.client.Do(req)
	if err != nil {
		return holdWord{}, 0, false
	}
	defer func() { _ = resp.Body.Close() }()
	status = resp.StatusCode
	// THE ENGINE'S OWN ANSWER NAMES ITSELF: a proxy's 502 or 503 says nothing
	// of the engine, and a gateway's 404 nothing of the run.
	engine := resp.Header.Get("X-Crewlet-Engine") == "1"
	turnedAway = engine && (status == http.StatusBadGateway || status == http.StatusServiceUnavailable)
	unknown = engine && (status == http.StatusUnauthorized || status == http.StatusNotFound)
	if s, serr := strconv.Atoi(resp.Header.Get("Retry-After")); serr == nil && s > 0 {
		after = min(time.Duration(min(s, int(h.beat/time.Second)))*time.Second, h.beat)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, holdAnswerBytes))
	if err != nil || status != http.StatusOK || json.Unmarshal(raw, &word) != nil {
		word = holdWord{}
	}
	return word, after, unknown
}

// keep writes the record the engine reads when no report reaches it
// (internal/sandbox/executor's Paths.HoldTries): a turn's beat (working) is
// never a try at rest.
func (h *holder) keep(status int, turnedAway, working bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := h.clock()
	if turnedAway {
		h.away = now
	}
	if !working {
		h.rested = now
	}
	h.last, h.status = now, status
	h.write()
}

// delivered keeps note n as put in front of the run's agent, AT ONCE: the
// engine reads it when the run ends before any report says so, and resumes
// the run with an answer that note carried only where it was not
// (internal/sandbox's Result.HoldSaid). Before any try there is no record to
// write, nor any note: it is kept with the first.
func (h *holder) delivered(n int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if n <= h.given {
		return
	}
	h.given = n
	if h.last != "" {
		h.write()
	}
}

// write writes the record whole beside it and moves it over it, h.mu held,
// while the run is this process's ([holder.mine]): a try the next job's clear
// overtook would write that job's record with this run's note given, which
// would take that job's next answer for one already given.
func (h *holder) write() {
	if h.outlived() != nil {
		return
	}
	line := fmt.Appendf(nil, "%s %s %d %s %d\n", h.last, h.away, h.status, h.rested, h.given)
	err := os.WriteFile(h.c.tries+".next", line, 0o600)
	if err == nil {
		err = os.Rename(h.c.tries+".next", h.c.tries)
	}
	if err != nil && !h.unkept {
		h.unkept = true
		fmt.Fprintf(h.warn, "notehelper: %s: when this run last reported could not be kept: %v\n", h.c.name, err)
	}
}

// lastTries is the record at path as [holder.write] wrote it: the last try ("" for
// none) and its status, the last turned away and the last made at rest (`-` for
// none), and the newest note given (0 for none). A run's reports may be several
// processes', each going on from the record.
func lastTries(path string) (last, away string, status int, rested string, given int) {
	raw, err := os.ReadFile(path) //nolint:gosec // the run's own record, in its work directory
	fields := strings.Fields(string(raw))
	if err != nil || len(fields) != 5 {
		return "", "-", 0, "-", 0
	}
	status, _ = strconv.Atoi(fields[2])
	given, _ = strconv.Atoi(fields[4])
	return fields[0], fields[1], status, fields[3], max(given, 0)
}

// holdClock is internal/sandbox/executor's holdClock, by its rule: the seconds
// since the box's start, or its clock where it keeps no such count (macOS).
func holdClock() string {
	if raw, err := os.ReadFile("/proc/uptime"); err == nil {
		if fields := strings.Fields(string(raw)); len(fields) > 0 {
			return fields[0]
		}
	}
	return strconv.FormatInt(time.Now().Unix(), 10)
}

// holdName is s redacted ([redact.Secrets]), then cut to [holdNameBytes], no
// character split: no adapter's command line leaves the box as written. Cut
// first, a credential split at the bound would no longer be recognised.
func holdName(s string) string {
	s = redact.Secrets(s)
	if len(s) > holdNameBytes {
		s = s[:holdNameBytes]
	}
	return strings.ToValidUTF8(s, "")
}

// handOver gives a run's script the engine's word: a note in the file say, then
// the word, the note's number and how much work ran as it was said on stdout
// (`say 3 2`, `end 0 0`, `none 0 0`).
func handOver(word holdWord, say string, stdout io.Writer) error {
	if word.Do == "say" {
		if err := os.WriteFile(say, []byte(word.Say), 0o600); err != nil {
			return fmt.Errorf("keeping what the engine says: %w", err)
		}
	}
	_, err := fmt.Fprintf(stdout, "%s %d %d\n", word.Do, word.Said, word.held)
	return err
}
