package coord

import (
	"fmt"

	"github.com/crewlet/crewlet/internal/iam"
)

// WHAT THE FLEET'S SMALL RECORDS NAME: every bucket but the runs' and a few
// declared classes holds records of a few fields read at the read term, a
// small value ([SmallValueBytes], internal/coord/kv's holdings). Each text
// field such a record takes from its writer is bounded here, as the store
// encodes it (a byte JSON escapes counted as six), and every backend refuses
// one past its bound with [ErrValueTooLarge] before anything is written: each
// is an identifier, a word the engine chose or a record of those, which a cut
// would turn into one naming nothing, so it is refused, never cut.

// MaxLedgerDetailBytes is the most a completion's detail holds
// ([Ledger.Record]): the turn's id that did the work, a UUID; a short tag that
// says what became of it; or the first and the last run that left a message
// unanswered (internal/engine's givenBackKey), the widest: 431 bytes, with four
// turn ids and two of the longest logins. FIVE HUNDRED AND TWELVE holds that,
// and not one more turn id for each run, so internal/engine's test of the
// widest record fails before an ending does: one whose record is refused is
// tried again for ever, its seat's messages waiting.
const MaxLedgerDetailBytes = 512

// MaxSeenMarkBytes is the most a seen-through mark holds ([SeenMarks]): a
// state log position's token, a stream name of at most 64 bytes, a generation
// and a sequence (internal/statelog's Position.String), under a hundred.
const MaxSeenMarkBytes = 128

// MaxFollowReasonBytes is the most a follow's reason holds ([Follows.Follow]):
// a word of internal/notify's FollowReason, the longest a dozen bytes.
const MaxFollowReasonBytes = 64

// MaxApplyNameBytes is the most each name a node's apply status holds
// ([NodeApply]): the revisions it attempted, serves and boots, each a UUID the
// store minted, and its status, a word of internal/configplane's ApplyStatus.
const MaxApplyNameBytes = 64

// MaxSessionClaimPartBytes is the most each part of a session claim holds
// ([SessionClaim]): the session's id, held where a box names it to
// internal/executorkeep's SessionIDMaxBytes, which a test holds this to, and
// its run's turn and its job, each a UUID.
const MaxSessionClaimPartBytes = 128

// holdField refuses record's field holding value past max bytes as stored,
// with [ErrValueTooLarge] naming both and the size.
func holdField(record, field, value string, max int) error {
	if size := encodedText(value); size > max {
		return fmt.Errorf("%w: %s's %s of %d bytes as stored, past the %d it holds", ErrValueTooLarge,
			record, field, size, max)
	}
	return nil
}

// CheckLedgerDetail refuses a completion's detail past [MaxLedgerDetailBytes].
func CheckLedgerDetail(detail string) error {
	return holdField("a completion", "detail", detail, MaxLedgerDetailBytes)
}

// CheckSeenMark refuses a seen-through mark past [MaxSeenMarkBytes].
func CheckSeenMark(mark string) error {
	return holdField("a seen-through mark", "position", mark, MaxSeenMarkBytes)
}

// CheckFollowReason refuses a follow's reason past [MaxFollowReasonBytes].
func CheckFollowReason(reason string) error {
	return holdField("a follow", "reason", reason, MaxFollowReasonBytes)
}

// CheckCustodyNode refuses a custody claim's keeper past a node id's width,
// [MaxNodeIDBytes] as stored.
func CheckCustodyNode(node string) error {
	return holdField("a custody claim", "node", node, MaxNodeIDBytes)
}

// Check refuses a mailbox record whose handle is past a seat handle's width,
// [iam.MaxLogin] as stored, or that carries a stamp without its mark.
func (r MailboxRecord) Check() error {
	switch {
	case !r.Absent && !r.AbsentSince.IsZero():
		return fmt.Errorf("coord: a mailbox record carries an absence stamp without its mark")
	case !r.Retiring && !r.RetiringSince.IsZero():
		return fmt.Errorf("coord: a mailbox record carries a retirement stamp without its mark")
	}
	return holdField("a mailbox record", "handle", r.Handle, iam.MaxLogin)
}

// Check refuses an apply status whose revisions or status are past
// [MaxApplyNameBytes]. Its error is cut where it is written
// ([TruncateApplyError]), since it is a failure's words, not a name.
func (a NodeApply) Check() error {
	for _, f := range []struct{ field, value string }{
		{"revision", a.RevisionID}, {"serving revision", a.Serving}, {"boot revision", a.Boots},
		{"status", a.Status},
	} {
		if err := holdField("an apply status", f.field, f.value, MaxApplyNameBytes); err != nil {
			return err
		}
	}
	return nil
}
