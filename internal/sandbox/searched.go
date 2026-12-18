package sandbox

import (
	"context"
	"io"
	"strings"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/redact"
)

// A HARNESS THAT SEARCHES ITS OWN STORE (Hermes Agent's session_search) finds
// there the seat's other sessions beside the one its run continues, whoever
// each turn worked for: internal/executorkeep's "A harness searches the
// seat's other sessions" has why.

// SessionSearches answers the seat's other sessions a harness searching its
// own store is handed beside the one a launch of conversationKey continues:
// the heads of its other conversations harness kept
// (executordomain.Reader.Searched, through the estate router's reads, at the
// level a relaunch reads a row), newest end first, each the sandbox's view of
// its row.
type SessionSearches interface {
	Searched(ctx context.Context, handle, conversationKey, harness string) ([]executorkeep.TurnRow, error)
}

// searchedSet is what [Coordinator.searchedSessions] hands a run: its
// sessions, the turns of those it left out with why, and what closes them.
type searchedSet struct {
	sessions []CarriedSession
	leftOut  []searchedLeftOut
	bodies   []io.Closer
}

// searchedLeftOut is a session a launch did not hand its run, and why.
type searchedLeftOut struct {
	turn string
	why  string
}

// Why a searched session is left out, as the launch's line names it.
const (
	searchedPastBudget  = "past the plaintext the searched sessions share"
	searchedNotRestored = "its harness's release or archive is one this runner does not restore"
	searchedUnreadable  = "it could not be read"
)

func (s searchedSet) close() {
	for _, b := range s.bodies {
		_ = b.Close()
	}
}

// searchedSessions is the seat's other sessions a launch on runner hands its
// run ([RunRequest.Searched]): none where runner's harness searches no store,
// the turn has no conversation, or the coordinator reads no log. Each row is
// taken newest first while its plaintext fits what
// [executorkeep.SearchedPlainMaxBytes] leaves (one stating none counted at
// [executorkeep.SessionPlainMaxBytes]), its archive one runner restores (its
// entry aside, [searchable]), never the session continuing names; each opened
// as a continued one is ([Coordinator.fetchSession]). One left out is named,
// with why, on the launch's line; the launch never fails on one.
func (c *Coordinator) searchedSessions(ctx context.Context, req LaunchRequest, runner Runner,
	continuing string) searchedSet {

	var set searchedSet
	if c.searches == nil || c.restore == nil || !searchesSessions(runner) || req.Turn.ConversationKey == "" {
		return set
	}
	restorer, ok := runner.(SessionRestorer)
	if !ok {
		return set
	}
	rows, err := c.searches.Searched(ctx, req.Turn.AgentHandle, req.Turn.ConversationKey, runner.Name())
	if err != nil {
		log.WarnContext(ctx, "executor_sessions_unsearched", "turn_id", req.Turn.TurnID,
			"agent", req.Turn.AgentHandle, "error", redact.Secrets(err.Error()),
			"outcome", "the run's harness searches no other session of the seat's this launch")
		return set
	}
	left := int64(executorkeep.SearchedPlainMaxBytes)
	for _, row := range rows {
		if row.Object.Key.IsZero() || row.SessionID == continuing {
			continue
		}
		plain := row.PlainBytes
		if plain <= 0 {
			plain = executorkeep.SessionPlainMaxBytes
		}
		archive := ArchiveOf(row)
		switch {
		case plain > left:
			set.leftOut = append(set.leftOut, searchedLeftOut{turn: row.Turn, why: searchedPastBudget})
			continue
		case !searchable(restorer.RestoresUnder(archive, req.Entry)):
			set.leftOut = append(set.leftOut, searchedLeftOut{turn: row.Turn, why: searchedNotRestored})
			continue
		}
		body, err := c.openSearched(ctx, row)
		if err != nil {
			log.WarnContext(ctx, "executor_session_unsearched", "turn_id", req.Turn.TurnID,
				"agent", req.Turn.AgentHandle, "searched_turn", row.Turn, "error", redact.Secrets(err.Error()))
			set.leftOut = append(set.leftOut, searchedLeftOut{turn: row.Turn, why: searchedUnreadable})
			continue
		}
		set.sessions = append(set.sessions, CarriedSession{Archive: archive, Body: body})
		set.bodies, left = append(set.bodies, body), left-plain
	}
	if len(rows) > 0 {
		log.InfoContext(ctx, "executor_sessions_searched", "turn_id", req.Turn.TurnID,
			"agent", req.Turn.AgentHandle, "handed", len(set.sessions), "left_out", set.leftOutLine(),
			"read_bound_met", len(rows) == executorkeep.SearchedMaxSessions)
	}
	return set
}

// leftOutLine names each session left out, its turn and why, for the launch's
// line: "" where none was.
func (s searchedSet) leftOutLine() string {
	parts := make([]string, 0, len(s.leftOut))
	for _, l := range s.leftOut {
		parts = append(parts, l.turn+": "+l.why)
	}
	return strings.Join(parts, "; ")
}

// searchable reports whether a session whose continuity under the launch's
// entry is c can be searched: a searched session is read, never resumed, so it
// sends no call on any route, and the rule that a carried session continues
// only under the entry it ran under ([EntryContinues]) binds it to nothing.
// Its harness, archive format and release bind it as they bind a continued one.
func searchable(c SessionContinuity) bool {
	return c.Continues || c.Loss == executorkeep.LossEntryChanged
}

// openSearched is row's session read whole once and opened again held to that
// read.
func (c *Coordinator) openSearched(ctx context.Context, row executorkeep.TurnRow) (io.ReadCloser, error) {
	fetched, err := c.fetchSession(ctx, row)
	if err != nil {
		return nil, err
	}
	return fetched.open(ctx, c.restore)
}
