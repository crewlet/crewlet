package codehost

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/words"
)

// Service is a code host as the company's accounts reach it. What names an agent, by its
// handle, is asked as that agent's own account and never as another's, so a change is read
// and merged with what that account may do. What names none is asked as the first agent's
// that can.
type Service interface {
	Host() Host

	// Owners are whose repositories there are the company's.
	Owners() []string

	// Agent is the agent whose account it is, by its handle.
	Agent(account string) (handle string, ok bool)

	// Repository and Change are what an address there names, and ChangeOf is the change
	// of a number. None of them asks the host.
	Repository(address string) (Repository, bool)
	Change(address string) (Change, bool)
	ChangeOf(r Repository, number int) Change

	// Settled is the change that a delivery says was merged or closed.
	Settled(w types.RawWebhook) (Settled, bool)

	Read(ctx context.Context, agent string, change Change, want Want) (Facts, error)

	// Checks are what branch requires, and what was reported on commit. Where branch
	// requires nothing, the reports are read only if declared says that the company does.
	Checks(ctx context.Context, agent string, r Repository, branch, commit string, declared bool) (Checks, error)

	// Contains reports whether commit holds ancestor, and OnBranch whether branch holds
	// commit now.
	Contains(ctx context.Context, agent string, r Repository, commit, ancestor string) (bool, error)
	OnBranch(ctx context.Context, agent string, r Repository, branch, commit string) (bool, error)

	// Merge merges change at exactly head, and answers the commit its base moved to.
	Merge(ctx context.Context, agent string, change Change, head, method string) (string, error)

	// Repositories are all that an agent's account covers. Branches are a repository's,
	// and whether it has more. CheckNames are what was reported on a branch's newest
	// commit that a rule can require.
	Repositories(ctx context.Context) ([]Listed, error)
	Branches(ctx context.Context, r Repository) (names []string, more bool, err error)
	CheckNames(ctx context.Context, r Repository, branch string) ([]string, error)
}

// Hosts are the code hosts of the company that runs now, and its zero value is a company
// without one. NOTHING IS READ OR MERGED OUTSIDE THE COMPANY'S OWNERS, whatever asks for
// it ([Hosts.of]).
type Hosts struct {
	mu       sync.Mutex
	services map[string]Service

	// wired counts the changes to services, so that what was read before one is not
	// kept after it.
	wired    int
	previews map[previewed]preview

	// reading holds a place for each preview that is being read ([previewReads]).
	once    sync.Once
	reading chan struct{}
}

// Wire makes s the company's code host at its connection. Every preview is dropped, here
// and in [Hosts.Retire]: a credential that was replaced must not go on answering.
func (h *Hosts) Wire(s Service) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.services == nil {
		h.services = map[string]Service{}
	}
	h.services[s.Host().Connection] = s
	h.wired, h.previews = h.wired+1, nil
}

// Retire takes the code host at connection away.
func (h *Hosts) Retire(connection string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.services, connection)
	h.wired, h.previews = h.wired+1, nil
}

// Any reports whether the company has a code host.
func (h *Hosts) Any() bool { return len(h.all()) > 0 }

// Connected are the company's, by the names of their connections.
func (h *Hosts) Connected() []Host {
	out := []Host{}
	for _, s := range h.all() {
		out = append(out, s.Host())
	}
	return out
}

// all is every one, by the name of its connection.
func (h *Hosts) all() []Service {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]Service, 0, len(h.services))
	for _, name := range slices.Sorted(maps.Keys(h.services)) {
		out = append(out, h.services[name])
	}
	return out
}

// at is the one at connection, nil without it.
func (h *Hosts) at(connection string) Service {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.services[connection]
}

// of is the one to ask about r, which has to be under an owner of the company's.
func (h *Hosts) of(r Repository) (Service, error) {
	s := h.at(r.Host.Connection)
	switch {
	case s == nil:
		return nil, ErrNone
	case !r.Under(s.Owners()):
		return nil, fmt.Errorf("%w: %s", ErrOutside, r.Path)
	}
	return s, nil
}

// find is the change address names and the host it is at, and whether it is the company's
// own there. One change can be at two connections, to two accounts at one host, of which
// the one that covers it answers.
func (h *Hosts) find(address string) (change Change, at Service, own bool) {
	for _, s := range h.all() {
		c, ok := s.Change(address)
		switch {
		case !ok:
		case c.Under(s.Owners()):
			return c, s, true
		case at == nil:
			change, at = c, s
		}
	}
	return change, at, false
}

// Change is the change that address is a page of, false for one that is not the
// company's.
func (h *Hosts) Change(address string) (Change, bool) {
	change, _, own := h.find(address)
	return change, own
}

// ChangeRef is the name a task that waits on the change at address keeps it under, or why
// no task can. Both are empty for an address that is no change's at a code host of the
// company's.
func (h *Hosts) ChangeRef(address string) (ref, refused string) {
	change, s, own := h.find(address)
	switch {
	case s == nil:
		return "", ""
	case own:
		return change.Ref(), ""
	}
	host, owner := s.Host(), strings.ToLower(change.Owner())
	if len(s.Owners()) == 0 {
		return "", fmt.Sprintf("a %s under %s, and the company's %s names no organization or repository of its own.",
			host.Noun, owner, host.Title)
	}
	return "", fmt.Sprintf("a %s under %s, which the company's %s does not cover: a task waits only on one under %s.",
		host.Noun, owner, host.Title, words.Or(s.Owners()))
}

// Settled is the change that a delivery from connection says was merged or closed.
func (h *Hosts) Settled(connection string, w types.RawWebhook) (Settled, bool) {
	s := h.at(connection)
	if s == nil {
		return Settled{}, false
	}
	return s.Settled(w)
}

// Repository is the repository whose page address is, false for one that is not the
// company's.
func (h *Hosts) Repository(address string) (Repository, bool) {
	for _, s := range h.all() {
		if r, ok := s.Repository(address); ok && r.Under(s.Owners()) {
			return r, true
		}
	}
	return Repository{}, false
}

// RepositoryAt is the repository that path names, at the first host where it is the
// company's: a rule names a repository by its path alone.
func (h *Hosts) RepositoryAt(path string) (Repository, error) {
	all := h.all()
	for _, s := range all {
		if r := (Repository{Host: s.Host(), Path: path}); r.Under(s.Owners()) {
			return r, nil
		}
	}
	if len(all) == 0 {
		return Repository{}, ErrNone
	}
	return Repository{}, fmt.Errorf("%w: %s", ErrOutside, path)
}

// ChangeOf is change number of r.
func (h *Hosts) ChangeOf(r Repository, number int) Change {
	if s := h.at(r.Host.Connection); s != nil {
		return s.ChangeOf(r, number)
	}
	return Change{Repository: r, Number: number, Name: r.Path + "#" + strconv.Itoa(number)}
}

// Read is change as its host has it, each account of an agent's named by the agent's
// handle.
func (h *Hosts) Read(ctx context.Context, agent string, change Change, want Want) (Facts, error) {
	s, err := h.of(change.Repository)
	if err != nil {
		return Facts{}, err
	}
	f, err := s.Read(ctx, agent, change, want)
	if err != nil {
		return Facts{}, err
	}
	who := func(account string) string {
		if handle, ok := s.Agent(account); ok {
			return handle
		}
		return account
	}
	f.Author = who(f.Author)
	for _, list := range []*[]string{&f.WaitsFor, &f.Reviewed, &f.Approved} {
		*list = slices.Clone(*list)
		for i, account := range *list {
			(*list)[i] = who(account)
		}
	}
	return f, nil
}

// Checks is how each check that branch requires stands on commit, and each of declared,
// which the company requires itself.
func (h *Hosts) Checks(ctx context.Context, agent string, r Repository, branch, commit string, declared []string) (
	[]Check, error) {

	s, err := h.of(r)
	if err != nil {
		return nil, err
	}
	checks, err := s.Checks(ctx, agent, r, branch, commit, len(declared) > 0)
	switch {
	case err != nil:
		return nil, err
	case checks.Unsaid:
		return nil, fmt.Errorf("%w: %s of %s", ErrUnsaid, branch, r.Path)
	}
	return checks.Judge(declared), nil
}

// Contains reports whether commit holds ancestor.
func (h *Hosts) Contains(ctx context.Context, agent string, r Repository, commit, ancestor string) (bool, error) {
	s, err := h.of(r)
	if err != nil {
		return false, err
	}
	return s.Contains(ctx, agent, r, commit, ancestor)
}

// OnBranch reports whether branch holds commit now.
func (h *Hosts) OnBranch(ctx context.Context, agent string, r Repository, branch, commit string) (bool, error) {
	s, err := h.of(r)
	if err != nil {
		return false, err
	}
	return s.OnBranch(ctx, agent, r, branch, commit)
}

// Merge merges change at exactly head as agent, and answers the commit its base moved to.
func (h *Hosts) Merge(ctx context.Context, agent string, change Change, head, method string) (string, error) {
	s, err := h.of(change.Repository)
	if err != nil {
		return "", err
	}
	return s.Merge(ctx, agent, change, head, method)
}

// Listing is what one of the hosts says that the company's repositories there are.
type Listing struct {
	Host         Host
	Repositories []Listed
	Err          error
}

// Repositories are the company's at each of its hosts.
func (h *Hosts) Repositories(ctx context.Context) []Listing {
	var out []Listing
	for _, s := range h.all() {
		l := Listing{Host: s.Host()}
		l.Repositories, l.Err = s.Repositories(ctx)
		l.Repositories = slices.DeleteFunc(l.Repositories, func(r Listed) bool {
			return !(Repository{Path: r.Path}).Under(s.Owners())
		})
		out = append(out, l)
	}
	return out
}

// Branches are r's, and whether it has more.
func (h *Hosts) Branches(ctx context.Context, r Repository) (names []string, more bool, err error) {
	s, err := h.of(r)
	if err != nil {
		return nil, false, err
	}
	return s.Branches(ctx, r)
}

// CheckNames are what was reported on branch's newest commit that a rule can require.
func (h *Hosts) CheckNames(ctx context.Context, r Repository, branch string) ([]string, error) {
	s, err := h.of(r)
	if err != nil {
		return nil, err
	}
	return s.CheckNames(ctx, r, branch)
}
