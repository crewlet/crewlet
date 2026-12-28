package coord

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/objstore"
)

// AN ISSUER CHECK is what the fleet asks the company's identity issuer with
// whether one sign-in still stands there: its refresh token, sealed, and when the
// issuer last said yes (ADR-0185).
//
// Here rather than on the identity log, which would take a record per session and
// hour, and in a bucket of its own rather than the secret store, whose every read
// of the company's credentials would carry one row per session.

const (
	// IssuerCheckEvery is the longest a session goes unasked while its issuer
	// answers.
	IssuerCheckEvery = time.Hour

	// MaxIssuerGrace is the most a company may let a session go on past
	// [IssuerCheckEvery] while the issuer says nothing: a day, past which an
	// account closed there would stay open here for longer than an outage lasts.
	MaxIssuerGrace = 24 * time.Hour

	// IssuerCheckRetention is how long a check stands after its last write, and so
	// its bucket's age: the two above, and the most the bucket's own clock may jump
	// when its leader changes (twice objstore.AssumedClockSkew, ADR-0201). Shorter,
	// a check still in its grace would read as one never kept.
	IssuerCheckRetention = IssuerCheckEvery + MaxIssuerGrace + 2*objstore.AssumedClockSkew

	// MaxIssuerCheckSealed bounds the sealed token: internal/oidc's
	// MaxRefreshToken as an envelope writes it, with room for the key's id, and a
	// record inside [SmallValueBytes].
	MaxIssuerCheckSealed = 12 << 10
)

// IssuerCheck is one sign-in's record.
type IssuerCheck struct {
	// ID is the sign-in's own, which the rows of its sessions name, and the
	// record's key names.
	ID uuid.UUID `json:"-"`

	// Sealed is the refresh token to ask with next, sealed under the fleet keyring
	// and bound to ID.
	Sealed string `json:"sealed"`

	// Answered is when the issuer last said that the sign-in stands, read before it
	// was asked.
	Answered fleettime.Proved `json:"answered"`

	// LastsSeconds is how long the issuer says the token lives unused, zero where it
	// says nothing.
	LastsSeconds int64 `json:"lasts_seconds,omitempty"`

	// Version is the store's version of the record as it was read. Not on the wire.
	Version uint64 `json:"-"`
}

// Validate reports why a check can't be written.
func (c IssuerCheck) Validate() error {
	switch {
	case c.ID == uuid.Nil:
		return errNoIssuerCheckID
	case c.Sealed == "":
		return errors.New("coord: an issuer check needs its sealed token")
	case len(c.Sealed) > MaxIssuerCheckSealed:
		return fmt.Errorf("coord: an issuer check's sealed token is over %d bytes", MaxIssuerCheckSealed)
	case c.Answered.IsZero():
		return errors.New("coord: an issuer check needs when the issuer last answered")
	}
	return nil
}

// Validate reports why a pass can't be written.
func (p IssuerPass) Validate() error {
	if p.Finished.IsZero() {
		return errors.New("coord: a pass over the issuer's sign-ins needs when it began")
	}
	return nil
}

var errNoIssuerCheckID = errors.New("coord: an issuer check needs its sign-in's id")

// IssuerCheckClass is the key class a check is filed under.
const IssuerCheckClass = "issuer_check"

// IssuerCheckKey is the key of the check of the sign-in id names.
func IssuerCheckKey(id string) string { return DocumentKey(IssuerCheckClass, id) }

// IssuerCheckEntryOf recovers a check's id from its key, false for a key no check is
// filed under.
func IssuerCheckEntryOf(key string) (string, bool) {
	segments, ok := DocumentSegments(key)
	if !ok || len(segments) != 2 || segments[0] != IssuerCheckClass {
		return "", false
	}
	id, err := uuid.Parse(segments[1])
	return segments[1], err == nil && id != uuid.Nil && id.String() == segments[1]
}

// IssuerPassClass is the key class the last finished pass is filed under, one record.
const IssuerPassClass = "issuer_pass"

// IssuerPassKey is that record's key.
func IssuerPassKey() string { return DocumentKey(IssuerPassClass, "last") }

// IssuerPass is the last pass over every sign-in through the issuer that finished:
// what tells the nodes that somebody still asks. It goes with its bucket's age, which
// is longer than anything stands on it.
type IssuerPass struct {
	// Finished is when it began, so everything it judged was judged later.
	Finished fleettime.Proved `json:"finished"`
}

// IssuerChecks holds the fleet's checks.
//
// FALSE MEANS DEFINITELY NO SUCH RECORD; a store that can't be reached is an error,
// and a caller ends no session on one. EVERY REWRITE NAMES THE VERSION READ: a
// token the issuer rotated is spent once used, so a late writer would put a spent
// one back.
type IssuerChecks interface {
	// IssuerCheck reads one check from the bucket's leader, never a replica, which
	// could answer a token already spent.
	IssuerCheck(ctx context.Context, id uuid.UUID) (IssuerCheck, bool, error)
	// ListIssuerChecks returns every check, ordered by id, but for one that doesn't
	// decode, which [IssuerChecks.IssuerCheck] answers as an error.
	ListIssuerChecks(ctx context.Context) ([]IssuerCheck, error)
	// CreateIssuerCheck writes a new sign-in's check, false where its id has one.
	CreateIssuerCheck(ctx context.Context, c IssuerCheck) (IssuerCheck, bool, error)
	// UpdateIssuerCheck writes a check at the version it was read at, false where it
	// moved or is gone. The check stands [IssuerCheckRetention] from this write.
	UpdateIssuerCheck(ctx context.Context, c IssuerCheck) (IssuerCheck, bool, error)
	// DeleteIssuerCheck removes a check at a version, false as above.
	DeleteIssuerCheck(ctx context.Context, id uuid.UUID, version uint64) (bool, error)

	// IssuerPass reads the last finished pass, false where there is definitely none.
	IssuerPass(ctx context.Context) (IssuerPass, bool, error)
	// PutIssuerPass keeps p in place of the last. Two holders at a hand-over may write
	// theirs in either order, which are minutes apart.
	PutIssuerPass(ctx context.Context, p IssuerPass) error
}
