package executor

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// A RUN WHOSE AGENT RESTS IN ITS STOP HOOK ASKS FROM THE HOOK: Grok Build,
// Muse Code and Antigravity CLI wait on their Stop hook as the main agent rests
// (each measured holding 7500 s under a raised limit), so that hook's note
// helper (grok-hook, muse-hook, agy-hook) reports what still runs to the hold
// route until the engine's word, and hands a note back as the hook's block
// (internal/notehelper's stopAsk). The hook's limit is [hookHoldSeconds], the
// note helper reads the route from [Paths.HoldURL] itself ([hookHoldArgs]), and
// the run's script, and the next job's clear, end a Stop hook and a turn's beat
// the harness left ([holdStops]).

// holdAnswered is the longest a run that asks waits on the engine's word: it
// answers within one check interval of a hold's start, at most
// config.MaxHoldCheckSeconds, plus the last beat before it ([sandbox.HoldBeat])
// and the ask's own tries, which a second beat covers. Whatever a harness
// would cut a held run at waits at least this long: a Stop hook's limit
// ([hookHoldSeconds]), Kimi's idle reclaim ([kimiIdleReclaim]).
const holdAnswered = config.MaxHoldCheckSeconds*time.Second + 2*sandbox.HoldBeat

// hookHoldSeconds is the limit a run that asks sets on its Stop hook, in
// seconds ([holdAnswered]). No harness showed a cap of its own below the limit
// given (7500 s held at 10800, measured); a whole day's hold was not run.
const hookHoldSeconds = int(holdAnswered / time.Second)

// HoldSaid is where a Stop hook keeps the number of the last note it handed
// over, heard once the next Stop fires.
func (p Paths) HoldSaid() string { return p.WorkDir() + "/hold-said" }

// HoldBeat names the process beating the agent's turn after a Stop hook's note.
func (p Paths) HoldBeat() string { return p.WorkDir() + "/hold-beat" }

// HoldEnded is marked by what the engine told the run is over, a Stop hook or
// Copilot's extension: the script then ends a harness that would wait on its
// work, or stays. An empty mark is one still being written
// (internal/notehelper's markEnded), read as none yet.
func (p Paths) HoldEnded() string { return p.WorkDir() + "/hold-ended" }

// overWords is what a hook of the run's refuses a turn or a request with once the run is
// over, in its harness's own report: they say nothing of how the run went.
const overWords = "crewlet: the run is over"

// HoldAsking is marked by a Stop hook for as long as it runs, so the script's
// watch never ends its harness under an ask the engine has not answered
// ([grokOver]), and a hook its harness left is found and ended ([holdStops]).
func (p Paths) HoldAsking() string { return p.WorkDir() + "/hold-asking" }

// askingNonce is the nonce a Stop hook's -asking mark names it by
// (internal/notehelper's procMark), off ps where /proc has no such process.
// The hook's command is the harness's, written before the run, so its nonce
// is its mark's path's digest: ASCII, as ps lists it, and another box's
// differs.
func askingNonce(paths Paths) string {
	sum := sha256.Sum256([]byte(paths.HoldAsking()))
	return hex.EncodeToString(sum[:8])
}

// hookHoldArgs is the note helper's flags that ask at a Stop, and mark the
// engine's `end` for the script. The helper reads the route from its file
// (-hold-file): no word of the hook's command holds it, and no shell sets it,
// as Muse Code 1.4.25 refuses a plugin whose hook command has a word with a
// `/` past its start, a shell's script among them (measured).
func hookHoldArgs(paths Paths) []string {
	return []string{"-hold-file", paths.HoldURL(), "-tries", paths.HoldTries(), "-say", paths.HoldSaid(),
		"-beat", paths.HoldBeat(), "-hook-seconds", strconv.Itoa(hookHoldSeconds), "-asking", paths.HoldAsking(),
		"-asking-nonce", askingNonce(paths), "-ended", paths.HoldEnded()}
}

// hookCapArgs is the note helper's flags that report the agent steps a run
// capped at turnCap has left, counted off what its count reads (count); none
// for a run with no cap.
func hookCapArgs(turnCap int, count ...string) []string {
	if turnCap <= 0 {
		return nil
	}
	return append([]string{"-limit", strconv.Itoa(turnCap)}, count...)
}

// writeHookHold writes the job's hold route, and under the job's other bridge
// token the one a session the script starts in its place asks at
// ([hookHoldGate]); nothing for a job whose box asks nothing.
func writeHookHold(ctx context.Context, box sandbox.Sandbox, req sandbox.RunRequest, session Session,
	paths Paths) error {
	if req.Hold == "" {
		return nil
	}
	if err := box.WriteFile(ctx, paths.HoldURL(), []byte(req.Hold)); err != nil {
		return fmt.Errorf("executor: writing the run's hold route: %w", err)
	}
	f := req.FreshWiring
	if !session.Continues || f == nil {
		return nil
	}
	if f.Hold == "" {
		return errors.New("executor: the run's two wirings, for the session it continues and for one of its " +
			"own, do not both ask what to do with work left running, so the run cannot be wired to whichever " +
			"session its box starts")
	}
	if err := box.WriteFile(ctx, paths.HoldURLFresh(), []byte(f.Hold)); err != nil {
		return fmt.Errorf("executor: writing the run's hold route for a new session: %w", err)
	}
	return nil
}

// hookHoldGate is the part of a run's script, after its session gate, that
// hands a session it started of its own (k=no) the hold route under the job's
// other token ([writeHookHold]), as [codexFreshRoutes] does.
func hookHoldGate(req sandbox.RunRequest, session Session, paths Paths) string {
	if req.Hold == "" || !session.Continues || req.FreshWiring == nil {
		return ""
	}
	return freshRoute(paths.HoldURL(), paths.HoldURLFresh())
}

// freshRoute is the script's line that moves fresh over url for a session it
// started of its own (k=no), or removes it.
func freshRoute(url, fresh string) string {
	q := shellword.Quote
	return fmt.Sprintf("if [ \"$k\" = no ]; then mv -f %s %s || { echo 'crewlet: the new session could not be wired to its seat, so the run does not start' >&2; exit 1; }; else rm -f %s; fi\n",
		q(fresh), q(url), q(fresh))
}

// holdStops is the part of a run's script, once its harness is over, and of
// the next job's clear, that ends a Stop hook the harness left asking
// ([Paths.HoldAsking]), which would mark the next job's run ended, then a
// turn's beat ([Paths.HoldBeat]), which would keep tries after the run. Each
// mark names its process by id and nonce (internal/notehelper's procMark), and
// a process is ended only where /proc's command line has the mark's flag and
// this box's file and its nonce, as a Direct box shares its host's ids, or,
// where /proc has no such process (a darwin box), where ps's whole line (-ww: a
// ps may cut at the terminal's width) has the nonce, listed as written where a
// path may be escaped; a ps without -p or -ww (busybox's) says nothing. /proc's
// line is read whole, its NULs made line breaks: no grep, busybox's stopping at
// a NUL. Each is told, then killed once its file stood five seconds more.
func holdStops(paths Paths) string {
	q := shellword.Quote
	return `holdis() { if [ -r "/proc/$hkp/cmdline" ]; then hkn=$(printf '\nx') && hkn=${hkn%x} && hkc=$(tr '\000' '\n' < "/proc/$hkp/cmdline") && case "$hkn$hkc$hkn" in *"$hkn$2$hkn$1$hkn"*) ;; *) false;; esac && case "$hkn$hkc$hkn" in *"$hkn$3$hkn$hkx$hkn"*) ;; *) false;; esac; else hkc=$(ps -ww -o args= -p "$hkp" 2> /dev/null) && case " $hkc " in *" $3 $hkx "*) ;; *) false;; esac; fi; }
holdstop() { hkm=$(cat "$1" 2> /dev/null) && hkp=${hkm%% *} && hkx=${hkm#* } && [ "$hkp $hkx" = "$hkm" ] && case "$hkp" in ''|*[!0123456789]*) false;; esac && case "$hkx" in ''|*[!0123456789abcdef]*) false;; esac && holdis "$@" && kill "$hkp" 2> /dev/null || return 0; for hkw in 1 2 3 4 5; do [ -e "$1" ] && kill -0 "$hkp" 2> /dev/null || return 0; sleep 1; done; ! holdis "$@" || kill -9 "$hkp" 2> /dev/null; }
holdstop ` + q(paths.HoldAsking()) + ` -asking -asking-nonce
holdstop ` + q(paths.HoldBeat()) + ` -beat -beat-nonce
`
}

// asksHold implements [holdAsker]: the Stop hook asks, where the run has a hold
// route. Its block reached the model after a 7500 s wait (measured on 2.0.15),
// so the box is never deaf.
func (Grok) asksHold() {}

// asksHold implements [holdAsker]: the plugin's Stop hook asks, where the run has
// a hold route; its block reaches the resting agent (measured on 1.4.25).
func (Muse) asksHold() {}

// asksHold implements [holdAsker]: the Stop hook asks, where the run has a hold
// route. Its answer reached the model after a 7500 s wait (measured on 1.5.30).
func (AntigravityCLI) asksHold() {}

// agyTranscriptStart is the part of a run's script, its session settled, that
// names a continued conversation's transcript and its lines then, an earlier
// job's, in [Paths.AgyTranscriptStart], so a Stop that asks never lists a step
// a killed job left `RUNNING`; nothing for a conversation new to the box,
// whose transcript is all the run's own.
func agyTranscriptStart(paths Paths) string {
	return fmt.Sprintf(`rm -f %[1]s; at=%[2]s/transcript.jsonl; if [ -n "$s" ] && [ -f "$at" ]; then printf '%%s\n%%s\n' "$at" "$(wc -l < "$at")" > %[1]s.next && mv -f %[1]s.next %[1]s || :; fi
`, shellword.Quote(paths.AgyTranscriptStart()), agyTranscriptDir(paths))
}
