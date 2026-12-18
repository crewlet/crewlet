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
	"slices"
	"strconv"
	"strings"
	"time"
)

// newHolder is the hold client a hold adapter reports through: the route in the
// variable -hold-env names, its tries kept in -tries, the note last heard -said.
func newHolder(f flags, getenv func(string) string, warn io.Writer) (*holder, error) {
	to, err := newRoute(getenv(f.holdEnv), "the hold route")
	if err != nil {
		return nil, err
	}
	away, rested := lastTries(f.tries)
	return &holder{to: to, tries: f.tries, away: away, rested: rested, said: f.said, pace: defaultPacing,
		clock: holdClock, beat: holdBeat, warn: warn}, nil
}

// handOver gives the run's script the engine's word: a note in the file say,
// then the word and the note's number on stdout.
func handOver(word holdWord, say string, stdout io.Writer) error {
	if word.Do == "say" {
		if err := os.WriteFile(say, []byte(word.Say), 0o600); err != nil {
			return fmt.Errorf("keeping what the engine says: %w", err)
		}
	}
	_, err := fmt.Fprintf(stdout, "%s %d\n", word.Do, word.Said)
	return err
}

// holdBeat is the longest between two reports whatever is answered: a box silent
// for three is ended (internal/sandbox's HoldBeat).
const holdBeat = 5 * time.Minute

// holdNameBytes bounds a piece of work's name in a report: the engine keeps less.
const holdNameBytes = 400

// heldWork is one piece of work still running, as the hold route takes it.
type heldWork struct {
	ID   string `json:"id"`
	Kind string `json:"kind"`
	Name string `json:"name"`
}

// holdReport is a report as it is posted, and holdWord its answer
// (docs/reference/api-endpoints.md, the hold route).
type holdReport struct {
	Work         []heldWork `json:"work"`
	Said         int        `json:"said"`
	Tells        bool       `json:"tells"`
	RequestsLeft *int       `json:"requests_left,omitempty"`
	Working      bool       `json:"working,omitempty"`
}

type holdWord struct {
	Do          string `json:"do"`
	Say         string `json:"say"`
	Said        int    `json:"said"`
	WaitSeconds int    `json:"wait_seconds"`
	Why         string `json:"why"`
}

// holder reports one run to its hold route.
type holder struct {
	to    *route
	tries string
	// away is the last try the engine turned away, and rested the last made with
	// the agent at rest, as tries keeps them.
	away, rested string
	// said is the last message the run's agent was given, its turn over.
	said  int
	pace  pacing
	clock func() string
	beat  time.Duration
	warn  io.Writer
	// unkept is whether a try that could not be kept was said.
	unkept bool
}

// ask reports what work lists until the engine says something to do. ONLY AN
// ANSWER ENDS THE RUN, or a token the engine no longer knows (401, 404): what
// cannot be reached, or cannot list the work just now, is asked again.
func (h *holder) ask(ctx context.Context, work func(context.Context) ([]heldWork, *int, error)) (holdWord, error) {
	asked := h.said > 0
	var last []heldWork
	var due time.Time
	var failed, look time.Duration
	for {
		left, requests, err := work(ctx)
		var refused *rpcError
		switch {
		case ctx.Err() != nil:
			return holdWord{}, ctx.Err()
		case errors.As(err, &refused):
			// A THREAD GONE BETWEEN THE LIST AND ITS READ, or a server busy: looked at
			// again. One that always refuses is a box that reports nothing, which
			// the engine ends.
			failed = next(failed, h.pace.backoffFirst, h.pace.backoffMost)
			if !sleep(ctx, failed) {
				return holdWord{}, ctx.Err()
			}
			continue
		case err != nil:
			return holdWord{}, err
		case len(left) == 0 && !asked:
			return holdWord{Do: "none"}, nil
		}
		if slices.Equal(left, last) && time.Now().Before(due) {
			look = next(look, h.pace.waitFirst, h.pace.waitMost)
			if !sleep(ctx, min(look, max(time.Until(due), 0))) {
				return holdWord{}, ctx.Err()
			}
			continue
		}
		asked = true
		status, word, after := h.try(ctx, holdReport{Work: append([]heldWork{}, left...), Said: h.said,
			RequestsLeft: requests})
		switch {
		case ctx.Err() != nil:
			return holdWord{}, ctx.Err()
		case word.Do == "end" && word.Why == "finished" && len(left) == 0:
			// NOTHING RUNS, so there is nothing to stop: what finished meanwhile is
			// handed over as in a run that asks nothing.
			return holdWord{Do: "none"}, nil
		case word.Do == "end", status == http.StatusUnauthorized, status == http.StatusNotFound:
			return holdWord{Do: "end"}, nil
		case word.Do == "say" && word.Said != h.said:
			return word, nil
		case word.Do == "hold":
			last, due, failed, look = left, time.Now().Add(h.wait(word)), 0, 0
			continue
		}
		failed = next(failed, h.pace.backoffFirst, h.pace.backoffMost)
		if !sleep(ctx, cmp.Or(after, failed)) {
			return holdWord{}, ctx.Err()
		}
		last, due = nil, time.Time{}
	}
}

// wait is how long word lets the run go before its next report.
func (h *holder) wait(word holdWord) time.Duration {
	if word.WaitSeconds <= 0 {
		return h.beat
	}
	return min(time.Duration(word.WaitSeconds)*time.Second, h.beat)
}

// working says within every beat that the run's agent has a turn, until ctx ends
// or parent, this process's, is another than it was: a script killed outright
// ends nothing it started, and a beat left behind would say a run is there.
func (h *holder) working(ctx context.Context, parent func() int) {
	started := parent()
	until := time.Now().Add(h.beat)
	var failed time.Duration
	for sleep(ctx, min(h.pace.waitMost, max(time.Until(until), 0))) && parent() == started {
		if time.Now().Before(until) {
			continue
		}
		_, word, after := h.try(ctx, holdReport{Work: []heldWork{}, Said: h.said, Working: true})
		if word.Do != "" {
			failed = 0
			until = time.Now().Add(h.wait(word))
			continue
		}
		failed = next(failed, h.pace.backoffFirst, h.pace.backoffMost)
		until = time.Now().Add(cmp.Or(after, failed))
	}
}

// holdAnswerBytes bounds an answer read: a message and its few fields.
const holdAnswerBytes = 256 << 10

// try makes one report, and keeps it: its status (0 for no answer), what was
// answered (the zero word for nothing readable), and how long it asks to be left.
func (h *holder) try(ctx context.Context, r holdReport) (status int, word holdWord, after time.Duration) {
	body, err := json.Marshal(r)
	if err != nil {
		return 0, holdWord{}, 0 // of strings and numbers: never
	}
	turnedAway := false
	defer func() { h.keep(status, turnedAway, r.Working) }()
	call, cancel := context.WithTimeout(ctx, h.pace.callBound)
	defer cancel()
	req, err := http.NewRequestWithContext(call, http.MethodPost, h.to.url, bytes.NewReader(body))
	if err != nil {
		return 0, holdWord{}, 0
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := h.to.client.Do(req)
	if err != nil {
		return 0, holdWord{}, 0
	}
	defer func() { _ = resp.Body.Close() }()
	status = resp.StatusCode
	// THE ENGINE'S OWN 502 OR 503 NAMES ITSELF: a proxy's says nothing of it.
	turnedAway = (status == http.StatusBadGateway || status == http.StatusServiceUnavailable) &&
		resp.Header.Get("X-Crewlet-Engine") == "1"
	if s, serr := strconv.Atoi(resp.Header.Get("Retry-After")); serr == nil && s > 0 {
		after = min(time.Duration(min(s, int(h.beat/time.Second)))*time.Second, h.beat)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, holdAnswerBytes))
	if err != nil || status != http.StatusOK || json.Unmarshal(raw, &word) != nil {
		word = holdWord{}
	}
	return status, word, after
}

// keep writes the record the engine reads when no report reaches it, as
// hold_ask.js does and internal/sandbox/executor's Paths.HoldTries says: a
// turn's beat (working) is never a try at rest.
func (h *holder) keep(status int, turnedAway, working bool) {
	now := h.clock()
	if turnedAway {
		h.away = now
	}
	if !working {
		h.rested = now
	}
	err := os.WriteFile(h.tries+".next", []byte(fmt.Sprintf("%s %s %d %s\n", now, h.away, status, h.rested)), 0o600)
	if err == nil {
		err = os.Rename(h.tries+".next", h.tries)
	}
	if err != nil && !h.unkept {
		h.unkept = true
		fmt.Fprintf(h.warn, "notehelper: codex-hold: when this run last reported could not be kept: %v\n", err)
	}
}

// lastTries is the last try turned away and the last made at rest that the
// record at path names, `-` for none: a run's reports are several processes'
// ([runCodexHold]).
func lastTries(path string) (away, rested string) {
	raw, err := os.ReadFile(path) //nolint:gosec // the run's own record, in its work directory
	if fields := strings.Fields(string(raw)); err == nil && len(fields) == 4 {
		return fields[1], fields[3]
	}
	return "-", "-"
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

// holdName is s cut to [holdNameBytes], no character split.
func holdName(s string) string {
	if len(s) > holdNameBytes {
		s = s[:holdNameBytes]
	}
	return strings.ToValidUTF8(s, "")
}
