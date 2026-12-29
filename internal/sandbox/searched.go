package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/redact"
)

// A HARNESS THAT SEARCHES ITS OWN STORE (Hermes Agent's session_search, Qwen
// Code's dream) finds there the seat's other sessions beside the one its run
// continues, whoever each turn worked for, but for those that hold an email its
// turn may not see: internal/executorkeep's "A harness searches the seat's
// other sessions" has why.

// SessionSearches answers the seat's other sessions a harness searching its
// own store is handed beside the one a launch of conversationKey continues:
// the heads of its other conversations harness kept within kept
// (executordomain.Reader.Searched, through the estate router's reads, at
// executordomain.SearchedRead's level), newest end first, each the sandbox's
// view of its row, with the turns its bound cut. NONE THAT HOLDS AN EMAIL sight
// does not see, nor a word of one: neither among the rows nor the cut.
type SessionSearches interface {
	Searched(ctx context.Context, handle, conversationKey, harness string,
		kept executorkeep.SearchedKept, sight executorkeep.EmailSight) (SearchedRows, error)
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
// it, when it was kept, and Open, which streams it held to the read the launch
// made of it whole, called once, as the runner writes it into the box; the
// runner closes it.
type SearchedSession struct {
	Archive SessionArchive
	Turn    string
	Kept    time.Time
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

	// emails is what the sessions hold of the agent's emails.
	emails executorkeep.EmailHeld
}

// searchedSessions is the seat's other sessions a launch on runner hands its
// run, started on memory: those its harness searches now ([SessionSearcher]),
// and none, said, where the company keeps no session ([Coordinator.continuesNoKept]),
// it searches none or too few, or the log cannot be read. Each row is taken newest
// first while its plaintext fits [executorkeep.SearchedPlainMaxBytes] (one stating none
// counted at [executorkeep.SessionPlainMaxBytes]), never the session continuing names;
// each read whole once, within [searchedReadWait] for them all, and opened again as the
// runner writes it, held to that read ([Coordinator.fetchSession]). One left out, the
// read's cut included, is named with why; the launch never fails on one. One that holds
// an email the turn does not see is no session of the seat's here, and what the others
// hold the run's row says before its harness starts ([Coordinator.holdSearched]).
func (c *Coordinator) searchedSessions(ctx context.Context, req LaunchRequest, runner Runner,
	memory *HarnessMemory, continuing string) searchedSet {

	var set searchedSet
	searcher, ok := runner.(SessionSearcher)
	if c.searches == nil || !ok || req.Turn.ConversationKey == "" {
		return set
	}
	search, searches := searcher.SessionSearch(memory, req.Spec.Env, continuing, c.now())
	if !searches {
		return set
	}
	set.record = &executorkeep.SessionsSearched{}
	why := c.continuesNoKept()
	if why == "" {
		why = search.None
	}
	if why != "" {
		set.record.Unsearched = why
		return set
	}
	sight := req.searchedSight(search)
	list := func(ctx context.Context, kept executorkeep.SearchedKept) (SearchedRows, error) {
		return c.searches.Searched(ctx, req.Turn.AgentHandle, req.Turn.ConversationKey, runner.Name(), kept, sight)
	}
	first, err := list(ctx, search.Kept)
	if err != nil {
		set.record.Unsearched = unkeptReason("the executor log could not be read: " +
			redact.Secrets(err.Error()))
		return set
	}
	waiting, stop := context.WithTimeout(ctx, searchedReadWait)
	defer stop()
	read := c.unusedSessions(ctx, waiting, req.Turn, searcher, list, search.Kept, first, memory, continuing)
	rows := read.Rows
	if n := searchable(searcher, rows); n < search.Fewest {
		set.record.Unsearched = tooFew(runner, search, n)
		return set
	}
	for _, turn := range read.Cut {
		set.leaveOut(executorkeep.SearchedLeftOut{Turn: turn, Why: executorkeep.SearchedPastBound})
	}
	set.record.CutUnread = read.CutUnread
	left := int64(executorkeep.SearchedPlainMaxBytes)
	for _, row := range rows {
		out := executorkeep.SearchedLeftOut{Turn: row.Turn, Session: row.SessionID}
		plain, archive := plainOf(row), ArchiveOf(row)
		switch {
		case plain > left:
			out.Why = executorkeep.SearchedPastBudget
		case !searcher.TakesSearched(archive):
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
		set.sessions = append(set.sessions, SearchedSession{Archive: archive, Turn: row.Turn, Kept: keptAt(row),
			Open: func(ctx context.Context) (io.ReadCloser, error) { return fetched.open(ctx, c.restore) }})
		set.emails = set.emails.With(row.Emails)
		left -= plain
	}
	// JUDGED AGAIN on what was read: handed fewer, the harness searches none.
	// NOT REMEMBERED: a seat with the fewest and one of them unreadable has the
	// others read at each launch until it keeps another, which costs those reads
	// and no answer.
	if n := len(set.sessions); n < search.Fewest {
		set.sessions = nil
		set.record.Unsearched = tooFew(runner, search, n)
	}
	c.holdSearched(ctx, req.Turn, &set)
	set.record.Handed = len(set.sessions)
	return set
}

// searchedSight is which of the agent's emails its launch's harness may find in
// the sessions it searches: none where it writes notes for later turns out of
// them ([SessionSearch.ForLater]), nor where the launch does not say.
func (r LaunchRequest) searchedSight(search SessionSearch) executorkeep.EmailSight {
	if search.ForLater || r.Turn.EmailSight.IsZero() {
		return executorkeep.EmailSight{Scope: executorkeep.EmailsNone}
	}
	return r.Turn.EmailSight
}

// holdSearched says on turn's row what set's sessions hold of the agent's emails,
// BEFORE ITS HARNESS CAN READ ONE: the session this run leaves has their words
// too, and without the mark a later turn that may not see them would be shown
// it. Where the row cannot say so none is handed.
func (c *Coordinator) holdSearched(ctx context.Context, turn TurnRef, set *searchedSet) {
	if len(set.sessions) == 0 || set.emails == executorkeep.EmailNone {
		return
	}
	if _, err := c.pending.HoldEmails(ctx, turn.TurnID, set.emails); err != nil {
		log.WarnContext(ctx, "executor_searched_emails_unheld", "turn_id", turn.TurnID, "agent", turn.AgentHandle,
			"error", redact.Secrets(err.Error()),
			"detail", "the run's row could not say that the sessions to search hold emails, so it is handed none")
		set.sessions, set.emails = nil, executorkeep.EmailNone
		set.record.Unsearched = unkeptReason("the run's row could not say that they hold emails: " + redact.Secrets(err.Error()))
	}
}

// unusedSessions is the seat's other sessions the log holds within kept, the
// newest [executorkeep.SearchedMaxSessions] of them, but the one continuing
// names and ONES THEIR HARNESS HAS USED as they were kept
// ([SessionSearcher].LearnedSessions): it would skip each, and the launch would
// wait on its read. The log bounds what it answers before it knows of those, so
// where a read cut some it is asked again for what was kept before, by list, as
// far as waiting lasts: else a seat with that many used would be handed none
// older. Where the used cannot be told each is handed.
func (c *Coordinator) unusedSessions(ctx, waiting context.Context, turn TurnRef, searcher SessionSearcher,
	list func(context.Context, executorkeep.SearchedKept) (SearchedRows, error), kept executorkeep.SearchedKept,
	read SearchedRows, memory *HarnessMemory, continuing string) SearchedRows {

	room := memorySpool{c: c}
	learned, err := searcher.LearnedSessions(waiting, memory, room.spool, kept.After)
	room.release() // before the sessions' own reads ask for room
	if err != nil {
		log.InfoContext(ctx, "executor_learned_sessions_unread", "turn_id", turn.TurnID,
			"agent", turn.AgentHandle, "error", redact.Secrets(err.Error()))
	}
	var out SearchedRows
	seen := map[string]bool{}
	for {
		used, fresh, oldest := 0, 0, time.Time{}
		for _, row := range read.Rows {
			at := keptAt(row)
			// JUDGED HERE TOO: a data node of an older build answers whenever kept,
			// and then what it cut, each ended before one too old, is no session
			// asked for.
			if !kept.After.IsZero() && !at.After(kept.After) {
				read.Cut, read.CutUnread = nil, 0
				continue
			}
			if seen[row.Turn] {
				used++ // the one the page before ended at
				continue
			}
			if !kept.Holds(row.CapturedAt, row.EndedAt) || row.Object.Key.IsZero() ||
				row.SessionID == continuing {
				continue
			}
			seen[row.Turn] = true
			fresh++
			if oldest.IsZero() || at.Before(oldest) {
				oldest = at
			}
			if last, is := learned[row.SessionID]; is && !at.Truncate(time.Second).After(last) {
				used++
				continue
			}
			out.Rows = append(out.Rows, row)
		}
		out.Cut, out.CutUnread = read.Cut, read.CutUnread
		if used == 0 || fresh == 0 || len(read.Cut) == 0 || len(out.Rows) >= executorkeep.SearchedMaxSessions {
			return out.bounded()
		}
		older := executorkeep.SearchedKept{After: kept.After, Before: oldest}
		if read, err = list(waiting, older); err != nil {
			log.InfoContext(ctx, "executor_older_sessions_unread", "turn_id", turn.TurnID,
				"agent", turn.AgentHandle, "error", redact.Secrets(err.Error()))
			return out.bounded()
		}
	}
}

// bounded is r at one read's bounds, the turns past them cut, then unread.
func (r SearchedRows) bounded() SearchedRows {
	const most = executorkeep.SearchedMaxSessions
	if len(r.Rows) > most {
		var past []string
		for _, row := range r.Rows[most:] {
			past = append(past, row.Turn)
		}
		r.Rows, r.Cut = r.Rows[:most], append(past, r.Cut...)
	}
	if len(r.Cut) > most {
		r.CutUnread += len(r.Cut) - most
		r.Cut = r.Cut[:most]
	}
	return r
}

// keptAt is when row's session was kept for a search: the later of its capture
// and its turn's end (executordomain's Reader.Searched).
func keptAt(row executorkeep.TurnRow) time.Time {
	if row.EndedAt.After(row.CapturedAt) {
		return row.EndedAt
	}
	return row.CapturedAt
}

// plainOf is what row's session takes of [executorkeep.SearchedPlainMaxBytes]:
// one stating no size counts at its bound.
func plainOf(row executorkeep.TurnRow) int64 {
	if row.PlainBytes <= 0 {
		return executorkeep.SessionPlainMaxBytes
	}
	return row.PlainBytes
}

// searchable is how many of rows a launch hands if each is read: those
// searcher takes that fit [executorkeep.SearchedPlainMaxBytes], counted before
// any is, so a harness that would search none of them costs no read.
func searchable(searcher SessionSearcher, rows []executorkeep.TurnRow) (n int) {
	left := int64(executorkeep.SearchedPlainMaxBytes)
	for _, row := range rows {
		if plain := plainOf(row); plain <= left && searcher.TakesSearched(ArchiveOf(row)) {
			left -= plain
			n++
		}
	}
	return n
}

// tooFew is why a launch hands none of n sessions, below search's fewest.
func tooFew(runner Runner, search SessionSearch, n int) string {
	since := ""
	if !search.Kept.After.IsZero() {
		since = " kept since " + search.Kept.After.UTC().Format(time.RFC3339)
	}
	return fmt.Sprintf("%s searches the seat's earlier sessions once %d%s can be handed to it, and %d can",
		runner.Name(), search.Fewest, since, n)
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

// sessionsRead is who req's run reads the words of from its start, for its
// memory's provenance: the senders that woke its turn, and, where it was handed
// any session, the seat, as read_session names what one holds
// ([provenance.ExecutorSession], whose trust the memory's record does not
// keep). Its harness's search answers inside the
// harness, so no bridge sees what the run read of one.
func sessionsRead(req LaunchRequest, searched *executorkeep.SessionsSearched) []provenance.Author {
	if searched == nil || searched.Handed == 0 {
		return req.MemoryAuthors
	}
	return slices.Concat(req.MemoryAuthors, provenance.ExecutorSession(req.Turn.AgentHandle).Authors)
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
