package executor

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
)

// A CODEX SESSION THAT CHANGES MODEL IS FIRST SUMMARISED BY THE ONE IT LEAVES:
// where the two models' compaction hashes differ, Codex asks the model of the
// session's last turn for a summary, however short the session, before it asks
// the run's model anything. That model refusing ends the turn before it began,
// and every later launch of the session meets the same (measured on 0.171.0 and
// 0.179.0). So where the refusal is the model's own, the session cannot be taken
// up ([sandbox.Result.ResumeRefused]) and its words are no limit of the entry
// the run was on ([sandbox.Result.NoLimitExit]).

// codexLastTurnEvent is the line a run's script adds where the run continued a
// session and began no turn of its own in it: `line` is the turn_context of the
// session's last turn before the run ([codexLastTurn]).
const codexLastTurnEvent = "crewlet.last_turn"

// codexTurnOpens matches the line Codex writes as a turn's first request is
// built, its context, by its opening ([codexRolloutKinds] says why).
const codexTurnOpens = `^[{]"timestamp":"[^"]*","ordinal":[0-9][0-9]*,"type":"turn_context"`

// codexLastTurn is the part of `finish` that adds the [codexLastTurnEvent] line,
// off the run's rollout ($rr, "" where it could not be read, said already) and
// what the session held as the run began ($before lines, 0 for a new one).
func codexLastTurn() string {
	return fmt.Sprintf(`[ -z "$rr" ] || [ "$before" = 0 ] || crpast "$before" "$rr" 2> /dev/null | grep -a -q '%[1]s' || head -n "$before" "$rr" 2> /dev/null | grep -a '%[1]s' | tail -n 1 | %[2]s`+"\n",
		codexTurnOpens, wrapRecordLines(`{"type":"`+codexLastTurnEvent+`","line":`))
}

// codexTurnModel is the model of the turn whose turn_context line is, "" for
// any other line.
func codexTurnModel(line []byte) string {
	var read codexLine
	var turn codexTurnContextWire
	if wireDecode(line, &read) != nil || read.Type != "turn_context" || wireDecode(read.Payload, &turn) != nil {
		return ""
	}
	return turn.Model
}

// codexErrorWire is the error of a failed turn's task_complete: its message, and
// Codex's own name for it, alone or keying the status the provider answered.
type codexErrorWire struct {
	Message string          `json:"message"`
	Info    json.RawMessage `json:"codex_error_info"`
}

// failure is e as a [codexFailure].
func (e codexErrorWire) failure() *codexFailure {
	out := &codexFailure{said: e.Message}
	if wireDecode(e.Info, &out.kind) == nil {
		return out
	}
	var keyed map[string]struct {
		Status int `json:"http_status_code"`
	}
	if wireDecode(e.Info, &keyed) == nil {
		for kind, of := range keyed {
			out.kind, out.status, out.keyed = kind, of.Status, true
		}
	}
	return out
}

// codexFailure is how a turn failed: what was said, Codex's name for it, and
// for a name that keys one the status the provider answered, 0 for no answer.
type codexFailure struct {
	said, kind string
	keyed      bool
	status     int
}

// modelsOwn reports whether the failure is the asked model's own, which another
// model of the same sign-in may not meet: every one but a spent plan or budget,
// a sign-in refused or not refreshed, an outage of the provider's and a
// connection lost, which a new session would meet as well. An unknown one is the
// model's: read as none, a refusal that lasts would fail every later turn of the
// conversation.
func (f codexFailure) modelsOwn() bool {
	switch {
	case f.kind == "usage_limit_exceeded":
		p, ok := harnessprofile.Builtin(CodexName)
		return ok && p.ReadsLimitWindow(f.said) == llm.LimitModel
	case strings.HasSuffix(f.kind, "_spend_limit_exceeded"), f.kind == "unauthorized", f.kind == "internal_server_error",
		// Both are "other", as an unsupported model is: only the words tell.
		strings.Contains(f.said, "Failed to refresh token: "),
		strings.Contains(f.said, "stream disconnected before completion"):
		return false
	case !f.keyed:
		return true
	}
	switch f.status {
	case 0, http.StatusUnauthorized, http.StatusPaymentRequired, http.StatusForbidden,
		http.StatusProxyAuthRequired, http.StatusRequestTimeout:
		return false
	}
	return f.status < http.StatusInternalServerError
}

// lastModelRefused reports whether the run ended on the model of its session's
// last turn refusing it, that model not the run's: the run began no turn, its
// settings name another model, and the failure is that model's own.
func (d *codexEvents) lastModelRefused() bool {
	read, ok := d.figures()
	return ok && d.lastModel != "" && read.settings != "" && read.settings != d.lastModel &&
		read.failure != nil && read.failure.modelsOwn()
}

// lastModelWords is what a run its session's last model refused says of its end.
func (d *codexEvents) lastModelWords() string {
	read, _ := d.figures()
	return fmt.Sprintf("Codex has the model of a session's last turn summarise it before another model goes on "+
		"with it, and %s refused, so %s was asked nothing: %s", d.lastModel, read.settings,
		firstNonBlank(read.failure.said, "it gave no reason"))
}
