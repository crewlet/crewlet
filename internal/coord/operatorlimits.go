package coord

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/words"
)

// THE LIMITS WHATEVER RUNS THE ENGINE SET: one record for the whole company,
// written only through the operate grant (internal/api's operate.go) and read
// where each limit is enforced. The whole company agrees on it, since any node
// may take the write a limit refuses. Every write is at the version it read,
// so two operate calls racing never both win.

// OperatorLimits is the company's operator-set limits. A nil limit sets none.
type OperatorLimits struct {
	// MaxPeople is the most people the company holds: persons at every
	// stage and open invitations together.
	MaxPeople *int `json:"max_people,omitempty"`

	// MaxAgentSeats is the most agent seats the company document declares.
	MaxAgentSeats *int `json:"max_agent_seats,omitempty"`

	// MaxStorageBytes is the most bytes the company's files take in the
	// object store, counted from the rows that name them ([StorageCount]).
	MaxStorageBytes *int64 `json:"max_storage_bytes,omitempty"`

	// StorageCountsBackups counts the company's backups against
	// MaxStorageBytes too, as their takers measured them.
	StorageCountsBackups bool `json:"storage_counts_backups,omitempty"`

	// Notices is what whatever runs the engine tells the company's members,
	// at most [MaxOperatorNotices], each id once ([OperatorNotice]).
	Notices []OperatorNotice `json:"notices,omitempty"`

	// Hold, where set, holds the whole company: no new turn starts on any
	// node while running ones finish ([OperatorHold]). Nil holds nothing.
	Hold *OperatorHold `json:"hold,omitempty"`

	// Withheld is the features whatever runs the engine withholds from the
	// company, each once, in the order of [Features]; every use of one is
	// refused ([FeatureWithheldError]).
	Withheld []Feature `json:"withheld,omitempty"`

	// PlanPage is the https address of the page where the company's plan
	// is changed, which a refusal of a withheld feature links to with what
	// was asked ([PlanLink]); empty sets none.
	PlanPage string `json:"plan_page,omitempty"`

	// SetAt is when the limits were written.
	SetAt time.Time `json:"set_at"`

	// Version is the store's version of the record as it was read. Not on
	// the wire.
	Version uint64 `json:"-"`
}

// UTC is l with every instant it holds in UTC, as the store keeps them.
func (l OperatorLimits) UTC() OperatorLimits {
	l.SetAt = l.SetAt.UTC()
	l.Notices = slices.Clone(l.Notices)
	l.Withheld = slices.Clone(l.Withheld)
	for i, n := range l.Notices {
		if n.EndsAt != nil {
			at := n.EndsAt.UTC()
			l.Notices[i].EndsAt = &at
		}
	}
	if l.Hold != nil {
		h := *l.Hold
		h.Since = h.Since.UTC()
		l.Hold = &h
	}
	return l
}

// Held reports whether the limits hold the company.
func (l OperatorLimits) Held() bool { return l.Hold != nil }

// MaxOperatorLimit bounds every limit: past a million people or seats the
// number is a unit mistake, never a company.
const MaxOperatorLimit = 1_000_000

// MaxStorageLimit bounds the storage limit: past a pebibyte the number is a
// unit mistake, never a company's files.
const MaxStorageLimit int64 = 1 << 50

// Validate refuses limits no company could be held to: a people limit below
// one (nobody could ever be invited, the company's own administrators
// included) and any limit past [MaxOperatorLimit].
func (l OperatorLimits) Validate() error {
	switch {
	case l.MaxPeople != nil && (*l.MaxPeople < 1 || *l.MaxPeople > MaxOperatorLimit):
		return fmt.Errorf("%w: max_people is %d, and it is 1 to %d", ErrInvalidOperatorLimits,
			*l.MaxPeople, MaxOperatorLimit)
	case l.MaxAgentSeats != nil && (*l.MaxAgentSeats < 0 || *l.MaxAgentSeats > MaxOperatorLimit):
		return fmt.Errorf("%w: max_agent_seats is %d, and it is 0 to %d", ErrInvalidOperatorLimits,
			*l.MaxAgentSeats, MaxOperatorLimit)
	case l.MaxStorageBytes != nil && (*l.MaxStorageBytes < 0 || *l.MaxStorageBytes > MaxStorageLimit):
		return fmt.Errorf("%w: max_storage_bytes is %d, and it is 0 to %d", ErrInvalidOperatorLimits,
			*l.MaxStorageBytes, MaxStorageLimit)
	case l.SetAt.IsZero():
		return fmt.Errorf("%w: they need when they were set", ErrInvalidOperatorLimits)
	case len(l.Notices) > MaxOperatorNotices:
		return fmt.Errorf("%w: %d notices, and at most %d are held", ErrInvalidOperatorLimits,
			len(l.Notices), MaxOperatorNotices)
	case l.Hold != nil && !l.Hold.Reason.Valid():
		return fmt.Errorf("%w: hold reason %q is not %s", ErrInvalidOperatorLimits, l.Hold.Reason,
			words.Or(NoticeKinds))
	case l.Hold != nil && l.Hold.Since.IsZero():
		return fmt.Errorf("%w: a hold needs when it began", ErrInvalidOperatorLimits)
	}
	if err := validateWithheld(l.Withheld); err != nil {
		return fmt.Errorf("%w: withheld: %w", ErrInvalidOperatorLimits, err)
	}
	if err := validatePlanPage(l.PlanPage); err != nil {
		return fmt.Errorf("%w: plan_page %w", ErrInvalidOperatorLimits, err)
	}
	for i, n := range l.Notices {
		if err := n.validate(); err != nil {
			return fmt.Errorf("%w: notices[%d]: %w", ErrInvalidOperatorLimits, i, err)
		}
		if slices.ContainsFunc(l.Notices[:i], func(o OperatorNotice) bool { return o.ID == n.ID }) {
			return fmt.Errorf("%w: notices[%d]: id %q is used twice", ErrInvalidOperatorLimits, i, n.ID)
		}
	}
	return nil
}

// OperatorHold is the company held by whatever runs the engine (a declined
// card, a spending limit reached, maintenance): every node admits no new turn
// while it is set, and running turns end normally. Lifting it resumes
// admission. ADR-0205 holds the decision.
type OperatorHold struct {
	// Reason is why, in the closed set a notice's kind is drawn from, so the
	// notice that tells the members carries the same word. The engine's
	// refusals name it; the words a member reads are the notice's.
	Reason NoticeKind `json:"reason"`

	// Since is when the company was first held, kept by every write that
	// keeps the hold.
	Since time.Time `json:"since"`
}

// OperatorNotice is one notice whatever runs the engine sets on the company
// (a maintenance window, a limit reached, a billing problem), shown to every
// member while it is open. Written only with the limits, read off the record:
// it ends when its end passes or a write removes it, and nobody answers it.
type OperatorNotice struct {
	// ID is the writer's key for it: 1 to [MaxNoticeIDBytes] of lowercase
	// letters, digits, `_` and `-`.
	ID string `json:"id"`

	Kind     NoticeKind     `json:"kind"`
	Severity NoticeSeverity `json:"severity"`

	// Title is one line, at most [MaxNoticeTitleBytes] as stored; Body the
	// sentences under it, at most [MaxNoticeBodyBytes], and may be empty.
	Title string `json:"title" untrusted:"name"`
	Body  string `json:"body,omitempty" untrusted:"fence"`

	// EndsAt is when the notice closes, nil for one open until removed.
	//
	//fleettime:local an announced end shapes only what people see (fleettime's package doc).
	EndsAt *time.Time `json:"ends_at,omitempty"`
}

// The bounds on a notice. SIX AT MOST, each at its widest, keep the record a
// small value ([SmallValueBytes]) with room for the limits beside them; a
// deployment telling its members more than six things at once tells them none.
const (
	MaxOperatorNotices  = 6
	MaxNoticeIDBytes    = 64
	MaxNoticeTitleBytes = 200
	MaxNoticeBodyBytes  = 1000
)

// noticeID is the grammar of a notice's id.
var noticeID = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[a-z0-9_-]+$`) })

// validate refuses a notice no member could be shown.
func (n OperatorNotice) validate() error {
	switch {
	case len(n.ID) == 0 || len(n.ID) > MaxNoticeIDBytes || !noticeID().MatchString(n.ID):
		return fmt.Errorf("id %q is 1 to %d of a-z, 0-9, _ and -", n.ID, MaxNoticeIDBytes)
	case !n.Kind.Valid():
		return fmt.Errorf("kind %q is not %s", n.Kind, words.Or(NoticeKinds))
	case !n.Severity.Valid():
		return fmt.Errorf("severity %q is not %s", n.Severity, words.Or(NoticeSeverities))
	case strings.TrimSpace(n.Title) == "" || strings.ContainsAny(n.Title, "\r\n"):
		return errors.New("title is one line of text")
	case TextBytes(n.Title) > MaxNoticeTitleBytes:
		return fmt.Errorf("title takes %d bytes stored, and at most %d", TextBytes(n.Title), MaxNoticeTitleBytes)
	case TextBytes(n.Body) > MaxNoticeBodyBytes:
		return fmt.Errorf("body takes %d bytes stored, and at most %d", TextBytes(n.Body), MaxNoticeBodyBytes)
	}
	return nil
}

// OpenAt reports whether the notice is shown at now: it has no end, or its
// end is still ahead.
func (n OperatorNotice) OpenAt(now time.Time) bool { return n.EndsAt == nil || n.EndsAt.After(now) }

// NoticeKind is what a notice is about.
type NoticeKind string

// The kinds.
const (
	NoticeMaintenance NoticeKind = "maintenance"
	NoticeLimit       NoticeKind = "limit"
	NoticeBilling     NoticeKind = "billing"
	NoticeGeneral     NoticeKind = "general"
)

// NoticeKinds is the closed set.
var NoticeKinds = []NoticeKind{NoticeMaintenance, NoticeLimit, NoticeBilling, NoticeGeneral}

// Valid reports whether k is one of [NoticeKinds].
func (k NoticeKind) Valid() bool { return slices.Contains(NoticeKinds, k) }

// NoticeSeverity is how strongly a notice is drawn, from the least.
type NoticeSeverity string

// The severities.
const (
	NoticeInfo     NoticeSeverity = "info"
	NoticeWarning  NoticeSeverity = "warning"
	NoticeCritical NoticeSeverity = "critical"
)

// NoticeSeverities is the closed set, from the least.
var NoticeSeverities = []NoticeSeverity{NoticeInfo, NoticeWarning, NoticeCritical}

// Valid reports whether s is one of [NoticeSeverities].
func (s NoticeSeverity) Valid() bool { return slices.Contains(NoticeSeverities, s) }

// ErrInvalidOperatorLimits refuses limits [OperatorLimits.Validate] refuses.
var ErrInvalidOperatorLimits = errors.New("coord: operator limits were refused")

// OperatorLimitsClass is the record's class in the positions register.
const OperatorLimitsClass = "operator_limits"

// operatorLimitsEntry is the one entry the class holds.
const operatorLimitsEntry = "company"

// OperatorLimitsKey is the record's key.
func OperatorLimitsKey() string { return OperatorLimitsEntryKey(operatorLimitsEntry) }

// OperatorLimitsEntryKey spells an entry's key in the class, whose one entry
// [OperatorLimitsKey] names.
func OperatorLimitsEntryKey(entry string) string { return DocumentKey(OperatorLimitsClass, entry) }

// OperatorLimitsEntryOf names the entry a key holds, false for any other key.
func OperatorLimitsEntryOf(key string) (string, bool) {
	entry, ok := serverOf(OperatorLimitsClass, key)
	return entry, ok && entry == operatorLimitsEntry
}

// OperatorLimitsRecords is the company's one record of operator limits.
//
// Every read RAISES rather than answering empty when the store cannot be read:
// "no limits set" and "could not read them" are two facts, and the first lets
// a write through that the second must not.
type OperatorLimitsRecords interface {
	// OperatorLimits reads the record, false where none was ever written.
	OperatorLimits(ctx context.Context) (OperatorLimits, bool, error)

	// SetOperatorLimits writes l at the version it was read at (0: none
	// written yet), and reports false, writing nothing, where another
	// write moved it first.
	SetOperatorLimits(ctx context.Context, l OperatorLimits) (OperatorLimits, bool, error)
}

// OperatorLimitsUpdate is one answer of [OperatorLimitsWatch]: the record as
// it stands, or the marker.
type OperatorLimitsUpdate struct {
	// Limits is the record, nil where none was ever written (or on the
	// marker).
	Limits *OperatorLimits

	// Current marks the end of what existed when the watch started; every
	// update after it is a change. Before it, no record means none is set.
	Current bool
}

// OperatorLimitsWatch streams the limits record, so every node holds a copy
// of what it enforces at every turn (the company's hold): the record as it
// stands, the marker, then every write. The channel closes when ctx ends or
// the watch stops hearing the store.
type OperatorLimitsWatch interface {
	WatchOperatorLimits(ctx context.Context) (<-chan OperatorLimitsUpdate, error)
}
