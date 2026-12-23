package builtin

import (
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/gitlet"
	"github.com/crewlet/crewlet/internal/named"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/tools"
)

// commit records on the turn's write record the change a write committed and
// the records it created or wrote, each named as a wake about it names it
// ([types.WrittenRecord]), which a running run's router reads (ADR-3065): a
// record appended (applied or pending), never one nobody heard back from.
func commit(turn *turnctx.Turn, outcome statelog.Outcome, change types.CommittedChange,
	wrote ...types.WrittenRecord) {

	if turn == nil {
		return
	}
	switch outcome {
	case statelog.OutcomeApplied, statelog.OutcomePending:
		turn.Written.Commit(change)
		turn.Written.Wrote(wrote...)
	}
}

// posting marks the answer it is handed, where its write landed, as having put
// words on on ([tools.Result.Posted]): what every tool that posts a comment or
// a message answers through.
func posting(on named.Ref, words string) func(tools.Result, error) (tools.Result, error) {
	return func(r tools.Result, err error) (tools.Result, error) {
		if err == nil && !r.Failed {
			r.Posted = tools.Posted{On: on, Words: words}
		}
		return r, err
	}
}

// changeRecord is the record a write to change id wrote, named as every wake
// about the change is stamped ([gitlet.ChangeConversation]).
func changeRecord(id string) types.WrittenRecord {
	return types.ConversationWritten(gitlet.ChangeConversation(id))
}

// conversed is the change a write to a change's conversation is: a comment is
// words, a review moves the change, and the rest commit nothing of the turn's.
func conversed(w gitlet.ConversationWrite) types.CommittedChange {
	switch {
	case w.Review != nil:
		return types.CommittedCode
	case w.Comment != nil:
		return types.CommittedComment
	}
	return ""
}
