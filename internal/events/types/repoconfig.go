package types

import (
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/events"
)

func init() {
	events.Register[RepoConfigTrustActed]()
}

// RepoConfigTrustAction is which change to a seat's trust in a repository's
// harness config a [RepoConfigTrustActed] records.
type RepoConfigTrustAction string

// The two changes.
const (
	// RepoConfigTrust is a seat trusting one digest of a repository's config
	// for one harness: its runs load that config where it still matches.
	RepoConfigTrust RepoConfigTrustAction = "trust"
	// RepoConfigRevoke removes one trusted digest, by the seat itself or by
	// a person.
	RepoConfigRevoke RepoConfigTrustAction = "revoke"
)

// RepoConfigTrustActions is every action, for a reader's copy.
var RepoConfigTrustActions = []RepoConfigTrustAction{RepoConfigTrust, RepoConfigRevoke}

// Valid reports whether a is an action this build records.
func (a RepoConfigTrustAction) Valid() bool { return slices.Contains(RepoConfigTrustActions, a) }

// RepoConfigTrustActed is one call that trusts or revokes a digest of a
// repository's harness config for a seat: who made it, which seat, repository,
// harness and digest, and what became of it, refused ones included. The trust
// itself is a coordination record that keeps no history (coord.RepoConfigTrust),
// so this is the only account of what a seat once trusted.
//
// A RUNTIME AUDIT RECORD whose actor may be a SEAT: a seat trusts in its own
// run (actor kind `agent`), and a seat or a person revokes. The node is the
// envelope's, as a model gesture's is.
type RepoConfigTrustActed struct {
	// ActorName, ActorKind and OperatorID are who acted, in the three
	// halves of [OperatorActed.ActorName].
	ActorName  string `json:"actor"`
	ActorKind  string `json:"actor_kind"`
	OperatorID string `json:"operator_id"`

	Action RepoConfigTrustAction `json:"action"`

	// Agent and AgentHandle are the seat whose trust it is.
	Agent       string `json:"agent_id"`
	AgentHandle string `json:"agent_handle"`

	// RepoKey is the repository as the trust is keyed (`gitlet:<id>`, or a
	// remote's host and path), and Repo its name as a person reads it: both
	// a repository's owner's words.
	RepoKey string `json:"repo_key" untrusted:"name"`
	Repo    string `json:"repo" untrusted:"name"`
	// Harness is the harness whose config it is, Digest the config's digest
	// (repoconfig.Digest), and Commit the commit it was read at, "" where
	// the call did not name one.
	Harness string `json:"harness"`
	Digest  string `json:"digest"`
	Commit  string `json:"commit,omitempty"`
	// Reason is why the seat trusted it, in its own words; "" on a revoke.
	Reason string `json:"reason,omitempty" untrusted:"fence"`
	// Dropped are the older digests of the same seat, repository and
	// harness a trust removed to keep within the cap
	// (coord.MaxRepoConfigTrustsPerRepo).
	Dropped []string `json:"dropped,omitempty"`

	// Outcome is `applied` for a call that did what it was asked, `refused`
	// for one turned down for a stated reason (its code in Refusal), and
	// `failed` for one that broke without one.
	Outcome AuditOutcome `json:"outcome"`
	Refusal string       `json:"refusal,omitempty"`
	Failed  bool         `json:"failed"`
}

// EventType is the "repo_config_trust_acted" wire type.
func (RepoConfigTrustActed) EventType() string { return "repo_config_trust_acted" }

// Actor is who trusted or revoked.
func (e RepoConfigTrustActed) Actor() string { return e.ActorName }

// AgentID is the seat whose trust it is.
func (e RepoConfigTrustActed) AgentID() string { return e.Agent }

// SummaryFor says what was done to which seat's trust in which repository's
// config, and how it ended. The seat is named only where somebody else acted.
func (e RepoConfigTrustActed) SummaryFor(actor string) string {
	repo := e.Repo
	if repo == "" {
		repo = e.RepoKey
	}
	config := "the " + e.Harness + " config of repository " + repo + " (" + shortDigest(e.Digest) + ")"
	other := e.AgentHandle != "" && e.AgentHandle != actor
	var text string
	switch e.Action {
	case RepoConfigTrust:
		text = "trusted " + config
		if other {
			text += " for seat " + e.AgentHandle
		}
		if len(e.Dropped) > 0 {
			short := make([]string, 0, len(e.Dropped))
			for _, d := range e.Dropped {
				short = append(short, shortDigest(d))
			}
			text += ", dropping the older " + strings.Join(short, ", ")
		}
	case RepoConfigRevoke:
		text = "revoked its trust in " + config
		if other {
			text = "revoked seat " + e.AgentHandle + "'s trust in " + config
		}
	default:
		text = string(e.Action) + " " + config
	}
	if e.Outcome != AuditApplied {
		text += ": " + outcomeWords(e.Outcome, e.Refusal)
	}
	return lead(actor, text)
}

// shortDigest is a digest's head, as a summary names it; the record keeps it
// whole.
func shortDigest(d string) string { return d[:min(len(d), 12)] }

// NewRepoConfigTrustActed builds the audit record for one call, with
// [RepoConfigTrustActed.Failed] derived from the outcome.
func NewRepoConfigTrustActed(e RepoConfigTrustActed) RepoConfigTrustActed {
	e.Failed = e.Outcome.failed()
	return e
}
