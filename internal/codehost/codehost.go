// Package codehost is a company's code host in words that no host owns: its
// repositories, and the changes proposed to them, which GitHub calls pull
// requests and GitLab merge requests.
//
// The engine reads a host to settle a task that waits on a change, to preview a
// link, to decide a merge or a deployment, and to offer a rule the names it can
// hold, all of it through [Hosts]. What a host has to be for that is [Service],
// and nothing else in the engine knows which host it is.
//
// # Whose repository, and which change
//
// A company names the owners its code is under at each host, or a repository by
// its whole path, and nothing is read of any other ([Repository.Under]): an address in a chat or a
// task would else have the company's credentials read somebody else's code. No
// host tells two repositories apart by case, so names are compared without it,
// and the tracker keeps a change under its page in lower case ([Change.Ref]).
//
// # Accounts
//
// A [Service] names whoever opened, reviewed or reported something as the host
// does. [Hosts.Read] names those who are the company's agents by their handles.
//
// # A check
//
// [Checks.Judge] is the one rule that makes a result out of what a branch requires
// and what was reported on a commit. AN AGENT NEVER REPORTS ITS OWN CHANGE AS
// PASSING: its account may post any check on its own commit, so whoever reads the
// reports leaves out those of the company's agents.
package codehost

import (
	"errors"
	"slices"
	"strings"
	"time"
)

// Host is one of the company's code hosts.
type Host struct {
	// Connection is the company's connection to it, and Title what a person calls it.
	Connection string
	Title      string

	// Noun is what its people call a change: pull request, or merge request.
	Noun string

	// Tells is whether a delivery of its says that a change was merged or closed, which
	// is learned by asking otherwise.
	Tells bool
}

// Repository is a repository on a code host.
type Repository struct {
	Host Host

	// Path is its path there: acme/web, or more parts where the host has groups.
	Path string
}

// Owner is the path without the repository's own name.
func (r Repository) Owner() string {
	if i := strings.LastIndexByte(r.Path, '/'); i > 0 {
		return r.Path[:i]
	}
	return ""
}

// Under reports whether r is under one of owners, or under a group of one, or is itself
// one of them by its whole path. An owner's own name alone is no repository's path.
func (r Repository) Under(owners []string) bool {
	path := strings.ToLower(r.Path)
	return slices.ContainsFunc(owners, func(owner string) bool {
		owner = strings.ToLower(strings.TrimSpace(owner))
		return owner != "" && (strings.HasPrefix(path, owner+"/") || path == owner && strings.Contains(path, "/"))
	})
}

// Change is a change proposed to a repository.
type Change struct {
	Repository
	Number int

	// Name is how the host's own people write it, acme/web#42, Address its page, and
	// RepositoryPage the repository's.
	Name           string
	Address        string
	RepositoryPage string
}

// Ref is the one name the tracker keeps the change under, whichever way an address
// or a delivery spells it.
func (c Change) Ref() string { return strings.ToLower(c.Address) }

// State is where a change stands.
type State string

const (
	// Open is a change that can still be merged.
	Open State = "open"

	// Merged is one that its base branch holds.
	Merged State = "merged"

	// Closed is one that was closed without being merged.
	Closed State = "closed"
)

// States is every state.
var States = []State{Open, Merged, Closed}

// Valid reports whether s is a state this build knows.
func (s State) Valid() bool { return slices.Contains(States, s) }

// Merging is whether the host would merge a change as it stands.
type Merging string

const (
	// MergingUnknown is a host that has not worked it out yet, or does not say.
	MergingUnknown Merging = ""

	// MergingClean is a change that nothing at the host holds back.
	MergingClean Merging = "clean"

	// MergingConflict is one that does not merge cleanly into its base.
	MergingConflict Merging = "conflict"

	// MergingHeld is one that the rules of its base branch hold back.
	MergingHeld Merging = "held"
)

// Mergings is every one.
var Mergings = []Merging{MergingUnknown, MergingClean, MergingConflict, MergingHeld}

// Valid reports whether m is one this build knows.
func (m Merging) Valid() bool { return slices.Contains(Mergings, m) }

// Want is what is read of a change beside what its own page says first, each at the
// cost of more requests.
type Want struct{ Reviews, Files bool }

// Facts are a change as its host has it now.
type Facts struct {
	Title string `json:"title" untrusted:"name"`
	State State  `json:"state"`

	// At is when it was merged or closed, and zero while it is open: what waits for it
	// goes on by it.
	At time.Time `json:"at,omitzero"`

	Author string `json:"author"`
	Draft  bool   `json:"draft"`

	// Head is its newest commit in lower case, and Base the branch it goes into.
	Head string `json:"head"`
	Base string `json:"base" untrusted:"name"`

	// MergedAs is the commit its base moved to, in lower case.
	MergedAs string `json:"merged_as,omitempty"`

	Labels  []string `json:"labels" untrusted:"name"`
	Added   int      `json:"added"`
	Removed int      `json:"removed"`

	// Merges is whether the host would merge it now, and Why the host's own word.
	Merges Merging `json:"merges"`
	Why    string  `json:"why,omitempty"`

	// WaitsFor is everybody asked for a review who has not answered. Reviewed is
	// everybody who submitted one of Head, and Approved everybody whose latest
	// approved it, neither with the author. MergesItself is a merge that happens
	// once the branch's rules allow it. All of them with [Want.Reviews] alone.
	WaitsFor     []string `json:"waits_for,omitempty"`
	Reviewed     []string `json:"reviewed,omitempty"`
	Approved     []string `json:"approved,omitempty"`
	MergesItself bool     `json:"merges_itself"`

	// Paths is every path it touches, both of a rename, and Whole is false where the
	// host does not list them all. Both with [Want.Files] alone.
	Paths []string `json:"paths,omitempty"`
	Whole bool     `json:"whole"`
}

// Moving reports whether somebody or something will move an open change: a reviewer
// who was asked, a review of its head, or a merge that is armed.
func (f Facts) Moving() bool {
	return len(f.WaitsFor) > 0 || len(f.Reviewed) > 0 || f.MergesItself
}

// Settled is a change that a delivery says was merged or closed, by its page.
type Settled struct {
	Address string
	State   State
	At      time.Time
}

// Listed is a repository as a host lists it.
type Listed struct {
	Path string

	// Branch is its default one.
	Branch   string
	Archived bool
}

// How a change is merged: the two ways every host has.
const (
	MethodMerge  = "merge"
	MethodSquash = "squash"
)

var (
	// ErrNone is a company without a code host, or no longer with the one asked.
	ErrNone = errors.New("codehost: the company has no such code host connected")

	// ErrOutside is a repository under an owner that the company does not name.
	ErrOutside = errors.New("codehost: the repository is not under an owner the company names at its code host")

	// ErrUnreached is a repository that no agent's account at the host can read.
	ErrUnreached = errors.New("codehost: no agent's account at the code host can read this")

	// ErrUnsaid is a branch whose requirements the account may not read.
	ErrUnsaid = errors.New("codehost: the code host does not say what this branch requires")

	// ErrWait is a host that asks for fewer requests: nothing is known of what was
	// asked, and nothing else is asked for now.
	ErrWait = errors.New("codehost: the code host asks to wait")

	// ErrMoved is a merge refused because the change's head is no longer the commit
	// that was decided on.
	ErrMoved = errors.New("codehost: the change's head is not the one decided on")

	// ErrHeld is a merge that the host refuses as the change stands.
	ErrHeld = errors.New("codehost: the code host does not merge the change as it stands")
)

// Forbidden is what the host lets no account do that was asked for it. Said is the host's
// own word on it, or that of whoever asked it, and Remedy what would let it: an instruction.
// Either is empty where nobody says one, and neither ends in a full stop.
type Forbidden struct {
	Said   string `untrusted:"fence"`
	Remedy string `untrusted:"fence"`
	Err    error
}

func (f *Forbidden) Error() string {
	if f.Remedy == "" {
		return "codehost: the code host forbids this: " + f.Err.Error()
	}
	return "codehost: the code host forbids this (" + f.Remedy + "): " + f.Err.Error()
}

func (f *Forbidden) Unwrap() error { return f.Err }
