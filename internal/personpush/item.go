package personpush

import (
	"errors"
	"slices"
	"time"
)

// Source is the part of the engine an item was read from.
type Source string

// The sources.
const (
	// SourceAsks is the tracker's questions put to the person.
	SourceAsks Source = "asks"
	// SourceRuns is the agents' runs parked on a question or an approval.
	SourceRuns Source = "runs"
	// SourceWork is the tracker's notices.
	SourceWork Source = "work"
	// SourceCode is Gitlet's notices of changes.
	SourceCode Source = "code"
	// SourceArtifacts is the notices of comments on artifacts.
	SourceArtifacts Source = "artifacts"
	// SourceChat is the engine's own chat.
	SourceChat Source = "chat"
	// SourceAtlas is what the atlas was told since that contradicts them.
	SourceAtlas Source = "atlas"
	// SourceBudgets is the token limits that stopped somebody.
	SourceBudgets Source = "budgets"
	// SourcePlatform is what the engine tells its administrators.
	SourcePlatform Source = "platform"
)

// Sources is every source.
func Sources() []Source {
	return []Source{SourceAsks, SourceRuns, SourceWork, SourceCode, SourceArtifacts, SourceChat, SourceAtlas,
		SourceBudgets, SourcePlatform}
}

// Valid reports a source this build knows.
func (s Source) Valid() bool { return slices.Contains(Sources(), s) }

// Group is which of a person's switches an item is told under.
type Group string

// The groups.
const (
	// GroupNeedsYou is what waits on something only they do.
	GroupNeedsYou Group = "needs_you"
	// GroupMessages is what somebody said to them.
	GroupMessages Group = "messages"
	// GroupFinished is work they asked for, own or wrote that ended.
	GroupFinished Group = "finished"
)

// Groups is every group.
func Groups() []Group { return []Group{GroupNeedsYou, GroupMessages, GroupFinished} }

// Valid reports a group this build knows.
func (g Group) Valid() bool { return slices.Contains(Groups(), g) }

// Item is one thing waiting on a person, as a notification says it.
type Item struct {
	Source Source
	// ID names the thing within its source, the same at every read of it.
	ID    string
	Group Group
	// At is when it came to wait on them, later each time it has something new
	// to say. ZERO WHERE ITS SOURCE CANNOT SAY: most conditions are dated by
	// when they began or were last seen, never by when they became this
	// person's to act on.
	At time.Time
	// Mark rises when an undated thing has something new to say, and is
	// otherwise the same at every read.
	Mark int64

	// Title is who and about what, one line; Text what they said, or what to
	// do about it, empty where the title says it all.
	Title string `untrusted:"name"`
	Text  string `untrusted:"fence"`

	// Open is the dashboard address a press on it opens, from its `#/` on.
	Open string
}

// Key is the item's identity among everything waiting on one person, which a
// device replaces an earlier notification of the same thing by.
func (i Item) Key() string { return string(i.Source) + ":" + i.ID }

// Waits is what waits on one person.
type Waits struct {
	Items []Item
	// Partial is each source something may wait in that Items leaves out.
	Partial []Partial
}

// Partial is a source that did not answer whole.
type Partial struct {
	Source Source
	// Err is why it could not be read; nil where it answered as much as it
	// answers at once and holds more.
	Err error
}

// ErrLeftOut is a source the reader was asked to leave out.
var ErrLeftOut = errors.New("personpush: left out of this read")

// Whole reports whether everything src holds for the person is in w.Items, so
// that what is missing from them no longer waits.
func (w Waits) Whole(src Source) bool {
	return !slices.ContainsFunc(w.Partial, func(p Partial) bool { return p.Source == src })
}

// Answered reports whether src was read, whole or not.
func (w Waits) Answered(src Source) bool {
	return !slices.ContainsFunc(w.Partial, func(p Partial) bool { return p.Source == src && p.Err != nil })
}
