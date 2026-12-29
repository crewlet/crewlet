package notify

import (
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/crewlet/crewlet/internal/org"
)

// Registry answers "who is this?" for one epoch of the company.
//
// The SEAT INDEX is derived from the org and immutable: an epoch swap builds a
// NEW registry, so seat reads need no lock. The EXTERNAL-IDENTITY MAP is
// written at runtime and read on the inbound hot path, hence a RWMutex.
//
// Human contact identities also depend on one reading of the identity directory
// ([Standing]): a suspended or removed holder registers none. A moved directory
// is a NEW registry, never a patch, which would drop untouched identities.
//
// Resolution is ORG-derived, never node-derived: each event topic has ONE
// fleet-wide consumer group, so the winning node rarely runs the recipient.
type Registry struct {
	orgName string

	// Immutable after construction. No lock guards these.
	byHandle map[string]Party
	parties  []Party // org order, stable
	// handles is every namespace whose ids ARE seat handles — see
	// [NewRegistry]. A fact about the engine rather than the org, and
	// fixed for the registry's life like the rest of this half.
	handles map[string]bool
	// apps are the connected apps whose modules say how they know people, by
	// connection ([org.Organization.PeopleApps]).
	apps map[string]org.PeopleApp

	// external and reverse are exact INVERSES of each other within each
	// namespace — a bijection between the ids a namespace knows and the
	// seats holding them. [Registry.Register] and [Registry.Unregister]
	// each maintain both directions inside one critical section, and every
	// read relies on it: a seat holds at most one id per namespace, and an
	// id belongs to at most one seat. Breaking it does not raise — it
	// produces a seat whose outbound identity and inbound attribution name
	// two different accounts.
	mu       sync.RWMutex
	external map[string]map[string]string // namespace -> external id -> handle
	reverse  map[string]map[string]string // namespace -> handle -> external id
	// owned is the (namespace, external id) -> handle set the last human
	// reconcile registered, so the next one can withdraw exactly its own
	// stale pairs without ever touching an agent identity.
	owned map[identityKey]string

	// accounts are the agents' accounts at the company's connections, nil until
	// somebody said who they are, and accountIDs is each of their ids:
	// connection -> id -> handle ([Registry.SetAccounts]).
	accounts   Accounts
	accountIDs map[string]map[string]string

	// standing is the reading of the identity directory the last human
	// reconcile applied, and withheld the seats it left out because of it.
	// See [Standing].
	standing Standing
	withheld map[string]Withholding
}

// identityKey is one external identity: a namespace and an id within it.
type identityKey struct{ namespace, externalID string }

// NewRegistry indexes an organization's seats.
//
// BOTH kinds are indexed: indexing only agents would make every human a
// stranger. A nil org yields an empty registry, not a panic.
//
// A SEAT'S `email` NAMES NOBODY HERE, so several seats may share one: whose
// account wrote or was written to, a module says by the seat's handle.
//
// handleNamespaces are the sources whose ids ARE seat handles (the engine's own
// surfaces): [Registry.ByExternalID] there answers [Registry.ByHandle].
// DECLARED by the caller, which knows domains this package cannot import.
func NewRegistry(o *org.Organization, handleNamespaces ...string) *Registry {
	r := &Registry{
		byHandle: make(map[string]Party),
		handles:  make(map[string]bool, len(handleNamespaces)),
		external: make(map[string]map[string]string),
		reverse:  make(map[string]map[string]string),
		owned:    make(map[identityKey]string),
	}
	for _, ns := range handleNamespaces {
		if ns = strings.TrimSpace(ns); ns != "" {
			r.handles[ns] = true
		}
	}
	if o == nil {
		return r
	}
	r.orgName, r.apps = o.Name, o.PeopleApps
	for role := range o.AllRoles() {
		handle := role.Handle()
		if handle == "" {
			// A seat with no derivable handle cannot be addressed,
			// named in a topic or given an id. Validation rejects
			// one, so reaching here means a caller built an
			// Organization by hand; skipping is the only answer that
			// does not corrupt the index with an empty key.
			continue
		}
		// FIRST WINS, on every index. Validation rejects a duplicate
		// handle, so a collision here is a hand-built org — and a later
		// seat silently displacing an earlier one would re-point an
		// address that other rows already reference.
		if _, dup := r.byHandle[handle]; dup {
			continue
		}
		p := Party{Handle: handle, Name: role.Name, Human: role.IsHuman()}
		if !p.Human {
			if id, ok := o.AgentIDFor(role); ok {
				p.AgentID = id
			}
		}
		r.byHandle[handle] = p
		r.parties = append(r.parties, p)
	}
	return r
}

// Standing is the reading of the identity directory this registry's human
// contacts were reconciled against — the zero, chart-only value until a
// reconcile applies one.
//
// It is what lets the engine tell a directory that moved from one that did not
// WITHOUT rebuilding: a fresh reading equal to this one is a registry that
// would come out identical.
func (r *Registry) Standing() Standing {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.standing
}

// Withholding reports whether a human seat's contact identities were left out
// of this registry because of its holder's standing, and why: one that declares
// none is withheld as well, since agents are told of it by this.
//
// The seat itself is still a party — it resolves by handle, a mention of it
// still names it and a prompt still renders it as a colleague. What is gone is
// every external identity it declared, which is what stops a suspended
// person's message on a vendor surface being attributed to the seat.
func (r *Registry) Withholding(handle string) (Withholding, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	why, ok := r.withheld[handle]
	return why, ok
}

// Withheld is every seat [Registry.Withholding] answers for, by its handle,
// sorted — the count a log line reports, which is the number of SEATS
// this registry withdrew rather than the number of bindings the reading named.
func (r *Registry) Withheld() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return slices.Sorted(maps.Keys(r.withheld))
}

// ByHandle resolves a handle to a party.
func (r *Registry) ByHandle(handle string) (Party, bool) {
	p, ok := r.byHandle[handle]
	return p, ok
}

// Len is the number of addressable parties, agent seats and human seats alike.
func (r *Registry) Len() int { return len(r.parties) }
