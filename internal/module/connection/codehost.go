package connection

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"golang.org/x/sync/errgroup"

	"github.com/crewlet/crewlet/internal/atlas"
	"github.com/crewlet/crewlet/internal/codehost"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/ask"
	"github.com/crewlet/crewlet/internal/module/deliver"
)

// listsAtOnce is how many agents are asked at one time for the repositories their
// accounts cover: as many runs of one module as a node has at once (internal/module/host),
// since one that waits for a place waits in its own minute.
const listsAtOnce = 4

// CodeHost is a connection to an app that hosts the company's code, as the engine reads
// one ([codehost.Service]). The file says how its addresses are written, and the module's
// program how things are there.
//
// EACH QUESTION IS ASKED AS ONE AGENT, whose account says what may be seen. Where any
// agent's will do, one is asked after the other until one has the answer.
type CodeHost struct {
	of   *Connection
	with CodeHostOptions

	// last is who had an answer about a repository, by its path in small letters, and is
	// asked first the next time.
	mu   sync.Mutex
	last map[string]string
}

// CodeHostOptions is what a [CodeHost] reads with.
type CodeHostOptions struct {
	Asker *ask.Asker
	Read  Lookup

	// Agents is who each agent of the company's is at the connection, and false until this
	// node has read it.
	Agents func() ([]deliver.Agent, bool)
}

// NewCodeHost is the code host that c is a connection to, whose module does that job
// ([module.Jobs]).
func NewCodeHost(c *Connection, with CodeHostOptions) *CodeHost {
	return &CodeHost{of: c, with: with, last: map[string]string{}}
}

func (h *CodeHost) job() *module.CodeHost   { return h.of.Module.Jobs.CodeHost }
func (h *CodeHost) settings() module.Values { return h.of.values(h.with.Read, "") }

// Host is what the company calls it.
func (h *CodeHost) Host() codehost.Host {
	return codehost.Host{Connection: h.of.Name, Noun: h.job().Called,
		Title: module.ConnectionName(h.of.Module.Title, h.of.Installed, h.of.Name),
		Tells: h.of.Module.Webhook != nil && slices.ContainsFunc(h.of.Module.Webhook.Events,
			func(e module.Event) bool { return e.Tells.Change != nil })}
}

// Owners are whose repositories there are the company's.
func (h *CodeHost) Owners() []string { return h.job().Owners(h.settings()) }

// Forms are how its pages are linked ([module.CodeHost.Forms]).
func (h *CodeHost) Forms() (base string, forms []module.Form) { return h.job().Forms(h.settings()) }

// Agent is the agent whose account it is. Accounts are compared without case, as
// repositories are: it is how a person writes their own name there.
func (h *CodeHost) Agent(account string) (handle string, ok bool) {
	agents, _ := h.with.Agents() // Nobody is asked about anything before they are read.
	for _, a := range agents {
		if slices.ContainsFunc(a.IDs, func(id string) bool { return strings.EqualFold(id, account) }) {
			return a.Handle, true
		}
	}
	return "", false
}

// Repository is the repository whose page address is.
func (h *CodeHost) Repository(address string) (codehost.Repository, bool) {
	path, ok := h.job().Repository(address, h.settings())
	return codehost.Repository{Host: h.Host(), Path: path}, ok
}

// Change is the change whose page address is, or a page below that.
func (h *CodeHost) Change(address string) (codehost.Change, bool) {
	path, number, ok := h.job().Change(address, h.settings())
	if !ok {
		return codehost.Change{}, false
	}
	return h.ChangeOf(codehost.Repository{Host: h.Host(), Path: path}, number), true
}

// ChangeOf is change number of r.
func (h *CodeHost) ChangeOf(r codehost.Repository, number int) codehost.Change {
	page, _ := h.job().Page(r.Path, number, h.settings()) // Without what it needs the company has no repository there.
	return codehost.Change{Repository: r, Number: number, Name: h.job().Written(r.Path, number), Address: page}
}

// Settled is the change that a delivery says was merged or closed.
func (h *CodeHost) Settled(w types.RawWebhook) (codehost.Settled, bool) {
	hook := h.of.Module.Webhook
	if hook == nil {
		return codehost.Settled{}, false
	}
	doc, err := deliver.Kept(w).Doc(hook.Proof)
	if err != nil {
		return codehost.Settled{}, false // Whoever routes the delivery says so.
	}
	reading, ok := deliver.Read(hook, doc)
	if !ok {
		return codehost.Settled{}, false
	}
	return reading.Settled()
}

// Read is change as agent sees it, or where none is named the first who can.
func (h *CodeHost) Read(ctx context.Context, agent string, change codehost.Change, want codehost.Want) (codehost.Facts, error) {
	var facts codehost.Facts
	err := h.as(agent, change.Repository, func(agent string) (err error) {
		facts, err = h.with.Asker.CodeChange(ctx, agent, change.Path, change.Number, want)
		return err
	})
	return facts, err
}

// Checks are what branch requires, and what was reported on commit.
func (h *CodeHost) Checks(ctx context.Context, agent string, r codehost.Repository, branch, commit string, declared bool) (
	codehost.Checks, error) {

	var checks codehost.Checks
	err := h.as(agent, r, func(agent string) error {
		answer, err := h.with.Asker.CodeChecks(ctx, agent, r.Path, branch, commit, declared)
		if err == nil {
			checks = codehost.Checks{Required: answer.Required, Unsaid: answer.Unsaid, Reports: h.counted(answer.Reports), Unread: answer.Unread}
		}
		return err
	})
	return checks, err
}

// counted are the reports whose word counts: the newest of each reporter on each check.
// THE AGENTS' OWN GO FIRST, or one of theirs would hide what another account said of the
// same check before.
func (h *CodeHost) counted(reports []ask.CodeReport) []codehost.Report {
	var out []codehost.Report
	seen := map[[2]string]bool{}
	for _, r := range reports {
		if _, own := h.Agent(r.Account); own || seen[[2]string{r.Name, r.By}] {
			continue
		}
		seen[[2]string{r.Name, r.By}] = true
		out = append(out, r.Report)
	}
	return out
}

// Contains reports whether commit holds ancestor.
func (h *CodeHost) Contains(ctx context.Context, agent string, r codehost.Repository, commit, ancestor string) (bool, error) {
	return h.contains(ctx, agent, r, ancestor, commit, "")
}

// OnBranch reports whether branch holds commit now.
func (h *CodeHost) OnBranch(ctx context.Context, agent string, r codehost.Repository, branch, commit string) (bool, error) {
	return h.contains(ctx, agent, r, commit, "", branch)
}

func (h *CodeHost) contains(ctx context.Context, agent string, r codehost.Repository, ancestor, commit, branch string) (bool, error) {
	var held bool
	err := h.as(agent, r, func(agent string) (err error) {
		held, err = h.with.Asker.CodeContains(ctx, agent, r.Path, ancestor, commit, branch)
		return err
	})
	return held, err
}

// Merge merges change at exactly head, and answers the commit its base moved to.
//
// AS THE AGENT WHO MAY MERGE IT AND NO OTHER: what its account is not let, no other one is
// asked to do.
func (h *CodeHost) Merge(ctx context.Context, agent string, change codehost.Change, head, method string) (string, error) {
	if err := h.can(agent); err != nil {
		return "", err
	}
	commit, err := h.with.Asker.CodeMerge(ctx, agent, change.Path, change.Number, head, method)
	return commit, h.told(err)
}

// Repositories are all that an agent's account covers. One that can't be asked takes
// nothing away from what the others' have.
func (h *CodeHost) Repositories(ctx context.Context) ([]codehost.Listed, error) {
	able, _, err := h.able()
	if err != nil {
		return nil, err
	}
	all, _, err := h.covered(ctx, able)
	if err != nil {
		return nil, err
	}
	out := make([]codehost.Listed, len(all))
	for i, r := range all {
		out[i] = codehost.Listed{Path: r.Path, Branch: r.Branch, Archived: r.Archived}
	}
	return out, nil
}

// Covered is a repository that agents' accounts cover: whose, in the company's order. It is
// told as the first of them has it.
type Covered struct {
	ask.CodeRepository
	Agents []string
}

// Covered are all of them, each once. whole is false where one who has an account there
// could not be asked, so that what it alone covers is not known. With nobody on there is
// none, and that is all.
func (h *CodeHost) Covered(ctx context.Context) (all []Covered, whole bool, err error) {
	able, every, err := h.able()
	if err != nil || len(able) == 0 {
		return nil, every, err
	}
	all, whole, err = h.covered(ctx, able)
	return all, whole && every, err
}

func (h *CodeHost) covered(ctx context.Context, able []string) (all []Covered, whole bool, err error) {
	lists, errs := make([][]ask.CodeRepository, len(able)), make([]error, len(able))
	var group errgroup.Group
	group.SetLimit(listsAtOnce)
	for i, agent := range able {
		group.Go(func() error {
			lists[i], errs[i] = h.with.Asker.CodeRepositories(ctx, agent)
			return nil
		})
	}
	_ = group.Wait() // Each one's error is its own.
	if !slices.Contains(errs, nil) {
		return nil, false, h.nobody(errs)
	}
	at := map[string]int{}
	for i, list := range lists {
		for _, r := range list {
			n, listed := at[strings.ToLower(r.Path)]
			if !listed {
				n = len(all)
				at[strings.ToLower(r.Path)], all = n, append(all, Covered{CodeRepository: r})
			}
			if !slices.Contains(all[n].Agents, able[i]) {
				all[n].Agents = append(all[n].Agents, able[i])
			}
		}
	}
	slices.SortFunc(all, func(a, b Covered) int { return strings.Compare(strings.ToLower(a.Path), strings.ToLower(b.Path)) })
	return all, !slices.ContainsFunc(errs, func(err error) bool { return err != nil }), nil
}

// AtlasKey is what the atlas calls the repository at path: what its page's address comes
// down to, as the address that a mirror pulls from does.
func (h *CodeHost) AtlasKey(path string) (string, error) {
	page, err := h.job().RepositoryPage(path, h.settings())
	if err != nil {
		return "", err
	}
	return atlas.RepositoryKeyOf(page)
}

// Branches are r's, and whether it has more.
func (h *CodeHost) Branches(ctx context.Context, r codehost.Repository) (names []string, more bool, err error) {
	err = h.as("", r, func(agent string) (err error) {
		names, more, err = h.with.Asker.CodeBranches(ctx, agent, r.Path)
		return err
	})
	return names, more, err
}

// CheckNames are the checks reported on branch's newest commit that a rule can require: by
// somebody the host names, and by no agent.
func (h *CodeHost) CheckNames(ctx context.Context, r codehost.Repository, branch string) ([]string, error) {
	var names []string
	err := h.as("", r, func(agent string) error {
		answer, err := h.with.Asker.CodeChecks(ctx, agent, r.Path, branch, "", true)
		if err != nil {
			return err
		}
		for _, report := range h.counted(answer.Reports) {
			if report.By != "" {
				names = append(names, report.Name)
			}
		}
		if len(names) == 0 && len(answer.Unread) > 0 {
			return &ask.Refused{Said: "It may not read who reported what", Remedy: "Give one " + answer.Unread[0].Needs}
		}
		return nil
	})
	slices.Sort(names)
	return slices.Compact(names), err
}

// able are the agents who can be asked, in the company's order: on, and with an account
// that this node has read. every is false where another has all it was asked for, and its
// account could not be read.
//
// NOBODY IS ASKED BEFORE THE ACCOUNTS ARE READ: an agent's approval of its own change, or
// its report of a check on it, would count as somebody else's.
func (h *CodeHost) able() (who []string, every bool, err error) {
	agents, read := h.with.Agents()
	if !read {
		return nil, false, fmt.Errorf("%s: this node has not read yet who each agent is at %s", h.of.Name, h.of.Module.Title)
	}
	every = true
	for _, a := range agents {
		switch {
		case !h.of.On(a.Handle):
		case len(a.IDs) == 0:
			every = every && h.of.ToFillIn(a.Handle, h.with.Read) != ""
		default:
			who = append(who, a.Handle)
		}
	}
	return who, every, nil
}

// can is why agent can't be asked, and nil for one who can.
func (h *CodeHost) can(agent string) error {
	able, _, err := h.able()
	if err != nil || slices.Contains(able, agent) {
		return err
	}
	return &codehost.Forbidden{
		Remedy: fmt.Sprintf("Turn %s on at %s, and finish its setup there", agent, h.Host().Title),
		Err:    fmt.Errorf("%w: %s has no account there that the engine could use", codehost.ErrUnreached, agent),
	}
}

// as has do ask as agent, or where none is named as one after the other until one has the
// answer. A no is about that one's account, and a limit the host has may be as well; any
// other failure would meet the next one too.
func (h *CodeHost) as(agent string, r codehost.Repository, do func(agent string) error) error {
	if agent != "" {
		if err := h.can(agent); err != nil {
			return err
		}
		return h.told(do(agent))
	}
	able, _, err := h.able()
	if err != nil {
		return err
	}
	path := strings.ToLower(r.Path)
	h.mu.Lock()
	last := h.last[path]
	h.mu.Unlock()
	if i := slices.Index(able, last); i > 0 {
		able = slices.Insert(slices.Delete(able, i, i+1), 0, last)
	}
	var errs []error
	for _, agent := range able {
		err := do(agent)
		_, no := errors.AsType[*ask.Refused](err)
		switch {
		case err == nil:
			h.mu.Lock()
			h.last[path] = agent
			h.mu.Unlock()
			return nil
		case !no && !errors.Is(err, codehost.ErrWait):
			return err
		}
		errs = append(errs, err)
	}
	return h.nobody(errs)
}

// nobody is why none of the agents asked has the answer: the host asked one of them to
// wait, or a run came to nothing, or each was told no. A NO THAT SAYS WHAT TO DO comes
// before one that doesn't: whoever got it covers the repository, and lacks something there.
func (h *CodeHost) nobody(errs []error) error {
	waits := func(err error) bool { return errors.Is(err, codehost.ErrWait) }
	fails := func(err error) bool { _, no := errors.AsType[*ask.Refused](err); return !no }
	for _, is := range []func(error) bool{waits, fails} {
		if i := slices.IndexFunc(errs, is); i >= 0 {
			return errs[i]
		}
	}
	if len(errs) == 0 {
		return codehost.ErrUnreached
	}
	lacks := func(err error) bool { no, _ := errors.AsType[*ask.Refused](err); return no.Remedy != "" }
	told := errs[max(slices.IndexFunc(errs, lacks), 0)]
	return errors.Join(codehost.ErrUnreached, h.told(told))
}

// told is err, a program's no as the code host's.
func (h *CodeHost) told(err error) error {
	no, ok := errors.AsType[*ask.Refused](err)
	if !ok || errors.Is(err, codehost.ErrWait) {
		return err
	}
	return &codehost.Forbidden{Said: unstopped(no.Said), Remedy: h.of.todo(no.Remedy), Err: err}
}
