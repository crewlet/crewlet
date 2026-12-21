package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/api/operator"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/gitref"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/providers/llm/harness"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/repoconfig"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/tracing"
	"github.com/crewlet/crewlet/internal/words"
)

// runTrusts is where `trust_repository_config` keeps a seat's trusts in a
// repository's own harness config (internal/repoconfig): the repository keyed
// off the calling job's row, the seat's record written or deleted by
// compare-and-set in the coordination store, and every call that reaches it
// audited as a `repo_config_trust_acted` of the seat. The row is read per call
// through this node's sandbox runtime, for [runAsks]' reason.
type runTrusts struct{ engine *Engine }

var _ builtin.RepoConfigTrusts = runTrusts{}

// errNoTrustStore is a trust asked of a node that holds no coordination store.
var errNoTrustStore = errors.New("engine: this node holds no coordination store, so no seat's trust " +
	"in a repository's config can be kept")

// repoConfigWriteAttempts bounds one call's compare-and-set rounds. A round is
// lost only when the seat's own runs or a person write the same record within
// its round trip, so three losses in a row are answered as contention
// ([builtin.ErrRepoConfigContended]) rather than waited out: the seat calls
// again, and finds the record settled.
const repoConfigWriteAttempts = 3

// Trust records the turn's seat's trust in req's config, answering the record
// the store holds: Held where it was there already, and Dropped the digests of
// the same repository and harness removed past
// [coord.MaxRepoConfigTrustsPerRepo]. Refused, naming why, for a job that is
// no longer running, a harness no launch of the seat runs, or a repository it
// cannot key.
func (d runTrusts) Trust(ctx context.Context, turn *turnctx.Turn, launch string,
	req builtin.RepoConfigTrustRequest) (_ builtin.RepoConfigTrusted, err error) {

	act := d.act(turn, types.RepoConfigTrust, req.Repo, req.Harness, req.Digest)
	act.Commit, act.Reason = req.Commit, req.Reason
	wrote := false
	defer func() { d.audit(ctx, act, wrote, err) }()

	run, err := d.row(ctx, turn, launch)
	if err != nil {
		return builtin.RepoConfigTrusted{}, err
	}
	if err = d.mayTrust(run, turn, req.Harness); err != nil {
		return builtin.RepoConfigTrusted{}, err
	}
	ref, fleet, err := d.ref(run, turn, req.Repo, req.Harness, req.Digest)
	if err != nil {
		return builtin.RepoConfigTrusted{}, err
	}
	act.RepoKey = ref.RepoKey
	rec := coord.RepoConfigTrust{Seat: ref.Seat, RepoKey: ref.RepoKey, Harness: ref.Harness,
		Digest: ref.Digest, Repo: repoConfigName(req.Repo), Commit: req.Commit, Branch: req.Branch,
		Roots: req.Roots, Reason: req.Reason, By: turn.Handle(), At: d.engine.now().UTC()}.Bounded()
	if err = rec.Validate(); err != nil {
		// Every field but the key was checked by the tool, so this is a key
		// past the store's bound.
		return builtin.RepoConfigTrusted{}, fmt.Errorf("%w: %s", builtin.ErrRepoConfigRepoRefused,
			strings.TrimPrefix(err.Error(), "coord: "))
	}
	for range repoConfigWriteAttempts {
		wrote = true
		put, created, err := fleet.PutRepoConfigTrust(ctx, rec, 0)
		if err != nil {
			return builtin.RepoConfigTrusted{}, fmt.Errorf("engine: writing seat %s's trust: %w",
				turn.Handle(), err)
		}
		if created {
			act.Dropped = d.dropPastCap(ctx, fleet, put)
			return builtin.RepoConfigTrusted{Trust: put, Dropped: act.Dropped}, nil
		}
		held, found, err := trustHeld(ctx, fleet, ref)
		if err != nil {
			return builtin.RepoConfigTrusted{}, err
		}
		if found {
			return builtin.RepoConfigTrusted{Trust: held, Held: true}, nil
		}
	}
	return builtin.RepoConfigTrusted{}, builtin.ErrRepoConfigContended
}

// Revoke withdraws the turn's seat's trust at req's digest, answering whether
// one was there to remove. Any harness's trust may be withdrawn: a withdrawal
// loads nothing.
func (d runTrusts) Revoke(ctx context.Context, turn *turnctx.Turn, launch string,
	req builtin.RepoConfigRevokeRequest) (_ builtin.RepoConfigRevoked, err error) {

	act := d.act(turn, types.RepoConfigRevoke, req.Repo, req.Harness, req.Digest)
	wrote := false
	defer func() { d.audit(ctx, act, wrote, err) }()

	run, err := d.row(ctx, turn, launch)
	if err != nil {
		return builtin.RepoConfigRevoked{}, err
	}
	ref, fleet, err := d.ref(run, turn, req.Repo, req.Harness, req.Digest)
	if err != nil {
		return builtin.RepoConfigRevoked{}, err
	}
	act.RepoKey = ref.RepoKey
	out := builtin.RepoConfigRevoked{Repo: repoConfigName(req.Repo), RepoKey: ref.RepoKey}
	for range repoConfigWriteAttempts {
		held, found, err := trustHeld(ctx, fleet, ref)
		if err != nil || !found {
			return out, err
		}
		wrote = true
		removed, err := fleet.DeleteRepoConfigTrust(ctx, ref, held.Version)
		if err != nil {
			return builtin.RepoConfigRevoked{}, fmt.Errorf("engine: withdrawing seat %s's trust: %w",
				turn.Handle(), err)
		}
		if removed {
			out.Removed = true
			return out, nil
		}
	}
	return builtin.RepoConfigRevoked{}, builtin.ErrRepoConfigContended
}

// row is the job launch's row, refused as ended unless it still holds that
// job and is launching or running.
func (d runTrusts) row(ctx context.Context, turn *turnctx.Turn, launch string) (sandbox.PendingRun, error) {
	rt := d.engine.sandbox.Load()
	if rt == nil || rt.pending == nil {
		return sandbox.PendingRun{}, errNoRunStore
	}
	run, found, err := rt.pending.Get(ctx, turn.RunID)
	switch {
	case err != nil:
		return sandbox.PendingRun{}, fmt.Errorf("engine: reading run %s: %w", turn.RunID, err)
	case !found || run.LaunchID != launch ||
		(run.Status != sandbox.StatusLaunching && run.Status != sandbox.StatusRunning):
		return sandbox.PendingRun{}, builtin.ErrRepoConfigRunEnded
	}
	return run, nil
}

// ref names the turn's seat's trust in repo's config, with the store it is
// kept in. A Gitlet repository is keyed by the id the run's grant of it names,
// which survives a rename; a remote by its key, unless it is a URL of this
// company's own Gitlet, whose checkouts the box keys by their id alone.
func (d runTrusts) ref(run sandbox.PendingRun, turn *turnctx.Turn, repo builtin.RepoConfigRepo,
	h repoconfig.Harness, digest string) (coord.RepoConfigTrustRef, coord.Fleet, error) {

	e := d.engine
	if e.backends == nil || e.backends.Fleet == nil {
		return coord.RepoConfigTrustRef{}, nil, errNoTrustStore
	}
	seat, err := uuid.Parse(turn.AgentID())
	if err != nil {
		return coord.RepoConfigTrustRef{}, nil, fmt.Errorf("engine: seat %s has no agent id: %w", turn.Handle(), err)
	}
	ref := coord.RepoConfigTrustRef{Seat: seat, RepoKey: repo.Remote, Harness: h, Digest: digest}
	if repo.Remote == "" {
		i := slices.IndexFunc(run.Repos, func(r sandbox.RunRepo) bool { return r.Repo == repo.Name })
		if i < 0 {
			return coord.RepoConfigTrustRef{}, nil, fmt.Errorf("%w: %s", builtin.ErrRepoNotCheckedOut, repo.Name)
		}
		id, err := uuid.Parse(run.Repos[i].RepoID)
		if err != nil {
			return coord.RepoConfigTrustRef{}, nil, fmt.Errorf("engine: run %s's grant of %s names the "+
				"repository id %q: %w", turn.RunID, repo.Name, run.Repos[i].RepoID, err)
		}
		ref.RepoKey = coord.RepoConfigGitletKey(id)
	} else if err := d.notOwnGitlet(run, repo); err != nil {
		return coord.RepoConfigTrustRef{}, nil, err
	}
	return ref, e.backends.Fleet, nil
}

// notOwnGitlet refuses a remote on this company's own Gitlet, in each spelling
// a seat meets: the base a box dials, as this node reads it and as the run's
// cell rewrites a loopback host, and the deployment's own addresses' /git/,
// which a person clones from, and /box/git/, which its public listener serves.
// Another path on those hosts is no Gitlet repository and stays a remote. A
// launch keys a Gitlet checkout by its id and never reads such a URL, so a
// trust filed under one would never load; the refusal names the spelling that
// does. The repository is named by its host and path, never the URL as spelt.
func (d runTrusts) notOwnGitlet(run sandbox.PendingRun, repo builtin.RepoConfigRepo) error {
	e := d.engine
	var cell sandbox.EngineHost
	if c := e.Company(); c != nil && c.catalogue != nil {
		cell = c.catalogue.EngineHost(c.catalogue.CellOf(run))
	}
	own, name := false, ""
	for _, base := range []string{e.boxGitURL, cell.Address(e.boxGitURL),
		gitBelow(e.externalBase, auth.GitPrefix), gitBelow(e.webhookBase, auth.BoxGitPrefix)} {
		rest, under := remoteUnder(base, repo.Remote)
		own = own || under
		if under && gitref.ValidRepoName(rest) {
			name = rest
		}
	}
	if !own {
		return nil
	}
	spelling := "the name you checked it out under with " + builtin.CodeCheckoutTool
	if name != "" {
		spelling = fmt.Sprintf("%q, %s", name, spelling)
	}
	return fmt.Errorf("%w: %s is on this company's Gitlet, whose checkouts load by the repository's id, "+
		"never by a URL; pass repo as %s", builtin.ErrRepoConfigRepoRefused, repoConfigName(repo), spelling)
}

// gitBelow is the URL of the git route prefix on the deployment address
// base, or "" where base is unset.
func gitBelow(base, prefix string) string {
	if base == "" {
		return ""
	}
	return strings.TrimRight(base, "/") + strings.TrimSuffix(prefix, "/")
}

// remoteUnder reports whether the remote key lies under the URL base, and its
// path below the base; false for an empty base or one no key can name.
func remoteUnder(base, key string) (string, bool) {
	if base == "" || key == "" {
		return "", false
	}
	prefix, err := repoconfig.RemoteKey(strings.TrimRight(base, "/") + "/_")
	if err != nil {
		return "", false
	}
	prefix = strings.TrimSuffix(prefix, "/_")
	if key == prefix {
		return "", true
	}
	return strings.CutPrefix(key, prefix+"/")
}

// mayTrust refuses h unless a launch of the turn's seat may run it: the
// run's own harness, or any member of the seat's executor chain in the live
// company, since a fallover launch runs that member and loads its trusts.
func (d runTrusts) mayTrust(run sandbox.PendingRun, turn *turnctx.Turn, h repoconfig.Harness) error {
	runs := []string{run.Harness}
	if c := d.engine.Company(); c != nil && c.Org != nil {
		if id, err := uuid.Parse(turn.AgentID()); err == nil {
			if seat := c.Org.AgentSeatByID(id); seat != nil {
				for _, agent := range chainAgents(c, seat) {
					if !slices.Contains(runs, agent.Harness()) {
						runs = append(runs, agent.Harness())
					}
				}
			}
		}
	}
	if slices.Contains(runs, string(h)) {
		return nil
	}
	return fmt.Errorf("%w: your seat's runs run %s, not %q", builtin.ErrRepoConfigOtherHarness,
		words.And(runs), h)
}

// trustHeld is the record of ref the store holds, with its version.
func trustHeld(ctx context.Context, fleet coord.RepoConfigTrusts,
	ref coord.RepoConfigTrustRef) (coord.RepoConfigTrust, bool, error) {

	all, err := fleet.RepoConfigTrustsOf(ctx, ref.Seat)
	if err != nil {
		return coord.RepoConfigTrust{}, false, fmt.Errorf("engine: reading the seat's trusts: %w", err)
	}
	i := slices.IndexFunc(all, func(t coord.RepoConfigTrust) bool { return t.Ref() == ref })
	if i < 0 {
		return coord.RepoConfigTrust{}, false, nil
	}
	return all[i], true, nil
}

// dropPastCap deletes the oldest of kept's seat's trusts in the same
// repository and harness past [coord.MaxRepoConfigTrustsPerRepo], oldest by the
// store's version (never At, a node's clock), answering the digests it
// removed. The trust is written whatever happens here: a failed read or delete
// is logged and left to the seat's next trust, and a record another writer
// changed meanwhile is theirs.
func (d runTrusts) dropPastCap(ctx context.Context, fleet coord.RepoConfigTrusts, kept coord.RepoConfigTrust) []string {
	all, err := fleet.RepoConfigTrustsOf(ctx, kept.Seat)
	if err != nil {
		log.WarnContext(ctx, "repo_config_trust_cap_unread", "seat", kept.Seat.String(), "repo_key", kept.RepoKey,
			"error", err, "detail", "the trust is written; the seat's next trust of the repository drops what "+
				"is past the cap")
		return nil
	}
	older := slices.DeleteFunc(all, func(t coord.RepoConfigTrust) bool {
		return t.RepoKey != kept.RepoKey || t.Harness != kept.Harness || t.Digest == kept.Digest
	})
	excess := len(older) + 1 - coord.MaxRepoConfigTrustsPerRepo
	if excess <= 0 {
		return nil
	}
	slices.SortFunc(older, func(a, b coord.RepoConfigTrust) int { return cmp.Compare(a.Version, b.Version) })
	var dropped []string
	for _, t := range older[:excess] {
		removed, err := fleet.DeleteRepoConfigTrust(ctx, t.Ref(), t.Version)
		if err != nil {
			log.WarnContext(ctx, "repo_config_trust_cap_not_dropped", "seat", kept.Seat.String(),
				"repo_key", kept.RepoKey, "digest", t.Digest, "error", err,
				"detail", "the seat's next trust of the repository drops it")
			continue
		}
		if removed {
			dropped = append(dropped, t.Digest)
		}
	}
	return dropped
}

// act is a call's audit record as far as the call names it: the seat acting
// for itself on the repository, harness and digest it named.
func (d runTrusts) act(turn *turnctx.Turn, action types.RepoConfigTrustAction, repo builtin.RepoConfigRepo,
	h repoconfig.Harness, digest string) types.RepoConfigTrustActed {

	return types.RepoConfigTrustActed{ActorName: turn.Handle(), ActorKind: string(iam.ActorAgent),
		Action: action, Agent: turn.AgentID(), AgentHandle: turn.Handle(), RepoKey: repo.Remote,
		Repo: repoConfigName(repo), Harness: string(h), Digest: digest}
}

// repoConfigName is the repository's name as its trust and audit keep it: a
// Gitlet name as the run checked it out, a remote by its host and path, never
// the URL as spelt, whose user part may carry a credential.
func repoConfigName(repo builtin.RepoConfigRepo) string {
	if repo.Remote == "" {
		return repo.Name
	}
	return strings.TrimPrefix(repo.Remote, repoconfig.RemotePrefix)
}

// audit publishes act with what became of the call: applied, refused with
// the refusal the run is told, failed before any write, or unknown where a
// write was sent and its answer lost. The record and the log line stand
// whether or not the publish lands.
func (d runTrusts) audit(ctx context.Context, act types.RepoConfigTrustActed, wrote bool, err error) {
	act.Outcome = types.AuditApplied
	switch refusal := builtin.RepoConfigRefusal(err); {
	case err == nil:
	case refusal != "":
		act.Outcome, act.Refusal = types.AuditRefused, string(refusal)
	case wrote:
		act.Outcome = types.AuditUnknown
	default:
		act.Outcome = types.AuditFailed
	}
	e := d.engine
	log.InfoContext(ctx, "repo_config_trust_acted", "seat", act.AgentHandle, "action", string(act.Action),
		"repo_key", act.RepoKey, "harness", act.Harness, "digest", act.Digest, "outcome", string(act.Outcome),
		"dropped", act.Dropped, "error", err)
	if e.backends == nil || e.backends.Queue == nil {
		return
	}
	ev := events.NewFrom(types.NewRepoConfigTrustActed(act), tracing.TraceOf(ctx))
	ev.Source = types.OperatorSource
	// A FRESH BUDGET: the call's context may be spent, and the record stands.
	publishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), operator.AuditPublishBudget)
	defer cancel()
	if perr := e.backends.Queue.Publish(publishCtx, topics.Event(ev.Type), ev); perr != nil {
		log.WarnContext(ctx, "repo_config_trust_not_audited", "seat", act.AgentHandle,
			"action", string(act.Action), "repo_key", act.RepoKey, "error", perr,
			"detail", "the call's outcome stands; this log line is its record")
	}
}

// gatesRepoConfig reports whether a harness of seat's executor chain loads a
// repository's own config only where the seat trusts it ([repoconfig.Harnesses]),
// whichever member a launch picks: only such a seat's run is offered
// `trust_repository_config`, which can do nothing for any other harness's run.
func gatesRepoConfig(c *Company, seat *org.Role) bool {
	return slices.ContainsFunc(chainAgents(c, seat), func(agent *harness.Provider) bool {
		return repoconfig.Harness(agent.Harness()).Valid()
	})
}

// launchRepoConfig is turn's seat's trust in repositories' own config for
// harness, the one its launch runs, as the launch hands it to the box
// ([sandbox.RepoConfigTrusts]): nil for a harness that loads none at a
// trusted digest. UNREAD, NEVER EMPTY, where the trusts cannot be read: the
// run then loads no checkout's config and says the store did not answer,
// where an empty list would tell it the seat trusts nothing.
func (e *Engine) launchRepoConfig(ctx context.Context, turn *turnctx.Turn,
	harness string) *sandbox.RepoConfigTrusts {

	h := repoconfig.Harness(harness)
	if !h.Valid() {
		return nil
	}
	out := &sandbox.RepoConfigTrusts{Harness: h}
	trusts, err := e.seatTrusts(ctx, turn)
	if err != nil {
		log.WarnContext(ctx, "repo_config_trusts_unread", "seat", turn.Handle(), "harness", harness,
			"error", err, "detail", "the run loads no repository's own config")
		out.Unread = true
		return out
	}
	for _, t := range trusts {
		if t.Harness == h {
			out.Trusted = append(out.Trusted, sandbox.RepoConfigTrusted{RepoKey: t.RepoKey, Digest: t.Digest})
		}
	}
	return out
}

// seatTrusts is every trust of turn's seat, keyed by the seat's id as the
// tool files it ([runTrusts.ref]).
func (e *Engine) seatTrusts(ctx context.Context, turn *turnctx.Turn) ([]coord.RepoConfigTrust, error) {
	if e.backends == nil || e.backends.Fleet == nil {
		return nil, errNoTrustStore
	}
	seat, err := uuid.Parse(turn.AgentID())
	if err != nil {
		return nil, fmt.Errorf("engine: seat %s has no agent id: %w", turn.Handle(), err)
	}
	trusts, err := e.backends.Fleet.RepoConfigTrustsOf(ctx, seat)
	if err != nil {
		return nil, fmt.Errorf("engine: reading the seat's trusts: %w", err)
	}
	return trusts, nil
}
