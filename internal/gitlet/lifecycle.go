package gitlet

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/gitref"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/words"
)

// THE REPOSITORY LIFECYCLE AS TOOLS: a person's, a unit lead's or a seat's
// create, rename, settings change, archive, delete and restore, and a live
// turn's hold, each ONE request decided by [Store.Lifecycle] on any data node
// in ONE snapshot of its subject.
//
// A caller sends a CHANGE (a field, an archive flag, one protection rule),
// which the decide resolves against the rows it reads: a whole formed from
// another transaction's read would make two concurrent changes drop each
// other's. Who may is one function, [lifecycleRefusal], over the deciding
// node's chart; a node behind the company's configuration decides none of it
// ([StoreOptions.Current]).

// LifecycleKind is what a lifecycle request asks.
type LifecycleKind string

const (
	// LifecycleCreate makes a repository: a project, or a seat's scratch
	// repository named <handle>.<slug> after it.
	LifecycleCreate LifecycleKind = "create"
	// LifecycleRename moves a repository to a new name, the old one
	// redirecting to it for [RedirectWindow].
	LifecycleRename LifecycleKind = "rename"
	// LifecycleSettings changes its description, default branch, visibility,
	// search mode — a scratch repository's never to indexed — or a project's
	// owner or path owners — taking a glob from a path owner, where a merge
	// gate sets owners_approve, a person's alone ([gatingOwnersTaken]).
	LifecycleSettings LifecycleKind = "settings"
	// LifecycleArchive makes it read-only.
	LifecycleArchive LifecycleKind = "archive"
	// LifecycleUnarchive takes an archived one back: writable again.
	LifecycleUnarchive LifecycleKind = "unarchive"
	// LifecycleDelete deletes it, restorable until its purge.
	LifecycleDelete LifecycleKind = "delete"
	// LifecycleRestore brings a deleted one back as it was.
	LifecycleRestore LifecycleKind = "restore"
	// LifecycleProtect sets or removes the protection of one pattern, its
	// merge gate changed as the decide resolves it ([GateChange]): a seat may
	// add a rule or tighten one, and only a person removes or loosens one
	// ([loosenings]).
	LifecycleProtect LifecycleKind = "protect"
	// LifecycleHold is a live turn's hold on a scratch repository idle
	// [HoldRecordAfter] or more, or on a seat's branch unset
	// [RefHoldRecordAfter] or more ([Hold]): no tool asks it; the seam a
	// turn's code tools go through asks it before the request.
	LifecycleHold LifecycleKind = "hold"
)

// LifecycleKinds is the closed set, in this order.
func LifecycleKinds() []LifecycleKind {
	return []LifecycleKind{LifecycleCreate, LifecycleRename, LifecycleSettings, LifecycleArchive,
		LifecycleUnarchive, LifecycleDelete, LifecycleRestore, LifecycleProtect, LifecycleHold}
}

// Valid reports a kind this build knows.
func (k LifecycleKind) Valid() bool { return slices.Contains(LifecycleKinds(), k) }

// LifecycleRefusal is why a lifecycle request was refused — answered, and
// nothing published.
type LifecycleRefusal string

const (
	// LifecycleNotPermitted means the actor may not ask this of this repository
	// ([lifecycleRefusal]).
	LifecycleNotPermitted LifecycleRefusal = "not_permitted"
	// LifecycleConfigManaged means code.repos declares the repository, and a
	// configuration-managed repository takes no tool's write.
	LifecycleConfigManaged LifecycleRefusal = "config_managed"
	// LifecycleNameTaken means the name is another repository's, a deleted one's
	// until its purge, or an old name still redirecting to one.
	LifecycleNameTaken LifecycleRefusal = "name_taken"
	// LifecycleScratchLimit means the seat holds code.scratch.max_per_seat scratch
	// repositories, a deleted one counting until its purge.
	LifecycleScratchLimit LifecycleRefusal = "scratch_limit"
	// LifecycleRepoLimit means the code log holds config.CodeMaxRepos project
	// repositories, declared ones and every status short of purged included.
	LifecycleRepoLimit LifecycleRefusal = "repo_limit"
	// LifecycleRepoDeleted means the repository is deleted (and this is not its
	// restore), being purged, or purged.
	LifecycleRepoDeleted LifecycleRefusal = "repo_deleted"
	// LifecycleStale means the repository moved between the decide and its apply —
	// a rename another rename beat to the repository.
	LifecycleStale LifecycleRefusal = "stale"
	// LifecycleRefDeleted means the seat's branch a hold names is absent or a
	// tombstone at the decide's snapshot, which is at or past the turn's read
	// of it ([LifecycleRequest.Seen]), so it was deleted after that read. A
	// hold's alone: the turn's request is refused before it touches the
	// branch.
	LifecycleRefDeleted LifecycleRefusal = "ref_deleted"
)

// LifecycleRefusals is the closed set, in this order.
func LifecycleRefusals() []LifecycleRefusal {
	return []LifecycleRefusal{LifecycleNotPermitted, LifecycleConfigManaged, LifecycleNameTaken,
		LifecycleScratchLimit, LifecycleRepoLimit, LifecycleRepoDeleted, LifecycleStale, LifecycleRefDeleted}
}

// Valid reports a refusal this build knows.
func (r LifecycleRefusal) Valid() bool { return slices.Contains(LifecycleRefusals(), r) }

// LifecycleRequest is one repository-lifecycle request, decided by
// [Store.Lifecycle] on any data node in ONE snapshot of the name's or the
// repository's subject. A request is no record, so no field here, in
// [RepoChange] or in [ProtectChange] takes a versionedFields row: it crosses
// the estate's wire whole, and the record it leads to carries the settings in
// the base format.
type LifecycleRequest struct {
	Kind LifecycleKind `json:"kind"`
	// OpID is the caller's operation: the record's op id, so the domain's
	// ledger answers a repeat, and a create's repository id is derived from
	// it ([LifecycleRequest.RepoIDOf]).
	OpID string `json:"op_id"`
	// Actor is who asks: a seat (no run), or a bound person (an operator
	// credential with the human seat it is bound to); a token bound to nobody
	// has no seat to be judged as.
	Actor Principal `json:"actor"`
	// RepoID names the repository, for every kind but create.
	RepoID string `json:"repo_id,omitempty"`
	// Name is a create's name — a scratch one <handle>.<slug> — or a
	// rename's new name.
	Name string `json:"name,omitempty"`
	// Create is a create's whole initial settings: ManagedTools, no
	// configuration activation, and the kind its name says ([KindOf]).
	Create *RepoSettings `json:"create,omitempty"`
	// Import is a create's alone: the repository at another host it is
	// filled from ([CreateRepo.Import]), a person's alone (U49 a); nil for
	// none.
	Import *ImportSource `json:"import,omitempty"`
	// Change is a settings request's fields, each nil left as it stands.
	Change *RepoChange `json:"change,omitempty"`
	// Protect is a protect request: one rule for one pattern, Rule nil
	// removing it.
	Protect *ProtectChange `json:"protect,omitempty"`
	// Reason is a delete's, recorded on its record.
	Reason string `json:"reason,omitempty"`
	// Ceiling is whom a SEAT'S request is made for inside a turn somebody
	// woke ([WriteCeiling]); nil for a seat's own request or a person's, and
	// always for a hold, which is the turn's own bookkeeping. The deciding
	// node judges it beside the seat ([ceilingLifecycleRefusal]).
	Ceiling *WriteCeiling `json:"ceiling,omitempty"`
	// TurnID is a hold's alone: the turn taking it, recorded on its [Hold] so
	// a reader of the log can say whose hold ordered an expiry.
	TurnID string `json:"turn_id,omitempty"`
	// Ref is a hold's alone, and optional: the seat's branch the turn holds
	// ([Holdable]), or "" for a hold on the scratch repository itself.
	Ref string `json:"ref,omitempty"`
	// Seen is a hold's alone: the position the turn's read of what it holds
	// answered at ([RepoRef.Position], or [RefAnswer.Position] for a ref). The
	// hold is decided at or past it (the publish's session floor), because the
	// router's floor is this node's own writes', never a read's: a node behind
	// the turn's read answers [ErrNotServing] rather than call a repository
	// the turn read active deleted.
	Seen statelog.Position `json:"seen,omitzero"`
}

// RepoChange is a settings request: each field nil is left as it stands.
type RepoChange struct {
	Description   *string `json:"description,omitempty"`
	DefaultBranch *string `json:"default_branch,omitempty"` // a branch name (gitref.ValidBranch)
	// Visibility is who besides persons reads it.
	Visibility *Visibility `json:"visibility,omitempty"`
	// Search is how code search reads it ([SearchMode]): a scratch repository
	// is searched with grep, and asking it for an index is refused.
	Search *SearchMode `json:"search,omitempty"`
	// Owner is a PROJECT repository's new owner: a scratch repository stays
	// its seat's own.
	Owner *Owner `json:"owner,omitempty"`
	// PathOwners is a PROJECT repository's path owners, changed glob by glob:
	// a scratch repository takes none.
	PathOwners *PathOwnersChange `json:"path_owners,omitempty"`
	// MirrorFrom and MirrorTo set a PROJECT repository's pull and push mirror
	// ([RepoSettings.MirrorFrom], [RepoSettings.MirrorTo]): nil leaves one as
	// it stands, a value with no URL removes it, any other sets it whole. A
	// person's alone (U49 a): an agent asking either is refused not_permitted
	// whatever its grant ([lifecycleRefusal]).
	MirrorFrom *MirrorSource `json:"mirror_from,omitempty"`
	MirrorTo   *MirrorTarget `json:"mirror_to,omitempty"`
}

// empty reports a change that changes nothing.
func (c RepoChange) empty() bool {
	return c.Description == nil && c.DefaultBranch == nil && c.Visibility == nil && c.Search == nil &&
		c.Owner == nil && c.PathOwners == nil && c.MirrorFrom == nil && c.MirrorTo == nil
}

// mirrors reports a change that asks about either of the repository's mirrors.
func (c RepoChange) mirrors() bool { return c.MirrorFrom != nil || c.MirrorTo != nil }

// mirrorsInvalid is why the change's mirrors are none a record could carry, or
// "": a mirror set is held to a record's rules ([MirrorSource], [MirrorTarget]),
// and one removed (no URL) names nothing else.
func (c RepoChange) mirrorsInvalid() string {
	if m := c.MirrorFrom; m != nil {
		switch {
		case m.URL == "" && m.Credential != "":
			return "mirror_from: one with no url removes the pull mirror, and names no credential"
		case m.URL != "":
			if why := m.invalid(); why != "" {
				return "mirror_from." + why
			}
		}
	}
	if m := c.MirrorTo; m != nil {
		switch {
		case m.URL == "" && (m.Credential != "" || m.As != "" || len(m.Refs) > 0):
			return "mirror_to: one with no url removes the push mirror, and names no credential, seat or refs"
		case m.URL != "":
			if why := m.invalid(); why != "" {
				return "mirror_to." + why
			}
		}
	}
	return ""
}

// applyMirrors is next with the change's mirrors put in it: each the change
// names set whole, or removed where it names no URL.
func (c RepoChange) applyMirrors(next *RepoSettings) {
	if m := c.MirrorFrom; m != nil {
		next.MirrorFrom = nil
		if m.URL != "" {
			set := *m
			next.MirrorFrom = &set
		}
	}
	if m := c.MirrorTo; m != nil {
		next.MirrorTo = nil
		if m.URL != "" {
			set := *m
			set.Refs = slices.Clone(m.Refs)
			next.MirrorTo = &set
		}
	}
}

// PathOwnersChange is a settings request's change to who owns which paths:
// globs ADDED to an owner and globs REMOVED from one, never the whole list,
// which a caller could form only from another transaction's read, so two
// concurrent adds would drop each other's. The decide applies it to its own
// rows ([PathOwnersChange.applyTo]): a glob held is added, and one not held
// removed, as nothing, and an owner left with no glob is dropped. An owner it
// adds globs to must be on the deciding node's chart; one it only removes from
// need not be, so a unit the chart dropped can still be taken off.
type PathOwnersChange struct {
	// Add gives each owner the globs beside it, beside those it has.
	Add []PathOwner `json:"add,omitempty"`
	// Remove takes the globs beside each owner from it.
	Remove []PathOwner `json:"remove,omitempty"`
}

// invalid is why c is no change, or "": a glob at least, each entry naming a
// unit or a seat — that owner once in each list — with 1 to [MaxPathOwnerPaths]
// globs gitref reads, each once, and no glob both added to and removed from
// one owner, which is two requests rather than one.
func (c PathOwnersChange) invalid() string {
	if len(c.Add) == 0 && len(c.Remove) == 0 {
		return "path_owners: a change adds or removes a glob at least"
	}
	added := make(map[Owner][]string, len(c.Add))
	for _, l := range []struct {
		list    string
		entries []PathOwner
	}{{"add", c.Add}, {"remove", c.Remove}} {
		list, entries := l.list, l.entries
		seen := make(map[Owner]bool, len(entries))
		for i, po := range entries {
			at := fmt.Sprintf("path_owners.%s[%d]", list, i)
			switch {
			case !po.Owner.Kind.Valid():
				return fmt.Sprintf("%s.owner.kind: %q is not one of %s", at, po.Owner.Kind, words.Or(OwnerKinds()))
			case strings.TrimSpace(po.Owner.Ref) == "":
				return at + ".owner.ref: a path owner names a unit or a seat"
			case seen[po.Owner]:
				return fmt.Sprintf("%s.owner: %s is named twice; list each owner's globs once", at,
					ownerWords(po.Owner))
			case len(po.Paths) == 0:
				return at + ".paths: an entry names a glob at least"
			case len(po.Paths) > MaxPathOwnerPaths:
				return fmt.Sprintf("%s.paths: %d globs, past the %d one path owner may name", at,
					len(po.Paths), MaxPathOwnerPaths)
			}
			seen[po.Owner] = true
			for k, glob := range po.Paths {
				if _, err := gitref.ParsePathGlob(glob); err != nil {
					return fmt.Sprintf("%s.paths[%d]: %q is not a path glob: %v", at, k, glob, err)
				}
				if slices.Contains(po.Paths[:k], glob) {
					return fmt.Sprintf("%s.paths[%d]: %q is listed twice", at, k, glob)
				}
			}
			if list == "add" {
				added[po.Owner] = po.Paths
			}
		}
	}
	for i, po := range c.Remove {
		for k, glob := range po.Paths {
			if slices.Contains(added[po.Owner], glob) {
				return fmt.Sprintf("path_owners.remove[%d].paths[%d]: %q is added to %s by the same "+
					"change; ask one or the other", i, k, glob, ownerWords(po.Owner))
			}
		}
	}
	return ""
}

// applyTo is owners — a repository's, as its rows hold them — with c applied,
// in the one form a record carries them in ([CanonicalPathOwners]).
func (c PathOwnersChange) applyTo(owners []PathOwner) []PathOwner {
	globs := make(map[Owner][]string, len(owners)+len(c.Add))
	for _, po := range owners {
		globs[po.Owner] = slices.Clone(po.Paths)
	}
	for _, po := range c.Remove {
		globs[po.Owner] = slices.DeleteFunc(globs[po.Owner], func(g string) bool {
			return slices.Contains(po.Paths, g)
		})
	}
	for _, po := range c.Add {
		for _, g := range po.Paths {
			if !slices.Contains(globs[po.Owner], g) {
				globs[po.Owner] = append(globs[po.Owner], g)
			}
		}
	}
	out := make([]PathOwner, 0, len(globs))
	for owner, paths := range globs {
		if len(paths) > 0 {
			out = append(out, PathOwner{Owner: owner, Paths: paths})
		}
	}
	return CanonicalPathOwners(out)
}

// ProtectChange is one pattern's rule as a protect request changes it,
// RESOLVED by the decide against the rule its snapshot holds: EVERY CONTROL
// LEFT NIL IS KEPT. Never sent whole: a whole formed from another
// transaction's read would reset every control it had not read (asked to
// require a check, it would reopen a branch frozen at direct_push none, and a
// seat's would be refused a loosening it never named). An unheld pattern
// starts from [leastRule], so a change naming nothing protects an unheld
// pattern and changes nothing on a held one. Remove takes the rule away, its
// gate with it, and names nothing else.
type ProtectChange struct {
	// Pattern is refs/heads/<glob> or refs/tags/<glob> (gitref's grammar).
	Pattern string `json:"pattern"`
	// Remove takes the pattern's rule away.
	Remove bool `json:"remove,omitempty"`
	// DirectPush, AllowForce and AllowDelete are what the pattern's push is
	// held to, each changed alone ([PushRule]).
	DirectPush  *DirectPush `json:"direct_push,omitempty"`
	AllowForce  *bool       `json:"allow_force,omitempty"`
	AllowDelete *bool       `json:"allow_delete,omitempty"`
	// Gate changes the rule's merge gate ([GateChange]), resolved against the
	// gate the pattern's rule carries in the decide's snapshot: nil keeps that
	// gate as it stands, and a rule the pattern did not have yet takes none.
	Gate *GateChange `json:"gate,omitempty"`
}

// ProtectControlFields is every push control a [ProtectChange] may name, by
// the name a request spells it — the rule's own — in [PushRule]'s order: what
// a tool takes for a rule's push. TestAProtectChangeNamesEveryPushControl
// holds it to both types.
func ProtectControlFields() []string { return []string{"allow_force", "allow_delete", "direct_push"} }

// named is every push control and the gate c names, in
// [ProtectControlFields]' order and then the gate: what a removal may not
// name.
func (c ProtectChange) named() []string {
	var out []string
	for _, f := range []struct {
		name string
		set  bool
	}{{"allow_force", c.AllowForce != nil}, {"allow_delete", c.AllowDelete != nil},
		{"direct_push", c.DirectPush != nil}, {"gate", c.Gate != nil}} {
		if f.set {
			out = append(out, f.name)
		}
	}
	return out
}

// leastRule is the rule a pattern no rule holds starts from: every push
// control at its least (direct_push as a declaration leaving it out resolves,
// allow_force and allow_delete off) and no merge gate.
func leastRule(pattern string) Protection {
	return Protection{PushRule: PushRule{Pattern: pattern,
		DirectPush: DirectPush(config.CodeDirectPush("").Resolved())}}
}

// rule is the rule c leaves its pattern with, given held (the rules the
// decide's snapshot read): nil where c removes it, otherwise held's rule for
// the pattern, or [leastRule], with each control c names put in it and the
// merge gate resolved from that rule's ([GateChange.resolve]).
func (c ProtectChange) rule(held []Protection) *Protection {
	if c.Remove {
		return nil
	}
	rule := leastRule(c.Pattern)
	if i := slices.IndexFunc(held, func(p Protection) bool { return p.Pattern == c.Pattern }); i >= 0 {
		rule = held[i]
	}
	if c.DirectPush != nil {
		rule.DirectPush = *c.DirectPush
	}
	if c.AllowForce != nil {
		rule.AllowForce = *c.AllowForce
	}
	if c.AllowDelete != nil {
		rule.AllowDelete = *c.AllowDelete
	}
	rule.Gate = c.Gate.resolve(rule.Gate)
	return &rule
}

// LifecycleResult is what became of a lifecycle request.
type LifecycleResult struct {
	// Outcome is applied, pending or unknown — or empty for a refusal.
	Outcome statelog.Outcome `json:"outcome,omitempty"`
	// Repo is the repository as read back after the record applied, or as it
	// stood where the request needed no record or was refused.
	Repo RepoRef `json:"repo"`
	// Rule is a protect request's pattern's rule WHOLE, gate included, where
	// the request applied or needed no record: read back beside Repo, or as
	// the decide held it, so its gate is the one the change was resolved
	// against. Nil for every other kind and answer, and where the pattern
	// holds no rule. Repo carries no gate ([RepoRef.Protections] are
	// [PushRule]s), so this answers what the gate became. An estate answer's
	// field, not a record's: no versionedFields row.
	Rule *Protection `json:"rule,omitempty"`
	// Refusal names why the request was refused; empty where it was not.
	Refusal LifecycleRefusal `json:"refusal,omitempty"`
	// Detail is the refusal's sentence, or for an outcome unknown what is
	// unknown and that the same request again is how to learn it.
	Detail string `json:"detail,omitempty"`
	// Position is where the request's record landed — this request's own write,
	// or for a repeat the first copy's — and ZERO where it wrote none: a
	// refusal, or an answer the rows already gave, whose row's own Position says
	// where it was read. A caller raises its floor by this alone, never by a
	// read's position, which is somebody else's writes.
	Position statelog.Position `json:"position"`
}

// Err is the answer as an error: nil for one that is not a refusal, and
// otherwise one wrapping the refusal's sentinel — [ErrConfigManaged] for
// config_managed, [ErrNotPermitted] for not_permitted, [ErrRepoNotFound] for
// repo_deleted (the repository is gone to anything the request could ask),
// [ErrRefNotFound] for ref_deleted (the branch a hold names is) and
// [ErrInvalid] for the rest, each a request another node judging the same rows
// refuses alike — so a caller that answers in errors keeps each one's identity
// across the estate's wire.
func (r LifecycleResult) Err() error {
	var sentinel error
	switch r.Refusal {
	case "":
		return nil
	case LifecycleConfigManaged:
		sentinel = ErrConfigManaged
	case LifecycleNotPermitted:
		sentinel = ErrNotPermitted
	case LifecycleRepoDeleted:
		sentinel = ErrRepoNotFound
	case LifecycleRefDeleted:
		sentinel = ErrRefNotFound
	default:
		sentinel = ErrInvalid
	}
	return fmt.Errorf("%w: %s: %s", sentinel, r.Refusal, r.Detail)
}

// RepoIDOf is the repository a create of operation opID makes: a canonical
// UUIDv7 DERIVED from the operation ([statelog.DeriveOpID] of its own instant,
// unnamed), so a retry whose ledger row was swept names the same repository
// and is answered from it, while two requests never share an id. A turn holds
// a scratch repository it creates on this id before its create is sent. False
// for an id that carries no instant.
func RepoIDOf(opID string) (string, bool) {
	at, ok := statelog.OpMintedAt(opID)
	if !ok {
		return "", false
	}
	return statelog.DeriveOpID(at, "", "code.repo", opID), true
}

// Validate refuses a request no decide could judge ([ErrInvalid], naming the
// field): a kind this build knows, with exactly that kind's fields; an op id a
// caller may bring ([statelog.CheckCallerOpID]); an actor that is a seat or a
// bound person, carrying no run; and each field within its rules — a create's
// settings a tool's, of the kind its name says, a protect request's rule one a
// record may carry with no gate of its own and each field its gate change
// names one too, a hold's turn bounded and its read named.
func (r LifecycleRequest) Validate() error {
	if why := r.invalid(); why != "" {
		return fmt.Errorf("%w: %s", ErrInvalid, why)
	}
	return nil
}

// invalid is why r is no request, or "".
func (r LifecycleRequest) invalid() string {
	if !r.Kind.Valid() {
		return fmt.Sprintf("kind: %q is not one of %s", r.Kind, words.Or(LifecycleKinds()))
	}
	if err := statelog.CheckCallerOpID(r.OpID); err != nil {
		return "op_id: " + err.Error()
	}
	if why := r.Actor.invalid(); why != "" {
		return "actor: " + why
	}
	switch {
	case !r.Actor.Run.IsZero():
		return "actor.run: a lifecycle request names who asks, and no run"
	case r.Actor.Kind == PrincipalOperator && r.Actor.Seat == "":
		return "actor: a token bound to nobody holds no seat to be judged as, so it asks no lifecycle " +
			"request — a person asks through the token bound to them"
	case r.Ceiling != nil && r.Kind == LifecycleHold:
		return "ceiling: a hold is the turn's own, made for nobody else"
	case r.Ceiling != nil:
		if why := r.Ceiling.invalid(r.Actor); why != "" {
			return why
		}
	}
	if r.Import != nil && r.Kind != LifecycleCreate {
		return fmt.Sprintf("import: a %s request carries none — an import fills a repository as it is created",
			r.Kind)
	}
	// EXACTLY THE KIND'S FIELDS: a field another kind reads, sent with this
	// one, is a caller that meant another request.
	has := map[string]bool{
		"repo_id": r.RepoID != "", "name": r.Name != "", "create": r.Create != nil,
		"change": r.Change != nil, "protect": r.Protect != nil, "reason": r.Reason != "",
		"turn_id": r.TurnID != "", "seen": !r.Seen.IsZero(), "ref": r.Ref != "",
	}
	want := map[LifecycleKind][]string{
		LifecycleCreate:    {"name", "create"},
		LifecycleRename:    {"repo_id", "name"},
		LifecycleSettings:  {"repo_id", "change"},
		LifecycleArchive:   {"repo_id"},
		LifecycleUnarchive: {"repo_id"},
		LifecycleDelete:    {"repo_id", "reason"},
		LifecycleRestore:   {"repo_id"},
		LifecycleProtect:   {"repo_id", "protect"},
		LifecycleHold:      {"repo_id", "turn_id", "seen", "ref"},
	}[r.Kind]
	for _, field := range []string{"repo_id", "name", "create", "change", "protect", "reason", "turn_id",
		"seen", "ref"} {
		// A delete's reason and a hold's ref are optional; every other field
		// its kind names is required.
		optional := (r.Kind == LifecycleDelete && field == "reason") || (r.Kind == LifecycleHold && field == "ref")
		switch named := slices.Contains(want, field); {
		case named && !has[field] && !optional:
			return fmt.Sprintf("%s: a %s request names it", field, r.Kind)
		case !named && has[field]:
			return fmt.Sprintf("%s: a %s request carries none", field, r.Kind)
		}
	}
	switch r.Kind {
	case LifecycleCreate:
		return r.createInvalid()
	case LifecycleRename:
		if !ValidName(r.Name) {
			return fmt.Sprintf("name: %q is not a repository name", r.Name)
		}
	case LifecycleSettings:
		if r.Change.empty() {
			return "change: a settings request changes at least one field"
		}
		if r.Change.PathOwners != nil {
			if why := r.Change.PathOwners.invalid(); why != "" {
				return "change." + why
			}
		}
		if why := r.Change.mirrorsInvalid(); why != "" {
			return "change." + why
		}
	case LifecycleProtect:
		p := r.Protect
		switch named := p.named(); {
		case !gitref.ValidPattern(p.Pattern):
			return fmt.Sprintf("protect.pattern: %q is not a protection pattern", p.Pattern)
		case p.Remove && len(named) > 0:
			return fmt.Sprintf("protect.remove: a request removing the pattern's rule takes its gate with it and "+
				"names nothing else, and this one names %s", words.And(named))
		case p.Remove:
			return ""
		}
		// THE CONTROLS ARE HELD HERE to what a record may carry, on the rule
		// they form on an unheld pattern, so a refusal names the field the
		// caller sent and comes before any judgement of who may: a control no
		// record carries there it carries on none (an unknown direct_push,
		// allow_force on a tag). So is each field a gate change names; only
		// the resolved gate's whole weight waits for the decide.
		probe := ProtectChange{Pattern: p.Pattern, DirectPush: p.DirectPush, AllowForce: p.AllowForce,
			AllowDelete: p.AllowDelete}.rule(nil)
		if why := probe.invalid(); why != "" {
			return "protect." + why
		}
		if g := p.Gate; g != nil {
			if strings.HasPrefix(p.Pattern, "refs/tags/") {
				return fmt.Sprintf("protect.gate: a tag never moves, so no merge reaches %s and a merge gate "+
					"has nothing to hold", p.Pattern)
			}
			switch field, why := g.invalid(); {
			case why == "":
			case field == "":
				return "protect.gate: " + why
			default:
				return "protect.gate." + field + ": " + why
			}
		}
	case LifecycleDelete:
		switch {
		case len(r.Reason) > MaxDescriptionBytes:
			return fmt.Sprintf("reason: %d bytes, past the %d a repository's description may hold",
				len(r.Reason), MaxDescriptionBytes)
		case !utf8.ValidString(r.Reason):
			return "reason: not valid UTF-8"
		}
	case LifecycleHold:
		switch {
		case r.Actor.Kind != PrincipalAgent:
			return "actor: a hold is a turn's, and only a seat runs a turn — a person holds nothing"
		case len(r.TurnID) > MaxProvenanceBytes || !utf8.ValidString(r.TurnID) ||
			strings.ContainsFunc(r.TurnID, unicode.IsControl):
			return fmt.Sprintf("turn_id: at most %d bytes of valid UTF-8 with no control character",
				MaxProvenanceBytes)
		case r.Ref != "" && !ValidRef(r.Ref):
			return fmt.Sprintf("ref: %q is not a ref", r.Ref)
		case r.Ref != "" && !Holdable(r.Ref):
			// ONLY A SEAT'S BRANCH IS HELD: no other ref's row names a seat,
			// so a hold on one would keep nothing and record for nothing.
			return fmt.Sprintf("ref: %q is no seat's branch (%s<handle>/…), and only a seat's branch is "+
				"held", r.Ref, SeatNamespaceRoot)
		}
	}
	return ""
}

// createInvalid is why a create's name and settings are no tool's create, or
// "".
func (r LifecycleRequest) createInvalid() string {
	s := *r.Create
	switch {
	case !ValidName(r.Name):
		return fmt.Sprintf("name: %q is not a repository name", r.Name)
	case s.ManagedBy != ManagedTools:
		return fmt.Sprintf("create.managed_by: a tool's repository is managed by %s, not %q", ManagedTools,
			s.ManagedBy)
	case s.Kind != KindOf(r.Name):
		// THE KIND FOLLOWS THE NAME: a create whose settings say otherwise
		// would make a scratch repository readers take for a project, or the
		// reverse.
		return fmt.Sprintf("create.kind: %q names a %s repository, and the settings say %q", r.Name,
			KindOf(r.Name), s.Kind)
	}
	if err := s.Validate(); err != nil {
		return "create." + strings.TrimPrefix(strings.TrimPrefix(err.Error(), ErrInvalid.Error()), ": ")
	}
	return CreateRepo{Name: r.Name, Settings: s, Import: r.Import}.importInvalid()
}

// LifecyclePolicy is what a create or a settings change is held to, and how
// long a scratch repository may sit idle — the epoch's code.scratch, the
// repository bound and the credentials a remote may be dialed with
// ([ScratchOf]).
type LifecyclePolicy struct {
	// ScratchMaxPerSeat is code.scratch.max_per_seat: 0 lets no seat create
	// one.
	ScratchMaxPerSeat int
	// ScratchIdle is code.scratch.idle_days, read by the code-retention pass.
	ScratchIdle time.Duration
	// MaxRepos is config.CodeMaxRepos: the project repositories, any status
	// short of purged, a tool's create may bring the code log to.
	MaxRepos int
	// RemoteCredentials is code.remote_credentials: the variables a mirror or
	// an import a request asks for may name, each for the hosts it declares
	// ([remoteCredentialRefusal]).
	RemoteCredentials config.CodeRemoteCredentials
}

// ScratchOf is the lifecycle policy c states, its defaults applied — THE ONE
// CONVERSION, read by the lifecycle store's decide and the retention pass
// alike, so a create and an expiry are held to one reading of the document.
func ScratchOf(c config.Code) LifecyclePolicy {
	idleDays, maxPerSeat := c.Scratch.Resolved()
	return LifecyclePolicy{
		ScratchMaxPerSeat: maxPerSeat,
		ScratchIdle:       time.Duration(idleDays) * 24 * time.Hour,
		MaxRepos:          config.CodeMaxRepos,
		RemoteCredentials: c.RemoteCredentials,
	}
}

// lifecycleActor is who a lifecycle record names as its decider: a seat by
// its handle, as an agent; a person by the human seat they hold, as an
// operator, with the credential they asked through beside it — the name
// iam.ActorFor gives them, as this log's eviction gate names its operator.
func lifecycleActor(p Principal) Actor {
	if p.Kind == PrincipalAgent {
		return Actor{ID: p.Seat, Kind: ActorAgent}
	}
	return Actor{ID: p.Seat, Kind: ActorOperator, OperatorID: p.OperatorID}
}

// settingsOf is a repository's settings as a record carries them: its row,
// with its rules whole, path owners and mirrors read beside it in the same
// decide ([protectionsIn], [pathOwnersIn], [remotesIn]). A record carries the
// settings WHOLE, so one formed from the row alone would drop every merge
// gate, path owner and mirror.
func settingsOf(r RepoRef, rules []Protection, owners []PathOwner, remotes repoRemotes) RepoSettings {
	return RepoSettings{
		ManagedBy: r.ManagedBy, Kind: r.Kind, Owner: r.Owner, DefaultBranch: r.DefaultBranch,
		Description: r.Description, Archived: r.Status == RepoStatusArchived, Visibility: r.Visibility,
		Search: r.Search, Protections: slices.Clone(rules), PathOwners: slices.Clone(owners),
		MirrorFrom: remotes.mirrorFrom(), MirrorTo: remotes.mirrorTo(),
	}
}

// pathOwnersAdded is every path owner req gives globs to: a settings change's
// additions, and a create's whole list — what the deciding node's chart must
// hold, whoever asks.
func pathOwnersAdded(req LifecycleRequest) []PathOwner {
	switch {
	case req.Kind == LifecycleSettings && req.Change.PathOwners != nil:
		return req.Change.PathOwners.Add
	case req.Kind == LifecycleCreate:
		return req.Create.PathOwners
	}
	return nil
}

// mirrorsAsked is what of a repository's mirrors or its import req asks for,
// as a refusal names it — "" for none: a create carrying a pull mirror, a push
// mirror or an import, or a settings change naming either mirror, whether it
// sets one or removes it.
func mirrorsAsked(req LifecycleRequest) string {
	switch {
	case req.Kind == LifecycleCreate && req.Import != nil:
		return "to create " + req.Name + " filled by an import"
	case req.Kind == LifecycleCreate && (req.Create.MirrorFrom != nil || req.Create.MirrorTo != nil):
		return "to create " + req.Name + " with a mirror"
	case req.Kind == LifecycleSettings && req.Change.mirrors():
		return "to change a repository's mirror"
	}
	return ""
}

// lifecycleRefusal is whether actor may ask req, and the sentence why not:
// repo as it stands (but for a create) with its rules WHOLE, gates included;
// next as the request leaves it (zero where the grant stays) with nextRules;
// owners the snapshot's path owners; slices nil where the kind judges none.
// THE ONE JUDGEMENT of who may ([askerLifecycleRefusal]): a bound person
// maintains every tool-made repository; a seat what its grant maintains
// ([GrantOf]), as the repository stands and as the change leaves it, but never
// a seat-owned project ([seatProjectRefusal]), a mirror or an import (U49 a),
// a loosened protection ([loosenings]) or a glob taken from a gating path
// owner ([gatingOwnersTaken]): with maintain alone deciding, a lead steered by
// what it read could lift main's protection and force it. Then for whoever the
// seat's turn works for ([ceilingLifecycleRefusal]).
func lifecycleRefusal(req LifecycleRequest, repo RepoRef, rules []Protection, next RepoRef,
	nextRules []Protection, owners []PathOwner, roster Roster) (bool, string) {
	if refused, why := askerLifecycleRefusal(req, repo, rules, next, nextRules, owners, roster); refused ||
		req.Ceiling == nil {
		return refused, why
	}
	return ceilingLifecycleRefusal(req, repo, rules, next, nextRules, owners, roster)
}

// ceilingLifecycleRefusal is the requester ceiling of a seat's request
// (M3-decisions U40 (a), [WriteCeiling]), judged once the seat itself may: in
// a turn a colleague SEAT woke, the request is decided AGAIN as that colleague
// asking it, from the same rules, chart and snapshot, so the ceiling cannot
// drift from the rules it bounds; in one whoever may change nothing woke
// ([WriteCeilingNobody]), it is refused. EXCEPT THE SEAT'S OWN WORK
// ([steeredOwnWork]), which whoever woke the turn steers, as
// authz.DecideWithin spares a steerable verb on what an agent owns.
func ceilingLifecycleRefusal(req LifecycleRequest, repo RepoRef, rules []Protection, next RepoRef,
	nextRules []Protection, owners []PathOwner, roster Roster) (bool, string) {
	if steeredOwnWork(req, repo, next) {
		return false, ""
	}
	what := lifecycleWhat(req, repo)
	if req.Ceiling.Kind != WriteCeilingSeat {
		return true, fmt.Sprintf("this work is for whoever started this turn, who may change nothing of this "+
			"company's code, so seat %s may not %s for them: they steer only its own work — creating its own "+
			"scratch repository, and the settings and protections of a repository it owns", req.Actor.Seat, what)
	}
	asked := req
	asked.Actor, asked.Ceiling = Principal{Kind: PrincipalAgent, Seat: req.Ceiling.Seat}, nil
	if refused, why := askerLifecycleRefusal(asked, repo, rules, next, nextRules, owners, roster); refused {
		return true, fmt.Sprintf("this work is for seat %s, whose ask started this turn, so seat %s may %s "+
			"only where %s could itself, and it could not: %s", req.Ceiling.Seat, req.Actor.Seat, what,
			req.Ceiling.Seat, why)
	}
	return false, ""
}

// steeredOwnWork reports whether req is the asking seat's OWN WORK
// ([ceilingLifecycleRefusal]): a create of its own scratch repository, and,
// of a repository it owns, a protection or a settings change that keeps its
// owner and visibility. NEVER what discloses it, hands it on or retires it (a
// visibility, an owner, an archive, a delete, a restore, a rename others clone
// it by), as sharing, transferring and trashing an artifact are never steered.
func steeredOwnWork(req LifecycleRequest, repo, next RepoRef) bool {
	own := Owner{Kind: OwnerSeat, Ref: req.Actor.Seat}
	switch req.Kind {
	case LifecycleCreate:
		return next.Kind == RepoScratch && next.Owner == own
	case LifecycleProtect:
		return repo.Owner == own
	case LifecycleSettings:
		return repo.Owner == own && next.Owner == own && next.Visibility == repo.Visibility
	}
	return false
}

// lifecycleWhat is req as a refusal names it.
func lifecycleWhat(req LifecycleRequest, repo RepoRef) string {
	if req.Kind == LifecycleCreate {
		return "create " + req.Name
	}
	return string(req.Kind) + " " + repo.Name
}

// askerLifecycleRefusal is [lifecycleRefusal] for the request's own actor,
// with no ceiling. Refused for every actor, a person's included: a rename into
// the other kind's name form ([renameForm]), and a path owner the chart lacks,
// who is nobody to ask a review of (naming one grants nothing, [PathOwner]).
// A person creates a project for any owner the chart holds, never a scratch
// repository, which only the seat whose handle it carries creates. A seat's
// project create takes the owning unit's effective lead at full_access, its
// scratch create its own handle at full_access ([scratchCreateRefusal]), and
// its hold only a grant that reads.
func askerLifecycleRefusal(req LifecycleRequest, repo RepoRef, rules []Protection, next RepoRef,
	nextRules []Protection, owners []PathOwner, roster Roster) (bool, string) {
	actor := req.Actor
	if req.Kind == LifecycleRename {
		if why := renameForm(repo, req.Name); why != "" {
			return true, why
		}
	}
	for _, po := range pathOwnersAdded(req) {
		if !rosterHolds(roster, po.Owner) {
			return true, fmt.Sprintf("the path owner %s is no %s of the chart", ownerWords(po.Owner),
				po.Owner.Kind)
		}
	}
	if actor.Kind == PrincipalOperator {
		switch {
		case req.Kind == LifecycleCreate && next.Kind == RepoScratch:
			return true, fmt.Sprintf("%s is a seat's scratch repository's name: a scratch repository "+
				"belongs to the seat whose handle it carries, and only that seat creates it; create a "+
				"project repository", req.Name)
		case req.Kind == LifecycleCreate && !rosterHolds(roster, next.Owner):
			return true, fmt.Sprintf("the owner %s %s is no %s of the chart", next.Owner.Kind,
				next.Owner.Ref, next.Owner.Kind)
		case req.Kind == LifecycleSettings && next.Owner != repo.Owner && !rosterHolds(roster, next.Owner):
			return true, fmt.Sprintf("the owner %s %s is no %s of the chart", next.Owner.Kind,
				next.Owner.Ref, next.Owner.Kind)
		}
		return false, ""
	}
	// A MIRROR AND AN IMPORT ARE A PERSON'S (U49 a), whatever the seat's
	// grant, its unit's lead included: a pull mirror and an import dial
	// another host for the company, a push mirror sends its code to one.
	// Asked first, so the seat hears this rather than some grant rule.
	if what := mirrorsAsked(req); what != "" {
		return true, fmt.Sprintf("only a person sets a repository's mirror or import, and seat %s asked %s: "+
			"a pull mirror and an import dial another host for the company, and a push mirror sends its "+
			"code to one", actor.Seat, what)
	}
	switch req.Kind {
	case LifecycleHold:
		if g := GrantOf(actor, repo, roster); !g.MayRead() {
			return true, g.ReadRefusal()
		}
		return false, ""
	case LifecycleCreate:
		if next.Kind == RepoScratch {
			return scratchCreateRefusal(actor, req.Name, next, roster)
		}
		if !rosterHolds(roster, next.Owner) {
			return true, fmt.Sprintf("the owner %s %s is no %s of the chart", next.Owner.Kind,
				next.Owner.Ref, next.Owner.Kind)
		}
		if next.Owner.Kind != OwnerUnit {
			return true, seatProjectRefusal(actor, "create the project repository "+req.Name+" owned by "+
				ownerWords(next.Owner))
		}
		if g := GrantOf(actor, next, roster); g.Access < AccessMaintain {
			return true, maintainRefusal(g, "create a project repository owned by "+ownerWords(next.Owner))
		}
		return false, ""
	}
	if g := GrantOf(actor, repo, roster); g.Access < AccessMaintain {
		return true, maintainRefusal(g, string(req.Kind)+" "+repo.Name)
	}
	// A PROTECTION BINDS EVERY SEAT: maintain adds or tightens a rule, and
	// loosening one is a person's, the gate's path owners included where it
	// makes them gating. Judged against the rules read whole in this snapshot
	// (only those carry a gate), so two requests cannot loosen one between them.
	switch req.Kind {
	case LifecycleProtect:
		if opens := loosenings(rules, nextRules, req.Protect.Pattern); len(opens) > 0 {
			return true, fmt.Sprintf("only a person may remove or loosen the protection on %s, and this "+
				"change %s; a seat, its unit's lead included, may add a rule or tighten one",
				req.Protect.Pattern, words.And(saidAll(opens)))
		}
	case LifecycleSettings:
		if gating, taken := gatingOwnersTaken(rules, owners, req.Change.PathOwners); len(taken) > 0 {
			return true, fmt.Sprintf("only a person may take a glob from a path owner of %s, whose path "+
				"owners gate its merges where %s owners_approve — a merge waits for an approval eligible "+
				"for every owned glob it touches — and this change takes path_owners' %s; a seat, its unit's "+
				"lead included, may give a path owner globs", repo.Name, gating, words.And(saidAll(taken)))
		}
	}
	// AS THE CHANGE LEAVES IT TOO: a seat cannot hand a repository to an
	// owner, or narrow it to a visibility, under which it would not maintain
	// it (it could not take it back), nor hand a project to any seat
	// ([seatProjectRefusal]).
	if req.Kind == LifecycleSettings && (next.Owner != repo.Owner || next.Visibility != repo.Visibility) {
		if next.Owner != repo.Owner && !rosterHolds(roster, next.Owner) {
			return true, fmt.Sprintf("the owner %s %s is no %s of the chart", next.Owner.Kind,
				next.Owner.Ref, next.Owner.Kind)
		}
		if next.Owner != repo.Owner && next.Owner.Kind != OwnerUnit {
			return true, seatProjectRefusal(actor, "give "+repo.Name+" to "+ownerWords(next.Owner))
		}
		if g := GrantOf(actor, next, roster); g.Access < AccessMaintain {
			return true, fmt.Sprintf("seat %s may not leave %s owned by %s and visible to %s: it would not "+
				"maintain it there, so it could not take it back — %s", actor.Seat, repo.Name,
				ownerWords(next.Owner), next.Visibility, maintainRefusal(g, "maintain it"))
		}
	}
	return false, ""
}

// renameForm is why renaming repo to name would make it read as the other
// kind, or "": a scratch repository keeps its seat's handle and its form, and
// a project stays one label.
func renameForm(repo RepoRef, name string) string {
	handle, scratch := gitref.ScratchName(name)
	switch {
	case repo.Kind == RepoScratch && !scratch:
		return fmt.Sprintf("%s is a scratch repository, and a scratch repository keeps its seat's "+
			"<handle>.<slug> form: %s is a project's name", repo.Name, name)
	case repo.Kind == RepoScratch && handle != repo.Owner.Ref:
		return fmt.Sprintf("%s is seat %s's scratch repository, and a scratch repository keeps its seat's "+
			"handle: %s names seat %s", repo.Name, repo.Owner.Ref, name, handle)
	case repo.Kind != RepoScratch && scratch:
		return fmt.Sprintf("%s is a project repository, and a project repository's name is one label: a "+
			"name with a dot, %s, is seat %s's own scratch repository", repo.Name, name, handle)
	}
	return ""
}

// scratchCreateRefusal is whether a seat may create the scratch repository
// next, named name: its own handle, at full_access, owning it.
func scratchCreateRefusal(actor Principal, name string, next RepoRef, roster Roster) (bool, string) {
	handle, _ := gitref.ScratchName(name)
	if handle != actor.Seat {
		if !org.ValidHandle(actor.Seat) || !gitref.ValidProjectName(actor.Seat) {
			return true, fmt.Sprintf("%s is not a host-name label (lowercase letters, digits and hyphens, "+
				"starting and ending with a letter or a digit, at most %d), so it cannot name a scratch "+
				"repository", actor.Seat, gitref.MaxRepoNameBytes)
		}
		return true, fmt.Sprintf("a scratch repository is its seat's own and carries its handle: seat %s "+
			"names one %s.<slug>, and %s is seat %s's", actor.Seat, actor.Seat, name, handle)
	}
	if next.Owner != (Owner{Kind: OwnerSeat, Ref: actor.Seat}) {
		return true, fmt.Sprintf("a scratch repository is owned by the seat whose handle it carries, "+
			"%s, and not by %s", actor.Seat, ownerWords(next.Owner))
	}
	seat, ok := roster.Seat(actor.Seat)
	switch {
	case !ok || seat.Human:
		return true, fmt.Sprintf("%s is no agent seat of the chart", actor.Seat)
	case seat.Tier != TierFullAccess:
		return true, fmt.Sprintf("seat %s's role.code.access is %s, and a scratch repository is "+
			"created by a seat at %s, which may push to it", actor.Seat, seat.Tier, TierFullAccess)
	}
	return false, ""
}

// maintainRefusal is the sentence of a seat whose grant g does not maintain
// what it asked to do.
func maintainRefusal(g Grant, what string) string {
	if g.none != "" {
		return fmt.Sprintf("seat %s may not %s: %s", g.Principal.Seat, what, g.none)
	}
	return fmt.Sprintf("seat %s may not %s: it holds %s (role.code.access %s, %s by the chart) and "+
		"this takes maintain — the owning unit's effective lead at %s, or the seat a scratch "+
		"repository belongs to", g.Principal.Seat, what, g.Access, g.Tier.spelled(), g.Relation,
		TierFullAccess)
}

// seatProjectRefusal is the sentence of a seat that asked to do what, which
// would leave a PROJECT owned by a seat, its own or another's. A seat's own
// repositories are its scratch repositories, capped (code.scratch.max_per_seat)
// and expired (code.scratch.idle_days); a seat-owned project is neither, bound
// only by the company-wide repo_limit, so one seat steered by what it read
// could fill that cap. Only a person makes a project a seat's.
func seatProjectRefusal(actor Principal, what string) string {
	return fmt.Sprintf("seat %s may not %s: a seat's own repositories are its scratch repositories, "+
		"named %s.<slug>, which code.scratch.max_per_seat caps and code.scratch.idle_days expires — a seat "+
		"makes a project, and hands one on, only for a unit whose effective lead it is, and only a person "+
		"makes a project a seat's", actor.Seat, what, actor.Seat)
}

// ownerWords is an owner as a sentence names it.
func ownerWords(o Owner) string { return fmt.Sprintf("%s %s", o.Kind, o.Ref) }

// rosterHolds reports whether the chart holds owner: a unit it resolves, or a
// seat it has.
func rosterHolds(roster Roster, o Owner) bool {
	switch o.Kind {
	case OwnerUnit:
		return o.Ref != "" && roster.Within(o.Ref, o.Ref)
	case OwnerSeat:
		_, ok := roster.Seat(o.Ref)
		return ok
	}
	return false
}

// lifecycleDecision is what one decide of a lifecycle request concluded,
// reset at the top of every round.
type lifecycleDecision struct {
	// wrote reports a record formed.
	wrote bool
	// refusal and detail are a refusal's; empty where the request was not
	// refused.
	refusal LifecycleRefusal
	detail  string
	// row is the repository as the decide read it — or, for a create, as
	// its record will make it.
	row RepoRef
	// rule is a protect request's pattern's rule as the decide resolved it,
	// whole (the snapshot's, where no record is needed); nil where the
	// pattern is left no rule ([LifecycleResult.Rule]).
	rule *Protection
}

// refuse records a refusal.
func (d *lifecycleDecision) refuse(r LifecycleRefusal, format string, args ...any) {
	d.refusal, d.detail = r, fmt.Sprintf(format, args...)
}

// Lifecycle decides req in ONE snapshot of its subject (the name's for a
// create and a rename, the repository's otherwise), publishes its record under
// req.OpID and reads the repository back at its position. A repeated op id is
// answered from the ledger, and a create whose ledger row was swept from the
// repository its operation derives ([RepoIDOf]).
//
// A REFUSAL IS AN ANSWER ([LifecycleResult.Refusal]), nothing published; so is
// statelog.OutcomeUnknown, which the caller retries as the same operation. An
// ERROR is a request this node could not decide: [ErrInvalid] for one no node
// could, [ErrNotServing] for one this node RAN NOTHING of (no lifecycle
// decide, no chart, behind the configuration, or refused by the code log), so
// the estate's router asks the next data node.
func (s *Store) Lifecycle(ctx context.Context, req LifecycleRequest) (LifecycleResult, error) {
	if err := req.Validate(); err != nil {
		return LifecycleResult{}, err
	}
	switch {
	case s.seatRules == nil || s.policy == nil:
		return LifecycleResult{}, fmt.Errorf("%w: this node's code store decides no lifecycle request",
			ErrNotServing)
	case s.current != nil && !s.current():
		// EVERY KIND READS THE CHART, a person's included: the revision this
		// node failed to apply may be the one that took the actor's grant away.
		return LifecycleResult{}, fmt.Errorf("%w: this node is behind the company's configuration and "+
			"decides no lifecycle request from the chart the fleet replaced", ErrNotServing)
	}
	rules, ok := s.seatRules()
	if !ok || rules.Roster == nil {
		return LifecycleResult{}, fmt.Errorf("%w: this node holds no chart to judge a lifecycle request by",
			ErrNotServing)
	}
	policy := s.policy()
	noGitlet, err := s.mirrorPerson(ctx, req, rules.Roster)
	if err != nil {
		return LifecycleResult{}, err
	}
	switch req.Kind {
	case LifecycleCreate:
		return s.lifecycleCreate(ctx, req, rules.Roster, policy, noGitlet)
	case LifecycleRename:
		return s.lifecycleRename(ctx, req, rules.Roster)
	}
	return s.lifecycleRepo(ctx, req, rules.Roster, policy, noGitlet)
}

// mirrorPerson reports whether the person a push mirror req sets would push
// as uses no Gitlet, read from the identity directory BEFORE the decide, which
// reads only its snapshot ([MirrorSeatRefusal], ADR-0110); false for a request
// that sets no push mirror as a HUMAN seat: a mirror seat it does not choose
// is judged by the chart alone (an owner or visibility changed under it
// moves no person's app), and the push checks the directory again before
// every push. A directory that cannot answer is [ErrNotServing], so the router
// asks the next data node rather than refuse somebody who may well use the
// app.
func (s *Store) mirrorPerson(ctx context.Context, req LifecycleRequest, roster Roster) (bool, error) {
	var as string
	switch {
	case req.Kind == LifecycleCreate && req.Create != nil && req.Create.MirrorTo != nil:
		as = req.Create.MirrorTo.As
	case req.Kind == LifecycleSettings && req.Change != nil && req.Change.MirrorTo != nil:
		as = req.Change.MirrorTo.As
	}
	if as == "" {
		return false, nil
	}
	if seat, ok := roster.Seat(as); !ok || !seat.Human {
		return false, nil
	}
	if s.people == nil {
		return false, fmt.Errorf("%w: this node's code store reads no identity directory, which a push mirror "+
			"pushing as a person's seat is judged by", ErrNotServing)
	}
	p, err := s.people.Requester(ctx, as)
	if err != nil {
		return false, fmt.Errorf("%w: the identity directory could not say whether the person holding %q uses "+
			"Gitlet, which a push mirror pushing as their seat is judged by: %w", ErrNotServing, as, err)
	}
	return !p.Can(iam.GrantGitlet), nil
}

// lifecycleCreate decides a tool's create, on the NAME's subject; noGitlet is
// [Store.mirrorPerson]'s answer for the push mirror it sets.
func (s *Store) lifecycleCreate(ctx context.Context, req LifecycleRequest, roster Roster,
	policy LifecyclePolicy, noGitlet bool) (LifecycleResult, error) {

	id, _ := RepoIDOf(req.OpID)
	token := NameToken(req.Name)
	subject := NameSubject(req.Name)
	scope := []string{NamePath(token), RepoPath(id)}
	settings := *req.Create
	settings.ConfigEpoch = 0
	create := CreateRepo{RepoID: id, Name: req.Name, Settings: settings, Import: req.Import}
	at := s.now()
	var d lifecycleDecision
	result, err := s.publisher.Publish(ctx, statelog.Request{
		Subject: subject.statelog(), Scope: statelog.ScopeSet{Paths: scope},
		OpID: req.OpID, Pattern: statelog.PatternArbitrated,
		Decide: func(tx *sql.Tx, stamp statelog.Stamp) (statelog.Decision, error) {
			d = lifecycleDecision{}
			cp, err := checkpointIn(ctx, tx)
			if err != nil {
				return statelog.Decision{}, err
			}
			// THE NEW REPOSITORY, as its record will make it: what the
			// grant is judged on, and the answer's row while it is
			// pending. A refusal answers no row: nothing was made.
			made := RepoRef{ID: id, Name: req.Name, Status: create.status(), ManagedBy: ManagedTools,
				Kind: settings.Kind, Owner: settings.Owner, Visibility: settings.Visibility,
				Search: settings.Search, DefaultBranch: settings.DefaultBranch,
				Description: settings.Description, Protections: pushRules(settings.Protections),
				Mirrored: settings.MirrorFrom != nil, Position: cp.At}
			holder, redirect, found, err := claimRowIn(ctx, tx, token)
			switch {
			case err != nil:
				return statelog.Decision{}, err
			case found && holder == id:
				// THIS OPERATION'S OWN REPOSITORY, its ledger row swept: the
				// create landed, and is answered from the row.
				v, present, err := repoViewIn(ctx, tx, id, cp.At)
				if err != nil {
					return statelog.Decision{}, err
				}
				if present {
					d.row = v.ref
				}
				return statelog.Decision{}, nil
			case found:
				d.refuse(LifecycleNameTaken, "%s", s.takenDetail(ctx, tx, req.Name, holder, redirect))
				return statelog.Decision{}, nil
			}
			if purged, err := purgedIn(ctx, tx, id); err != nil || purged {
				if purged {
					d.refuse(LifecycleRepoDeleted, "%s", RepoGone{ID: id, Name: req.Name, Purged: true,
						ManagedBy: ManagedTools}.Detail())
				}
				return statelog.Decision{}, err
			}
			if refused, why := lifecycleRefusal(req, RepoRef{}, nil, made, nil, nil, roster); refused {
				d.refuse(LifecycleNotPermitted, "%s", why)
				return statelog.Decision{}, nil
			}
			if m := settings.MirrorTo; m != nil {
				if why := MirrorSeatRefusal(m.As, made, roster, noGitlet); why != "" {
					d.refuse(LifecycleNotPermitted, "%s", why)
					return statelog.Decision{}, nil
				}
			}
			if why := remoteCredentialRefusal(req, policy.RemoteCredentials); why != "" {
				d.refuse(LifecycleNotPermitted, "%s", why)
				return statelog.Decision{}, nil
			}
			if settings.Kind == RepoScratch {
				if policy.ScratchMaxPerSeat == 0 {
					d.refuse(LifecycleScratchLimit, "this company allows no scratch repositories: "+
						"code.scratch.max_per_seat is 0")
					return statelog.Decision{}, nil
				}
				var held int
				if err := tx.QueryRowContext(ctx, scratchCountSQL, settings.Owner.Ref).Scan(&held); err != nil {
					return statelog.Decision{}, fmt.Errorf("gitlet: count seat %s's scratch repositories: %w",
						settings.Owner.Ref, err)
				}
				if held >= policy.ScratchMaxPerSeat {
					d.refuse(LifecycleScratchLimit, "seat %s holds %d scratch repositories, the most "+
						"code.scratch.max_per_seat allows (%d) — a deleted one counts until its purge "+
						"(code.deleted_retention_days) frees its room; delete one, or reuse one",
						settings.Owner.Ref, held, policy.ScratchMaxPerSeat)
					return statelog.Decision{}, nil
				}
			} else {
				var held int
				switch err := tx.QueryRowContext(ctx, kindCountSQL, string(RepoProject)).Scan(&held); {
				case errors.Is(err, sql.ErrNoRows):
					// No project counted in yet.
				case err != nil:
					return statelog.Decision{}, fmt.Errorf("gitlet: count the project repositories: %w", err)
				}
				if held >= policy.MaxRepos {
					d.refuse(LifecycleRepoLimit, "Gitlet holds %d project repositories, the most "+
						"it may (config.CodeMaxRepos, %d) — declared ones and deleted ones until their "+
						"purge included; delete one first", held, policy.MaxRepos)
					return statelog.Decision{}, nil
				}
			}
			d.wrote, d.row = true, made
			return recordFor(stamp, subject, OpCreate, scope, req.OpID, lifecycleActor(req.Actor), create, at)
		},
	})
	return s.lifecycleAnswer(ctx, req, id, result, err, d, func(back RepoRef) (LifecycleRefusal, string) {
		if back.Name != req.Name {
			return LifecycleStale, fmt.Sprintf("the create's record applied and %s does not hold the name "+
				"%s here; read the repository again", id, req.Name)
		}
		return "", ""
	})
}

// takenDetail is why a name is taken: the repository holding it, or the one
// it still redirects to and until when.
func (s *Store) takenDetail(ctx context.Context, tx *sql.Tx, name, holder string, redirect sql.NullInt64) string {
	if redirect.Valid {
		until := store.DecodeTime(redirect.Int64).UTC().Format(time.RFC3339)
		current, found, err := repoNameIn(ctx, tx, holder)
		if err != nil || !found {
			// THE REPOSITORY IS GONE and its old name is still reserved: a
			// purge releases the name a repository holds, and an old one
			// ends where every redirect does, at its window's end.
			return fmt.Sprintf("%s is the old name of a renamed repository that has since been purged, "+
				"and it stays reserved until %s (gitlet.RedirectWindow after the rename); choose another "+
				"name", name, until)
		}
		return fmt.Sprintf("%s was renamed to %s, and the old name redirects to it until %s "+
			"(gitlet.RedirectWindow after the rename); choose another name", name, current, until)
	}
	return fmt.Sprintf("%s is another repository's name (a deleted one's included, until its purge); "+
		"choose another name", name)
}

// lifecycleRename decides a rename, on the NEW name's subject. The scope names
// the old name too, which is read before the decide — the request's scope is
// stated before its decide runs — and held to the row inside it.
func (s *Store) lifecycleRename(ctx context.Context, req LifecycleRequest, roster Roster) (LifecycleResult,
	error) {

	from, found, err := s.repoName(ctx, req.RepoID)
	switch {
	case err != nil:
		return LifecycleResult{}, err
	case !found:
		return LifecycleResult{}, fmt.Errorf("%w: %s", ErrRepoNotFound, req.RepoID)
	}
	token := NameToken(req.Name)
	subject := NameSubject(req.Name)
	scope := []string{NamePath(token), RepoPath(req.RepoID)}
	if from != req.Name {
		scope = append(scope, NamePath(NameToken(from)))
	}
	at := s.now()
	var d lifecycleDecision
	result, err := s.publisher.Publish(ctx, statelog.Request{
		Subject: subject.statelog(), Scope: statelog.ScopeSet{Paths: scope},
		OpID: req.OpID, Pattern: statelog.PatternArbitrated,
		Decide: func(tx *sql.Tx, stamp statelog.Stamp) (_ statelog.Decision, err error) {
			d = lifecycleDecision{}
			cp, err := checkpointIn(ctx, tx)
			if err != nil {
				return statelog.Decision{}, err
			}
			v, present, err := repoViewIn(ctx, tx, req.RepoID, cp.At)
			switch {
			case err != nil:
				return statelog.Decision{}, err
			case !present:
				return statelog.Decision{}, s.goneOrMissing(ctx, tx, req.RepoID, &d)
			}
			d.row = v.ref
			if refusal := toolRepoRefusal(v.ref, &d); refusal {
				return statelog.Decision{}, nil
			}
			if refused, why := lifecycleRefusal(req, v.ref, nil, RepoRef{}, nil, nil, roster); refused {
				d.refuse(LifecycleNotPermitted, "%s", why)
				return statelog.Decision{}, nil
			}
			if v.ref.Name == req.Name {
				// ALREADY ITS NAME: nothing to write.
				return statelog.Decision{}, nil
			}
			if v.ref.Name != from {
				// RENAMED SINCE THE SCOPE WAS STATED: this decide's scope
				// names the old name the request did not see.
				d.refuse(LifecycleStale, "%s was renamed to %s while this request was decided; read it "+
					"again", from, v.ref.Name)
				return statelog.Decision{}, nil
			}
			holder, redirect, taken, err := claimRowIn(ctx, tx, token)
			switch {
			case err != nil:
				return statelog.Decision{}, err
			case taken && (holder != req.RepoID || !redirect.Valid):
				// ITS OWN REDIRECTING OLD NAME may be taken back; any other
				// holder keeps the name.
				d.refuse(LifecycleNameTaken, "%s", s.takenDetail(ctx, tx, req.Name, holder, redirect))
				return statelog.Decision{}, nil
			}
			d.wrote = true
			return recordFor(stamp, subject, OpRename, scope, req.OpID, lifecycleActor(req.Actor),
				Rename{RepoID: req.RepoID, From: from, To: req.Name}, at)
		},
	})
	return s.lifecycleAnswer(ctx, req, req.RepoID, result, err, d, func(back RepoRef) (LifecycleRefusal, string) {
		if back.Name != req.Name {
			// TWO RENAMES OF ONE REPOSITORY arbitrate on two name subjects,
			// so both land: the second applies as nothing (its apply finds
			// the row no longer under From), and is answered so.
			return LifecycleStale, fmt.Sprintf("another rename of the repository landed first: it is %s, "+
				"and this rename to %s applied as nothing", back.Name, req.Name)
		}
		return "", ""
	})
}

// lifecycleRepo decides every kind on the repository's own subject: a
// settings change, an archive or unarchive, a delete, a restore, a protection
// and a hold, under the epoch's lifecycle policy.
func (s *Store) lifecycleRepo(ctx context.Context, req LifecycleRequest, roster Roster,
	policy LifecyclePolicy, noGitlet bool) (LifecycleResult, error) {

	subject := RepoSubject(req.RepoID)
	scope := []string{RepoPath(req.RepoID)}
	at := s.now()
	var d lifecycleDecision
	pub := statelog.Request{
		Subject: subject.statelog(), Scope: statelog.ScopeSet{Paths: scope},
		OpID: req.OpID, Pattern: statelog.PatternArbitrated,
		Decide: func(tx *sql.Tx, stamp statelog.Stamp) (statelog.Decision, error) {
			d = lifecycleDecision{}
			cp, err := checkpointIn(ctx, tx)
			if err != nil {
				return statelog.Decision{}, err
			}
			v, present, err := repoViewIn(ctx, tx, req.RepoID, cp.At)
			switch {
			case err != nil:
				return statelog.Decision{}, err
			case !present:
				return statelog.Decision{}, s.goneOrMissing(ctx, tx, req.RepoID, &d)
			}
			d.row = v.ref
			// ITS RULES WHOLE, PATH OWNERS AND MIRRORS, which no RepoRef
			// carries: every kind but a hold writes the settings whole, or
			// decides from them.
			var (
				rules   []Protection
				owners  []PathOwner
				remotes repoRemotes
			)
			if req.Kind != LifecycleHold {
				if rules, err = protectionsIn(ctx, tx, req.RepoID); err != nil {
					return statelog.Decision{}, err
				}
				if owners, err = pathOwnersIn(ctx, tx, req.RepoID); err != nil {
					return statelog.Decision{}, err
				}
				if remotes, err = remotesIn(ctx, tx, req.RepoID); err != nil {
					return statelog.Decision{}, err
				}
			}
			var (
				payload any
				op      OpKind
			)
			if req.Kind == LifecycleHold {
				payload, op, err = decideHold(ctx, tx, req, v.ref, roster, &d)
			} else {
				payload, op, err = s.decideOnRepo(req, v.ref, rules, owners, remotes, roster, policy, noGitlet, &d)
			}
			if err != nil || payload == nil {
				return statelog.Decision{}, err
			}
			d.wrote = true
			return recordFor(stamp, subject, op, scope, req.OpID, lifecycleActor(req.Actor), payload, at)
		},
	}
	if req.Kind == LifecycleHold {
		// DECIDED AT THE READ IT ORDERS: a node behind the turn's own read of
		// the repository waits for it, and answers that it is behind rather
		// than refuse from rows older than what the turn has just read.
		pub.Session = req.Seen
	}
	result, err := s.publisher.Publish(ctx, pub)
	return s.lifecycleAnswer(ctx, req, req.RepoID, result, err, d, nil)
}

// decideOnRepo is the decide of a kind on the repository's own subject but a
// hold's ([decideHold]), from its row v, its rules whole, its path owners and
// its mirrors, under the epoch's lifecycle policy: the record's payload and op,
// or nil where the request is refused (d says why) or writes nothing. An error
// is the request's own fault.
func (s *Store) decideOnRepo(req LifecycleRequest, v RepoRef, rules []Protection, owners []PathOwner,
	remotes repoRemotes, roster Roster, policy LifecyclePolicy, noGitlet bool,
	d *lifecycleDecision) (any, OpKind, error) {

	// A DELETED REPOSITORY IS A DELETE'S AND A RESTORE'S TO ANSWER: the one
	// answers it from the row, the other brings it back. Every other kind is
	// refused on it as on one being purged.
	deletedAnswers := v.Status == RepoStatusDeleted && (req.Kind == LifecycleDelete || req.Kind == LifecycleRestore)
	if !deletedAnswers && toolRepoRefusal(v, d) {
		return nil, "", nil
	}
	if deletedAnswers && v.ManagedBy != ManagedTools {
		toolRepoRefusal(v, d)
		return nil, "", nil
	}
	if refused, why := archiveRefusal(req, v, remotes); refused {
		d.refuse(LifecycleNotPermitted, "%s", why)
		return nil, "", nil
	}
	next := settingsOf(v, rules, owners, remotes)
	nextRef := v
	switch req.Kind {
	case LifecycleSettings:
		c := req.Change
		if c.mirrors() {
			// A SCRATCH REPOSITORY TAKES NO MIRROR, a person's ask included:
			// it is its seat's own experiment. An ARCHIVED one takes no sync,
			// so it is no pull mirror. Refused here, naming why, rather than by
			// the settings' validation as invalid.
			switch {
			case v.Kind == RepoScratch:
				d.refuse(LifecycleNotPermitted, "%s is a scratch repository, which takes no mirror: it is its "+
					"seat's own", v.Name)
				return nil, "", nil
			case v.Status == RepoStatusArchived && c.MirrorFrom != nil && c.MirrorFrom.URL != "":
				d.refuse(LifecycleNotPermitted, "%s is archived and takes no sync, so it is no pull mirror: "+
					"unarchive it first", v.Name)
				return nil, "", nil
			}
			c.applyMirrors(&next)
		}
		if c.Description != nil {
			next.Description = *c.Description
		}
		if c.DefaultBranch != nil {
			next.DefaultBranch = *c.DefaultBranch
		}
		if c.Visibility != nil {
			next.Visibility = *c.Visibility
		}
		if c.Search != nil {
			// A SCRATCH REPOSITORY IS SEARCHED WITH GREP, a person's ask
			// included: an index would be kept on every Gitlet node holding a
			// repository deleted once idle. Refused here, naming why.
			if v.Kind == RepoScratch && *c.Search == SearchIndexed {
				d.refuse(LifecycleNotPermitted, "%s is a scratch repository, which is searched with %s: it is "+
					"its seat's own experiment, and no index is kept for one — a search that names it reads it",
					v.Name, SearchGrep)
				return nil, "", nil
			}
			next.Search = *c.Search
		}
		if c.Owner != nil {
			if v.Kind == RepoScratch && *c.Owner != v.Owner {
				d.refuse(LifecycleNotPermitted, "%s is a scratch repository, which stays the seat's own "+
					"whose handle it carries", v.Name)
				return nil, "", nil
			}
			next.Owner = *c.Owner
		}
		if c.PathOwners != nil {
			if v.Kind == RepoScratch {
				d.refuse(LifecycleNotPermitted, "%s is a scratch repository, which takes no path owners: it "+
					"is its seat's own", v.Name)
				return nil, "", nil
			}
			// RESOLVED AGAINST THE ROWS THIS DECIDE READ, so a change to one
			// owner's globs keeps every other's — and another request's
			// globs added to the same owner meanwhile.
			next.PathOwners = c.PathOwners.applyTo(next.PathOwners)
		}
		nextRef.Owner, nextRef.Visibility = next.Owner, next.Visibility
	case LifecycleArchive:
		next.Archived = true
	case LifecycleUnarchive:
		next.Archived = false
	case LifecycleProtect:
		if v.Kind == RepoScratch {
			d.refuse(LifecycleNotPermitted, "%s is a scratch repository, which takes no protections: it is "+
				"its seat's own", v.Name)
			return nil, "", nil
		}
		// RESOLVED AGAINST THE ROWS THIS DECIDE READ (only the rules read
		// whole carry a gate), so another request's change to another control
		// meanwhile is kept, and the loosening judged is the one the record
		// would make.
		rule := req.Protect.rule(rules)
		if rule != nil {
			// ITS WHOLE WEIGHT HERE: Validate held each field the change
			// names, and only this decide reads what it kept.
			if why := rule.invalid(); why != "" {
				return nil, "", fmt.Errorf("%w: protect.%s", ErrInvalid, why)
			}
		}
		next.Protections = protected(next.Protections, req.Protect.Pattern, rule)
		d.rule = rule
	}
	if refused, why := lifecycleRefusal(req, v, rules, nextRef, next.Protections, owners, roster); refused {
		d.refuse(LifecycleNotPermitted, "%s", why)
		return nil, "", nil
	}
	// A PUSH MIRROR'S SEAT READS WHAT IT PUBLISHES, judged wherever the change
	// moves it (the mirror, or the owner or visibility its read is judged by),
	// on the repository as the change leaves it ([MirrorSeatRefusal]).
	if c := req.Change; req.Kind == LifecycleSettings && next.MirrorTo != nil &&
		(c.MirrorTo != nil || c.Owner != nil || c.Visibility != nil) {
		if why := MirrorSeatRefusal(next.MirrorTo.As, nextRef, roster, noGitlet && c.MirrorTo != nil); why != "" {
			d.refuse(LifecycleNotPermitted, "%s", why)
			return nil, "", nil
		}
	}
	// A MIRROR'S CREDENTIAL IS ONE DECLARED FOR ITS HOST, judged on the
	// mirrors the change sets ([remoteCredentialRefusal]).
	if why := remoteCredentialRefusal(req, policy.RemoteCredentials); why != "" {
		d.refuse(LifecycleNotPermitted, "%s", why)
		return nil, "", nil
	}
	switch req.Kind {
	case LifecycleDelete:
		if v.Status == RepoStatusDeleted {
			// ALREADY DELETED: answered from the row.
			return nil, "", nil
		}
		return LifecycleRecord{RepoID: v.ID, Reason: req.Reason}, OpDelete, nil
	case LifecycleRestore:
		if v.Status != RepoStatusDeleted {
			// NOT DELETED: nothing to restore; the row is the answer.
			return nil, "", nil
		}
		restored := settingsOf(v, rules, owners, remotes)
		return LifecycleRecord{RepoID: v.ID, Settings: &restored}, OpRestore, nil
	}
	if err := next.Validate(); err != nil {
		return nil, "", err
	}
	if next.equal(settingsOf(v, rules, owners, remotes)) {
		// AN IDEMPOTENT NO-OP: the row already says it.
		return nil, "", nil
	}
	return SettingsRecord{RepoID: v.ID, Settings: next}, OpSettings, nil
}

// archiveRefusal is whether an archive or unarchive of v (its mirrors in
// remotes) is refused, and why: one being IMPORTED waits for its import (an
// archived repository takes nothing an import lands, and the importing status
// is the one an archive would take), and a PULL MIRROR is never archived,
// since an archived repository takes no sync.
func archiveRefusal(req LifecycleRequest, v RepoRef, remotes repoRemotes) (bool, string) {
	if req.Kind != LifecycleArchive && req.Kind != LifecycleUnarchive {
		return false, ""
	}
	switch {
	case v.Status == RepoStatusImporting:
		return true, fmt.Sprintf("repository %s is being imported from another host, and is archived or "+
			"unarchived once its import is done: an archived repository takes nothing an import lands", v.Name)
	case req.Kind == LifecycleArchive && remotes.from != nil:
		return true, fmt.Sprintf("repository %s is a pull mirror, and an archived repository takes no sync, so "+
			"its source would never move it: remove its mirror_from first to keep it as it stands", v.Name)
	}
	return false, ""
}

// decideHold is a hold's decide: repo_deleted for a repository deleted, being
// purged or purged, not_permitted for one the seat may not read, then:
//
//   - the scratch repository itself (no Ref): a record on an active one;
//     nothing on a project or an archived one, which neither expires as it is
//     nor unarchives without a record the scratch expiry refuses on;
//   - a seat's branch (Ref): ref_deleted where its row is absent or a
//     tombstone (deleted after the turn's read, [LifecycleRequest.Seen]);
//     nothing where no seat set it (code_refs.seat empty): no seat's to lose,
//     and a record would only contend with every push; otherwise a record,
//     ARCHIVED included: a status can flip back between a deletion's listing
//     and its decide, so this per-ref mark is the order such a deletion reads.
func decideHold(ctx context.Context, tx *sql.Tx, req LifecycleRequest, v RepoRef, roster Roster,
	d *lifecycleDecision) (any, OpKind, error) {

	switch v.Status {
	case RepoStatusDeleted, RepoStatusPurging:
		d.refuse(LifecycleRepoDeleted, "%s", RepoGone{ID: v.ID, Name: v.Name, Status: v.Status,
			DeletedAt: v.DeletedAt, ManagedBy: v.ManagedBy}.Detail())
		return nil, "", nil
	}
	if refused, why := lifecycleRefusal(req, v, nil, RepoRef{}, nil, nil, roster); refused {
		d.refuse(LifecycleNotPermitted, "%s", why)
		return nil, "", nil
	}
	if req.Ref == "" {
		if v.Kind != RepoScratch || v.Status != RepoStatusActive {
			return nil, "", nil
		}
		return Hold{RepoID: v.ID, TurnID: req.TurnID}, OpHold, nil
	}
	var target, seat string
	err := tx.QueryRowContext(ctx, refHoldSQL, v.ID, req.Ref).Scan(&target, &seat)
	switch {
	case errors.Is(err, sql.ErrNoRows) || (err == nil && target == ""):
		d.refuse(LifecycleRefDeleted, "%s is no live ref of %s: it was deleted after this turn read it — by a "+
			"push, or by the ref lifecycle once nobody had set it for %s", req.Ref, v.Name, expiryWindow)
		return nil, "", nil
	case err != nil:
		return nil, "", fmt.Errorf("gitlet: read %s of %s for a hold: %w", req.Ref, v.Name, err)
	case seat == "":
		return nil, "", nil
	}
	return Hold{RepoID: v.ID, TurnID: req.TurnID, Ref: req.Ref}, OpHold, nil
}

// refHoldSQL is what a hold of a seat's branch reads of the ref's row, by
// code_refs' key: its target — empty for a tombstone — and the seat that set
// it ([seatOf]).
const refHoldSQL = `SELECT target, seat FROM code_refs INDEXED BY ` + refsKey + ` WHERE repo_id = ? AND ref = ?`

// toolRepoRefusal records, in d, the refusal every kind on an existing
// repository shares — config_managed for one code.repos declares, and
// repo_deleted for one deleted, being purged or purged — and reports whether it
// recorded one.
func toolRepoRefusal(v RepoRef, d *lifecycleDecision) bool {
	switch {
	case v.ManagedBy != ManagedTools:
		d.refuse(LifecycleConfigManaged, "%s is declared in code.repos; change it there (code.repos[%s]) — a "+
			"configuration-managed repository takes no tool's lifecycle write", v.Name, v.Name)
		return true
	case v.Status == RepoStatusDeleted || v.Status == RepoStatusPurging:
		d.refuse(LifecycleRepoDeleted, "%s", RepoGone{ID: v.ID, Name: v.Name, Status: v.Status,
			DeletedAt: v.DeletedAt, ManagedBy: v.ManagedBy}.Detail())
		return true
	}
	return false
}

// goneOrMissing records repo_deleted in d for a repository with no row whose
// deletion marker this node holds, and answers ErrRepoNotFound for one
// nobody has.
func (s *Store) goneOrMissing(ctx context.Context, tx *sql.Tx, id string, d *lifecycleDecision) error {
	name, purged, err := deletionIn(ctx, tx, id)
	switch {
	case err != nil:
		return err
	case !purged:
		return fmt.Errorf("%w: %s", ErrRepoNotFound, id)
	}
	d.refuse(LifecycleRepoDeleted, "%s", RepoGone{ID: id, Name: name, Purged: true}.Detail())
	return nil
}

// protected is rules with pattern's rule replaced by rule, or removed where
// rule is nil — sorted by pattern and unique, the canonical order every record
// carries.
func protected(rules []Protection, pattern string, rule *Protection) []Protection {
	out := slices.DeleteFunc(slices.Clone(rules), func(p Protection) bool { return p.Pattern == pattern })
	if rule != nil {
		out = append(out, *rule)
	}
	slices.SortFunc(out, func(a, b Protection) int { return strings.Compare(a.Pattern, b.Pattern) })
	return out
}

// loosenings is every way next (the rules a protect request leaves) LOOSENS
// rules' rule for pattern, each as a refusal phrases it; nil where none. An
// unheld pattern loosens nothing: every matching rule holds
// ([ProtectionRefusal]), so an added rule only refuses more. A removed rule
// loosens (every rule refuses at least a seat's direct push). A changed one
// loosens by each control it opens: direct_push unless kept or made none (FAIL
// CLOSED: a value this build does not know is a loosening; Validate refuses
// one in a request, so this guards the rows'); allow_force or allow_delete
// turned on; the gate removed, or loosened field by field
// ([MergeGate.LoosenedBy]); a gate added only holds a merge to more.
// TestEveryProtectionControlIsJudged holds this to [Protection]'s fields and
// every direct_push pair.
func loosenings(rules, next []Protection, pattern string) []string {
	find := func(list []Protection) (Protection, bool) {
		i := slices.IndexFunc(list, func(p Protection) bool { return p.Pattern == pattern })
		if i < 0 {
			return Protection{}, false
		}
		return list[i], true
	}
	from, held := find(rules)
	if !held {
		return nil
	}
	to, kept := find(next)
	if !kept {
		return []string{"removes its rule"}
	}
	var opens []string
	if to.DirectPush != from.DirectPush && to.DirectPush != DirectNone {
		opens = append(opens, fmt.Sprintf("makes direct_push %s where it was %s", to.DirectPush,
			from.DirectPush))
	}
	if to.AllowForce && !from.AllowForce {
		opens = append(opens, "turns allow_force on")
	}
	if to.AllowDelete && !from.AllowDelete {
		opens = append(opens, "turns allow_delete on")
	}
	switch {
	case from.Gate == nil:
	case to.Gate == nil:
		opens = append(opens, "removes its merge gate")
	default:
		opens = append(opens, to.Gate.LoosenedBy(*from.Gate)...)
	}
	return opens
}

// saidAll is phrases as [words.Said]: each of [loosenings]' is already words
// ("turns allow_force on"), which a list says as written rather than quoted
// as a value.
func saidAll(phrases []string) []words.Said {
	out := make([]words.Said, len(phrases))
	for i, phrase := range phrases {
		out[i] = words.Said(phrase)
	}
	return out
}

// gatingOwnersTaken is, where a rule sets owners_approve on its merge gate
// (making the path owners whom a merge waits for), those rules as a sentence
// names them and every glob the change takes from a path owner in held,
// "deploy/** from unit eng", in held's order; empty where no rule sets it or
// nothing is taken. Taken is judged by what [PathOwnersChange.applyTo] does
// to held, the resolution the record carries.
func gatingOwnersTaken(rules []Protection, held []PathOwner, change *PathOwnersChange) (string, []string) {
	if change == nil {
		return "", nil
	}
	var gating []string
	for _, p := range rules {
		if p.Gate != nil && p.Gate.OwnersApprove {
			gating = append(gating, p.Pattern)
		}
	}
	if len(gating) == 0 {
		return "", nil
	}
	after := change.applyTo(held)
	var taken []string
	for _, po := range held {
		i := slices.IndexFunc(after, func(a PathOwner) bool { return a.Owner == po.Owner })
		for _, glob := range po.Paths {
			if i < 0 || !slices.Contains(after[i].Paths, glob) {
				taken = append(taken, glob+" from "+ownerWords(po.Owner))
			}
		}
	}
	if len(taken) == 0 {
		return "", nil
	}
	if len(gating) == 1 {
		return "the merge gate of " + gating[0] + " sets", taken
	}
	return "the merge gates of " + words.And(gating) + " set", taken
}

// lifecycleAnswer is a lifecycle request's answer from its publish: the
// error, a refusal, a no-op answered from the row, or the record's outcome —
// read back where it applied here, and held by check, which answers a refusal
// for a record that applied as nothing. A protect request's applied answer
// names its pattern's rule whole beside the row ([LifecycleResult.Rule]):
// read back with it, or, for a no-op, as the decide held it.
func (s *Store) lifecycleAnswer(ctx context.Context, req LifecycleRequest, id string, result statelog.Result,
	err error, d lifecycleDecision, check func(RepoRef) (LifecycleRefusal, string)) (LifecycleResult, error) {

	if err != nil {
		return s.lifecycleRefused(err, req, id)
	}
	// THE PATTERN WHOSE RULE THE ANSWER NAMES, a protect request's alone.
	var pattern string
	if req.Kind == LifecycleProtect && req.Protect != nil {
		pattern = req.Protect.Pattern
	}
	switch {
	case result.Outcome == statelog.OutcomePending:
		// DURABLE, NOT YET APPLIED HERE: the row is the one the decide read. FIRST, since an earlier
		// try's record can be pending too, and these rows don't hold what it wrote.
		return LifecycleResult{Outcome: statelog.OutcomePending, Repo: d.row, Position: result.Position}, nil
	case result.Collapsed:
		// THIS OPERATION ALREADY APPLIED: answered from the row as it stands
		// now, at the first copy's position, its rule read back too, never
		// the one this call's unpublished decide resolved.
		//nolint:govet // shadow: `x, err := f()` declares x too; see .golangci.yml
		back, rule, err := s.readRepo(ctx, id, pattern)
		if err != nil {
			return LifecycleResult{}, err
		}
		return LifecycleResult{Outcome: statelog.OutcomeApplied, Repo: back, Rule: rule,
			Position: result.Position}, nil
	case d.refusal != "":
		return LifecycleResult{Repo: d.row, Refusal: d.refusal, Detail: d.detail}, nil
	case !d.wrote:
		return LifecycleResult{Outcome: statelog.OutcomeApplied, Repo: d.row, Rule: d.rule}, nil
	case result.Outcome == statelog.OutcomeUnknown:
		// AN OUTCOME, NEVER AN ERROR: the record may have landed, and the
		// same operation again finds out; an error would cross the estate's
		// wire with no sentinel and read as the deciding node's fault.
		return LifecycleResult{Outcome: statelog.OutcomeUnknown, Repo: d.row, Detail: fmt.Sprintf(
			"whether the %s of %s landed is unknown (operation %s); make the same request again",
			req.Kind, cmpName(req, d.row), req.OpID)}, nil
	}
	back, rule, err := s.readRepo(ctx, id, pattern)
	if err != nil {
		return LifecycleResult{}, err
	}
	if check != nil {
		if refusal, detail := check(back); refusal != "" {
			return LifecycleResult{Repo: back, Refusal: refusal, Detail: detail, Position: result.Position}, nil
		}
	}
	return LifecycleResult{Outcome: statelog.OutcomeApplied, Repo: back, Rule: rule, Position: result.Position}, nil
}

// cmpName is how an answer names the repository a request is about.
func cmpName(req LifecycleRequest, row RepoRef) string {
	switch {
	case row.Name != "":
		return row.Name
	case req.Name != "":
		return req.Name
	}
	return req.RepoID
}

// lifecycleRefused is a lifecycle request's answer from a publish that
// failed: [ErrNotServing] where the code log refused THIS NODE before anything
// was appended (the router asks the next data node), repo_deleted where the
// repository's deletion marker refused it, and the error otherwise.
func (s *Store) lifecycleRefused(err error, req LifecycleRequest, id string) (LifecycleResult, error) {
	var refusal *statelog.Unavailable
	switch {
	case errors.As(err, &refusal) && refusal.Reason == statelog.ReasonDeleted:
		return LifecycleResult{Refusal: LifecycleRepoDeleted, Detail: RepoGone{ID: id, Purged: true}.Detail(),
			Repo: RepoRef{ID: id}}, nil
	case errors.As(err, &refusal) && nodeRefusals[refusal.Reason] && !refusal.Landed():
		return LifecycleResult{}, fmt.Errorf("%w: %w", ErrNotServing, refusal)
	case errors.Is(err, statelog.ErrConflict):
		return LifecycleResult{}, fmt.Errorf("gitlet: the %s of %s kept changing under every round the "+
			"request may take; make the same request again: %w", req.Kind, cmpOr(req.Name, id), err)
	}
	return LifecycleResult{}, fmt.Errorf("gitlet: the %s of %s: %w", req.Kind, cmpOr(req.Name, id), err)
}

// cmpOr is the first of two names that is not empty.
func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// readRepo is a repository as this node's rows hold it now, at the checkpoint
// they were read at — and, where pattern is not empty, pattern's rule whole
// in the same transaction ([ruleIn]), nil where the repository holds none for
// it: a protect request's answer ([LifecycleResult.Rule]).
func (s *Store) readRepo(ctx context.Context, id, pattern string) (RepoRef, *Protection, error) {
	var (
		out  RepoRef
		rule *Protection
	)
	err := s.db.Read(ctx, func(tx *sql.Tx) error {
		cp, err := checkpointIn(ctx, tx)
		if err != nil {
			return err
		}
		v, present, err := repoViewIn(ctx, tx, id, cp.At)
		switch {
		case err != nil:
			return err
		case !present:
			return fmt.Errorf("%w: %s", ErrRepoNotFound, id)
		}
		out = v.ref
		if pattern != "" {
			rule, err = ruleIn(ctx, tx, id, pattern)
		}
		return err
	})
	if err != nil {
		return RepoRef{}, nil, fmt.Errorf("gitlet: read back repository %s: %w", id, err)
	}
	return out, rule, nil
}

// claimRowIn is a name's claim in tx: the repository it names, and when its
// redirect ends where it is an old name redirecting.
func claimRowIn(ctx context.Context, tx *sql.Tx, token string) (holder string, redirect sql.NullInt64,
	found bool, err error) {

	err = tx.QueryRowContext(ctx, claimRedirectSQL, token).Scan(&holder, &redirect)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return "", sql.NullInt64{}, false, nil
	case err != nil:
		return "", sql.NullInt64{}, false, fmt.Errorf("gitlet: read the claim %s: %w", token, err)
	}
	return holder, redirect, true, nil
}

// purgedIn reports a repository id whose deletion marker tx holds.
func purgedIn(ctx context.Context, tx *sql.Tx, id string) (bool, error) {
	var marked int
	if err := tx.QueryRowContext(ctx, purgedSQL, id).Scan(&marked); err != nil {
		return false, fmt.Errorf("gitlet: read %s's deletion marker: %w", id, err)
	}
	return marked > 0, nil
}

// repoNameIn is a repository's name in tx; false where it has no row.
func repoNameIn(ctx context.Context, tx *sql.Tx, id string) (string, bool, error) {
	var name string
	err := tx.QueryRowContext(ctx, repoNameSQL, id).Scan(&name)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return "", false, nil
	case err != nil:
		return "", false, err
	}
	return name, true, nil
}

// ScratchExpiry is one retention pass's view of the scratch expiry, FIXED
// BEFORE THE PASS READS ANY HOLD (Retention.Pass): what makes a hold the pass
// could not see one its decide refuses.
type ScratchExpiry struct {
	// Cutoff is the pass's now less code.scratch.idle_days, taken once per
	// pass.
	Cutoff time.Time
	// Through is the position the candidate page was read at — the code
	// log's checkpoint, read inside the listing's transaction — and KeyedTo
	// the stream identity that checkpoint is keyed to, so a position on a
	// log recreated since names nothing and the repository is kept.
	Through statelog.Position
	KeyedTo time.Time
}

// ExpireScratch deletes a scratch repository that is, in ONE snapshot, still
// active, last active at or before x.Cutoff, and whose row's version is at or
// before x.Through on the same stream identity (no record on its subject
// since the page), and reports whether it did; false otherwise, a log
// recreated since included. The code-retention pass's: an ordinary delete,
// restorable for code.deleted_retention_days, by the system.
//
// THE ORDER MAKES A HOLD SAFE: the pass fixes x before it reads the live
// turns' holds, so a hold it could not see was taken on a repository active
// within [HoldRecordAfter] (the activity term refuses it) or recorded after
// the page (the version term does). The next pass lists it again if idle.
func (s *Store) ExpireScratch(ctx context.Context, repoID string, x ScratchExpiry) (bool, error) {
	if x.Cutoff.IsZero() || x.Through.IsZero() {
		return false, fmt.Errorf("%w: a scratch expiry names its pass's cutoff and the position its page "+
			"was read at", ErrInvalid)
	}
	subject := RepoSubject(repoID)
	scope := []string{RepoPath(repoID)}
	opID := statelog.NewOpID(time.Now(), "code_expire_scratch")
	at := s.now()
	var wrote bool
	result, err := s.publisher.Publish(ctx, statelog.Request{
		Subject: subject.statelog(), Scope: statelog.ScopeSet{Paths: scope},
		OpID: opID, Pattern: statelog.PatternArbitrated,
		Decide: func(tx *sql.Tx, stamp statelog.Stamp) (statelog.Decision, error) {
			wrote = false
			cp, err := checkpointIn(ctx, tx)
			if err != nil {
				return statelog.Decision{}, err
			}
			if !cp.KeyedTo.Equal(x.KeyedTo) || cp.At.Stream != x.Through.Stream {
				return statelog.Decision{}, nil
			}
			row, present, err := repoIn(ctx, tx, repoID)
			if err != nil || !present {
				return statelog.Decision{}, err
			}
			if row.Kind != RepoScratch || row.Status != RepoStatusActive ||
				store.DecodeTime(row.LastActivityAt).After(x.Cutoff) || row.Version > x.Through.Packed() {
				return statelog.Decision{}, nil
			}
			wrote = true
			idle := at.Sub(store.DecodeTime(row.LastActivityAt))
			return recordFor(stamp, subject, OpDelete, scope, opID, Actor{ID: s.nodeID, Kind: ActorSystem},
				LifecycleRecord{RepoID: repoID, Reason: fmt.Sprintf("idle for %d days (code.scratch.idle_days)",
					int(idle/(24*time.Hour)))}, at)
		},
	})
	switch {
	case err != nil:
		return false, fmt.Errorf("gitlet: expire scratch repository %s: %w", repoID, err)
	case !wrote:
		return false, nil
	case result.Outcome == statelog.OutcomeUnknown:
		return false, unknownOutcome(ctx, "gitlet: whether scratch repository %s was expired is unknown "+
			"(operation %s); the next pass decides it again", repoID, opID)
	}
	return true, nil
}

// ReleaseName frees a renamed repository's old name when, in ONE snapshot, its
// row still points at repoID with its redirect ended by the decide's clock — a
// release_name record on the name's subject — and reports whether it did;
// false where the row is gone, re-pointed (renamed back), or not yet due. The
// code-retention pass's. The apply removes the row only where the record's own
// broker instant is past the redirect too, so one decided early releases
// nothing, alike on every node.
func (s *Store) ReleaseName(ctx context.Context, name, repoID string) (bool, error) {
	token := NameToken(name)
	subject := NameSubject(name)
	scope := []string{NamePath(token)}
	opID := statelog.NewOpID(time.Now(), "code_release_name")
	at := s.now()
	var wrote bool
	result, err := s.publisher.Publish(ctx, statelog.Request{
		Subject: subject.statelog(), Scope: statelog.ScopeSet{Paths: scope},
		OpID: opID, Pattern: statelog.PatternArbitrated,
		Decide: func(tx *sql.Tx, stamp statelog.Stamp) (statelog.Decision, error) {
			wrote = false
			holder, redirect, found, err := claimRowIn(ctx, tx, token)
			if err != nil || !found || holder != repoID || !redirect.Valid ||
				store.DecodeTime(redirect.Int64).After(s.now()) {
				return statelog.Decision{}, err
			}
			wrote = true
			return recordFor(stamp, subject, OpReleaseName, scope, opID, Actor{ID: s.nodeID, Kind: ActorSystem},
				ReleaseName{Name: name, RepoID: repoID}, at)
		},
	})
	switch {
	case err != nil:
		return false, fmt.Errorf("gitlet: release the name %q: %w", name, err)
	case !wrote:
		return false, nil
	case result.Outcome == statelog.OutcomeUnknown:
		return false, unknownOutcome(ctx, "gitlet: whether the name %q was released is unknown (operation "+
			"%s); the next pass decides it again", name, opID)
	}
	return true, nil
}

// The lifecycle decides' statements, each registered in plan_test.go.
const (
	// claimRedirectSQL is a name's claim and its redirect's end, by its key.
	claimRedirectSQL = `SELECT repo_id, redirect_until FROM code_names WHERE token = ?`
	// scratchCountSQL is a seat's scratch repositories, EVERY status — a
	// deleted one counts until its purge frees its room — over
	// code_repos_scratch_idx, its predicate repeated so the planner may use
	// it: a seek on the owner, at most code.scratch.max_per_seat entries.
	scratchCountSQL = `SELECT COUNT(*) FROM code_repos WHERE kind = 'scratch' AND owner = ?`
	// kindCountSQL is how many repositories of a kind the log holds, every
	// status short of purged, declared ones included: code_repo_kinds' one
	// row, by its key — the count the applier keeps, never a count over the
	// repository rows, which would read every project inside the snapshot.
	kindCountSQL = `SELECT repos FROM code_repo_kinds WHERE kind = ?`
)
