package sandbox

import (
	"context"
	"errors"
	"io"
	"strings"
	"time"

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
// (executordomain.Reader.Searched, through the estate router's reads, at
// executordomain.SearchedRead's level), those that ended within ended, newest
// end first, each the sandbox's view of its row, with the turns its bound cut.
type SessionSearches interface {
	Searched(ctx context.Context, handle, conversationKey, harness string,
		ended executorkeep.SearchedEnds) (SearchedRows, error)
}

// SearchedRows is [SessionSearches]' answer: the rows, the turns of the heads
// past the read's bound, and how many conversations past those it left unread.
type SearchedRows struct {
	Rows      []executorkeep.TurnRow
	Cut       []string
	CutUnread int
}

// SearchedSession is one of the seat's other sessions a launch hands its run
// ([RunRequest.Searched]): its archive as its row names it, the turn that kept
// it, when that turn ended, and Open, which streams it held to the read the launch made of it whole,
// called once, as the runner writes it into the box; the runner closes it.
type SearchedSession struct {
	Archive SessionArchive
	Turn    string
	Ended   time.Time
	Open    func(ctx context.Context) (io.ReadCloser, error)
}

// searchedReadWait bounds a launch's first reads of the sessions it hands its
// run, all of them, before its harness starts ([Coordinator.searchedSessions]):
// [relaunchAskWait], fifteen seconds, for its reason: the frame holds
// the seat and a slot of the node's admission, and a searched session is no
// part of the turn's own work. One not read by then is left out, named
// [executorkeep.SearchedPastWait], and the run starts without it.
const searchedReadWait = relaunchAskWait

// searchedSet is what [Coordinator.searchedSessions] hands a run, and what its
// launch says of it ([executorkeep.SessionsSearched]); nil record where the
// runner searches no store.
type searchedSet struct {
	sessions []SearchedSession
	record   *executorkeep.SessionsSearched
}

// searchedSessions is the seat's other sessions a launch on runner hands its
// run ([RunRequest.Searched]): none where runner's harness searches no store
// or the turn has no conversation, and none, said, where the company keeps no
// session ([Coordinator.continuesNoKept]) or the log cannot be read. Each row
// is taken newest first while its plaintext fits what
// [executorkeep.SearchedPlainMaxBytes] leaves (one stating none counted at
// [executorkeep.SessionPlainMaxBytes]), its archive one runner restores (its
// entry aside, [searchable]), never the session continuing names; each read
// whole once, within [searchedReadWait] for them all, and opened again as the
// runner writes it, held to that read ([Coordinator.fetchSession]). One left
// out, the read's cut included, is named with why; the launch never fails on
// one.
func (c *Coordinator) searchedSessions(ctx context.Context, req LaunchRequest, runner Runner,
	continuing string) searchedSet {

	var set searchedSet
	searcher, searches := runner.(SessionSearcher)
	if c.searches == nil || !searches || !searcher.SearchesSessions() || req.Turn.ConversationKey == "" {
		return set
	}
	set.record = &executorkeep.SessionsSearched{}
	restorer, ok := runner.(SessionRestorer)
	if why := c.continuesNoKept(); why != "" || !ok {
		if !ok {
			why = "this node's " + runner.Name() + " runner restores no session"
		}
		set.record.Unsearched = why
		return set
	}
	ended := searcher.SearchedEnds(c.now())
	read, err := c.searches.Searched(ctx, req.Turn.AgentHandle, req.Turn.ConversationKey, runner.Name(), ended)
	if err != nil {
		set.record.Unsearched = unkeptReason("the executor log could not be read: " +
			redact.Secrets(err.Error()))
		return set
	}
	for _, turn := range read.Cut {
		set.leaveOut(executorkeep.SearchedLeftOut{Turn: turn, Why: executorkeep.SearchedPastBound})
	}
	set.record.CutUnread = read.CutUnread
	waiting, stop := context.WithTimeout(ctx, searchedReadWait)
	defer stop()
	// ONE ITS HARNESS HAS USED AS IT ENDED is not handed again, nor named: the
	// harness would skip it, and the launch would wait on its read. Where that
	// cannot be told each is handed.
	room := memorySpool{c: c}
	learned, err := searcher.LearnedSessions(waiting, req.Memory, room.spool, ended.After)
	room.release() // before the reads below ask for room of their own
	if err != nil {
		log.InfoContext(ctx, "executor_learned_sessions_unread", "turn_id", req.Turn.TurnID,
			"agent", req.Turn.AgentHandle, "error", redact.Secrets(err.Error()))
	}
	left := int64(executorkeep.SearchedPlainMaxBytes)
	for _, row := range read.Rows {
		if row.Object.Key.IsZero() || row.SessionID == continuing {
			continue
		}
		if at, used := learned[row.SessionID]; used && !row.EndedAt.Truncate(time.Second).After(at) {
			continue
		}
		out := executorkeep.SearchedLeftOut{Turn: row.Turn, Session: row.SessionID}
		plain := row.PlainBytes
		if plain <= 0 {
			plain = executorkeep.SessionPlainMaxBytes
		}
		archive := ArchiveOf(row)
		switch {
		case plain > left:
			out.Why = executorkeep.SearchedPastBudget
		case !searchable(restorer.RestoresUnder(archive, req.Entry)):
			out.Why = executorkeep.SearchedNotRestored
		case waiting.Err() != nil:
			out.Why = executorkeep.SearchedPastWait
		}
		if out.Why != "" {
			set.leaveOut(out)
			continue
		}
		fetched, fetchErr := c.fetchSession(waiting, row)
		switch {
		case fetchErr != nil && ctx.Err() == nil && errors.Is(waiting.Err(), context.DeadlineExceeded):
			out.Why = executorkeep.SearchedPastWait
		case fetchErr != nil:
			log.WarnContext(ctx, "executor_searched_session_unread", "turn_id", req.Turn.TurnID,
				"agent", req.Turn.AgentHandle, "searched_turn", row.Turn, "error", redact.Secrets(fetchErr.Error()))
			out.Why = executorkeep.SearchedUnreadable
		}
		if out.Why != "" {
			set.leaveOut(out)
			continue
		}
		set.sessions = append(set.sessions, SearchedSession{Archive: archive, Turn: row.Turn, Ended: row.EndedAt,
			Open: func(ctx context.Context) (io.ReadCloser, error) { return fetched.open(ctx, c.restore) }})
		left -= plain
	}
	set.record.Handed = len(set.sessions)
	return set
}

// leaveOut names one session the launch left out.
func (s *searchedSet) leaveOut(out executorkeep.SearchedLeftOut) {
	s.record.LeftOut = append(s.record.LeftOut, out)
}

// started is the launch's word on what it handed once its runner started the
// run: those the runner could not write into the box left out too
// ([RunHandle.SearchedNotWritten]). Nil where the runner searches no store.
func (s searchedSet) started(handle RunHandle) *executorkeep.SessionsSearched {
	if s.record == nil {
		return nil
	}
	record := *s.record
	record.LeftOut = append(record.LeftOut[:len(record.LeftOut):len(record.LeftOut)], handle.SearchedNotWritten...)
	record.Handed -= len(handle.SearchedNotWritten)
	return &record
}

// searchedLine names each session left out, its turn or session and why, for
// a node's log line: "" where none was.
func searchedLine(out []executorkeep.SearchedLeftOut) string {
	parts := make([]string, 0, len(out))
	for _, o := range out {
		name := o.Turn
		if name == "" {
			name = o.Session
		}
		parts = append(parts, name+": "+string(o.Why))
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
