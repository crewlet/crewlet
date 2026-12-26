package coord

import (
	"context"
	"errors"
	"time"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/objstore"
)

// A NOTICE MARK is that the company's identity issuer said a session of its own,
// or an account, is over (internal/api/authapi's notice.go), kept while a sign-in
// under way when it was said could still open a session anywhere.
//
// Here rather than on the identity log because it is what the whole company has
// to agree on NOW, for hours at most, about a sign-in no row knows of yet.

const (
	// NoticeFollowUp is how long a node goes on finishing an issuer's logout it
	// could not finish at once: internal/api/authapi's logoutFollowUp IS this
	// constant. A mark stands for all of it, so a session replaced elsewhere
	// before the follow-up closes it is still judged by the logout.
	NoticeFollowUp = time.Hour

	// SignInUnderWay is the longest one sign-in through the issuer takes from
	// its start to its session: two flights (at the issuer, then at the
	// company's own second factor) of ten minutes, each honoured up to a minute
	// late by the clocks of the nodes it starts and ends on.
	SignInUnderWay = 22 * time.Minute

	// NoticeMarkRetention is how long a mark stands after its last write, and so
	// its bucket's age: the two above, and the most the bucket's own clock may
	// jump when its leader changes (twice objstore.AssumedClockSkew, ADR-0201).
	// A mark that lapsed early would open the session the notice ended; one that
	// stands longer costs an unread record, since a sign-in begun after the
	// notice lives beside it.
	NoticeMarkRetention = NoticeFollowUp + SignInUnderWay + 2*objstore.AssumedClockSkew
)

// NoticeMarks holds, fleet-wide, when the issuer last said that what a key names
// is over. FAILS CLOSED: a caller that can't learn whether a mark stands opens no
// session.
//
// NO RELEASE, and no first-wins as a [Claims] claim has: a second notice about one
// account moves its mark forward, or a sign-in begun between the two would live.
type NoticeMarks interface {
	// MarkNotice records that a notice about key was taken at `at`, keeping the
	// later of it and what key holds. Either way the mark stands
	// [NoticeMarkRetention] from this write.
	MarkNotice(ctx context.Context, key string, at fleettime.Happened) error

	// NoticeMark is when the last notice about key was taken, and false where
	// none stands. THE BUCKET'S LEADER ANSWERS, never a replica: a sign-in reads
	// it after its session is recorded, and a mark a replica had not seen would
	// be the one written in between.
	NoticeMark(ctx context.Context, key string) (fleettime.Happened, bool, error)
}

// ValidateNoticeMark reports why a mark can't be written.
func ValidateNoticeMark(key string, at fleettime.Happened) error {
	switch {
	case key == "":
		return errors.New("coord: a notice mark needs what the notice named")
	case at.IsZero():
		return errors.New("coord: a notice mark needs when the notice was taken")
	}
	return nil
}
