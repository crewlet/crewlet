package types

import (
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/events"
)

// THE AUDIT NAMES THE AUTHOR AS THE ACTOR — the name iam.ActorFor gives the
// caller, which is the name every record the call wrote carries — whatever the
// envelope's source says: the source is the kind of writer every runtime audit
// record shares, and a record whose actor fell back to it would read "operator
// did this" for every person in the company. The credential is beside it in
// operator_id and never in its place, so a person bound to a seat reads as
// that seat rather than as the session or token they happened to act through.
func TestARuntimeAuditRecordIsItsAuthors(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		payload events.Payload
		actor   string
		summary string
	}{{
		name: "a bound person's write",
		payload: NewOperatorActed(OperatorActed{ActorName: "jane-founder", ActorKind: "human",
			OperatorID: "session:0f3c", Tool: "create_work_item", Outcome: AuditApplied}),
		actor:   "jane-founder",
		summary: "jane-founder ran create_work_item: applied",
	}, {
		name: "an unbound credential's refused write",
		payload: NewOperatorActed(OperatorActed{ActorName: "token:ci", ActorKind: "operator",
			OperatorID: "token:ci", Tool: "update_work_item", Outcome: AuditRefused, Refusal: "not_found"}),
		actor:   "token:ci",
		summary: "token:ci ran update_work_item: refused (not_found)",
	}, {
		name: "a backup that was taken",
		payload: NewBackupRequested(BackupRequested{ActorName: "jane-founder", ActorKind: "human",
			OperatorID: "pat:4b1e", Dir: "/var/backups/one", Outcome: AuditApplied, Streams: 12}),
		actor:   "jane-founder",
		summary: "jane-founder backed up to /var/backups/one (12 streams)",
	}, {
		name: "a backup that failed",
		payload: NewBackupRequested(BackupRequested{ActorName: "token:ops", ActorKind: "operator",
			OperatorID: "token:ops", Dir: "/var/backups/two", Outcome: AuditFailed}),
		actor:   "token:ops",
		summary: "token:ops backup to /var/backups/two failed",
	}, {
		name: "damaged repository copies the Advisor had repaired",
		payload: NewCodeRepairRequested(CodeRepairRequested{ActorName: "engine:advisor", ActorKind: "system",
			OperatorID: "engine:advisor", Copies: 2, Outcome: AuditApplied}),
		actor:   "engine:advisor",
		summary: "engine:advisor had 2 damaged repository copies repaired",
	}, {
		name: "one damaged repository copy a person had repaired",
		payload: NewCodeRepairRequested(CodeRepairRequested{ActorName: "jane-founder", ActorKind: "human",
			OperatorID: "session:0f3c", Copies: 1, Outcome: AuditApplied}),
		actor:   "jane-founder",
		summary: "jane-founder had 1 damaged repository copy repaired",
	}, {
		name: "a repair asked for where no server knows of a damaged copy",
		payload: NewCodeRepairRequested(CodeRepairRequested{ActorName: "jane-founder", ActorKind: "human",
			OperatorID: "session:0f3c", Outcome: AuditRefused, Refusal: "nothing_damaged"}),
		actor:   "jane-founder",
		summary: "jane-founder asked for the damaged repository copies to be repaired: refused (nothing_damaged)",
	}, {
		name: "a node told to restart",
		payload: NewNodeOrdered(NodeOrdered{ActorName: "jane-founder", ActorKind: "human",
			OperatorID: "session:0f3c", Ordered: "node-b", Action: "restart", Outcome: AuditApplied}),
		actor:   "jane-founder",
		summary: "jane-founder told node-b to restart",
	}, {
		name: "a node told to restart at once, whatever the fleet does",
		payload: NewNodeOrdered(NodeOrdered{ActorName: "jane-founder", ActorKind: "human",
			OperatorID: "session:0f3c", Ordered: "node-b", Action: "restart", Now: true, Force: true,
			Outcome: AuditUnknown}),
		actor:   "jane-founder",
		summary: "jane-founder told node-b to restart without waiting for its work, forced: unknown",
	}, {
		name: "a drain that was refused",
		payload: NewNodeOrdered(NodeOrdered{ActorName: "token:ops", ActorKind: "operator",
			OperatorID: "token:ops", Ordered: "node-b", Action: "drain", Outcome: AuditRefused, Refusal: "nodes_away"}),
		actor:   "token:ops",
		summary: "token:ops told node-b to drain: refused (nodes_away)",
	}, {
		name: "a node removed for good, its work not waited for",
		payload: NewNodeOrdered(NodeOrdered{ActorName: "jane-founder", ActorKind: "human",
			OperatorID: "session:0f3c", Ordered: "node-b", Action: NodeRemove, Now: true, Outcome: AuditApplied}),
		actor:   "jane-founder",
		summary: "jane-founder had node-b removed from the fleet without waiting for its work",
	}, {
		name: "a node removed with what only it had",
		payload: NewNodeOrdered(NodeOrdered{ActorName: "jane-founder", ActorKind: "human",
			OperatorID: "session:0f3c", Ordered: "node-b", Action: NodeRemove, WithoutCopies: true, Outcome: AuditApplied}),
		actor:   "jane-founder",
		summary: "jane-founder had node-b removed from the fleet, giving up any data that only it had",
	}, {
		name: "a node that was to go with whatever only it had, and didn't",
		payload: NewNodeOrdered(NodeOrdered{ActorName: "jane-founder", ActorKind: "human",
			OperatorID: "session:0f3c", Ordered: "node-b", Action: NodeRemove, WithoutRoles: true, WithoutCopies: true,
			Outcome: AuditRefused, Refusal: "node_needed"}),
		actor: "jane-founder",
		summary: "jane-founder had node-b removed from the fleet, giving up any role and any data that only it had: " +
			"refused (node_needed)",
	}, {
		name: "a node had back that nobody had removed",
		payload: NewNodeOrdered(NodeOrdered{ActorName: "jane-founder", ActorKind: "human",
			OperatorID: "session:0f3c", Ordered: "node-b", Action: NodeReadmit, Outcome: AuditRefused, Refusal: "node_not_removed"}),
		actor:   "jane-founder",
		summary: "jane-founder had node-b back in the fleet: refused (node_not_removed)",
	}, {
		name: "the company's data sent onto two more nodes",
		payload: NewNodeOrdered(NodeOrdered{ActorName: "jane-founder", ActorKind: "human",
			OperatorID: "session:0f3c", Ordered: "node-a", Action: NodeGrow, With: []string{"node-b", "node-c"}, Now: true, Outcome: AuditApplied}),
		actor:   "jane-founder",
		summary: "jane-founder had node-b and node-c keep the company's data beside node-a without waiting for its work",
	}, {
		name: "and that called off when it wasn't under way",
		payload: NewNodeOrdered(NodeOrdered{ActorName: "jane-founder", ActorKind: "human",
			OperatorID: "session:0f3c", Ordered: "node-a", Action: NodeStaysAlone, Outcome: AuditRefused, Refusal: "fleet_growth_unknown"}),
		actor:   "jane-founder",
		summary: "jane-founder had node-a go on keeping the company's data alone: refused (fleet_growth_unknown)",
	}, {
		name: "a code for a server to join with",
		payload: NewNodeJoinActed(NodeJoinActed{ActorName: "jane-founder", ActorKind: "human", OperatorID: "session:0f3c",
			Action: NodeJoinMake, Join: "000g40r4", Outcome: AuditApplied}),
		actor:   "jane-founder",
		summary: "jane-founder made a code for a server to join with",
	}, {
		name: "a server let in",
		payload: NewNodeJoinActed(NodeJoinActed{ActorName: "jane-founder", ActorKind: "human", OperatorID: "session:0f3c",
			Action: NodeJoinApprove, Join: "000g40r4", Machine: "build-box", Node: "node-d", Outcome: AuditApplied}),
		actor:   "jane-founder",
		summary: "jane-founder let a server join as node-d",
	}, {
		name: "one let in under an id that another has",
		payload: NewNodeJoinActed(NodeJoinActed{ActorName: "jane-founder", ActorKind: "human", OperatorID: "session:0f3c",
			Action: NodeJoinApprove, Join: "000g40r4", Node: "node-b", Outcome: AuditRefused, Refusal: "join_node_taken"}),
		actor:   "jane-founder",
		summary: "jane-founder let a server join as node-b: refused (join_node_taken)",
	}, {
		name: "one given its settings",
		payload: NewNodeJoinActed(NodeJoinActed{ActorName: "Crewlet", ActorKind: "system",
			Action: NodeJoinGive, Join: "000g40r4", Machine: "build-box", Node: "node-d", Outcome: AuditApplied}),
		actor:   "Crewlet",
		summary: "Crewlet gave node-d its settings, with the company's keys",
	}, {
		name: "a code that no server had asked with, taken back",
		payload: NewNodeJoinActed(NodeJoinActed{ActorName: "jane-founder", ActorKind: "human", OperatorID: "session:0f3c",
			Action: NodeJoinEnd, Join: "000g40r4", Was: "open", Outcome: AuditApplied}),
		actor:   "jane-founder",
		summary: "jane-founder took back a code for a server to join with",
	}, {
		name: "a server turned away",
		payload: NewNodeJoinActed(NodeJoinActed{ActorName: "jane-founder", ActorKind: "human", OperatorID: "session:0f3c",
			Action: NodeJoinEnd, Join: "000g40r4", Was: "asked", Machine: "build-box", Outcome: AuditApplied}),
		actor:   "jane-founder",
		summary: "jane-founder turned a server away that asked to join",
	}, {
		name: "one turned away that was let in and hadn't come",
		payload: NewNodeJoinActed(NodeJoinActed{ActorName: "jane-founder", ActorKind: "human", OperatorID: "session:0f3c",
			Action: NodeJoinEnd, Join: "000g40r4", Was: "approved", Machine: "build-box", Node: "node-d", Outcome: AuditApplied}),
		actor:   "jane-founder",
		summary: "jane-founder turned a server away that was let in as node-d",
	}, {
		name: "one that never started",
		payload: NewNodeJoinActed(NodeJoinActed{ActorName: "jane-founder", ActorKind: "human", OperatorID: "session:0f3c",
			Action: NodeJoinEnd, Join: "000g40r4", Was: "given", Machine: "build-box", Node: "node-d", Outcome: AuditApplied}),
		actor:   "jane-founder",
		summary: "jane-founder gave up on node-d, which has its settings",
	}, {
		name: "what the whole fleet has one value of, changed",
		payload: NewFleetSettingsChanged(FleetSettingsChanged{ActorName: "jane-founder", ActorKind: "human",
			OperatorID: "session:0f3c", Outcome: AuditApplied, Settings: []FleetSettingMove{
				{Name: "stream.replicas", Before: "1", After: "3"}, {Name: "stream.event_retention_hours", After: "72"}}}),
		actor: "jane-founder",
		summary: "jane-founder changed for the whole fleet: stream.replicas from 1 to 3 and " +
			"stream.event_retention_hours to 72",
	}, {
		name: "a setting of the whole fleet's that is nobody's any longer, by a write that nobody answered",
		payload: NewFleetSettingsChanged(FleetSettingsChanged{ActorName: "jane-founder", ActorKind: "human",
			OperatorID: "session:0f3c", Outcome: AuditUnknown, Settings: []FleetSettingMove{
				{Name: "stream.event_retention_hours", Before: "72"}}}),
		actor: "jane-founder",
		summary: "jane-founder changed for the whole fleet: stream.event_retention_hours (was 72, now left as it is on each " +
			"stream): unknown",
	}, {
		name: "a refused change of the whole fleet's settings, by their names alone",
		payload: NewFleetSettingsChanged(FleetSettingsChanged{ActorName: "token:ops", ActorKind: "operator",
			OperatorID: "token:ops", Outcome: AuditRefused, Refusal: "validation_error",
			Settings: []FleetSettingMove{{Name: "stream.replicas"}}}),
		actor:   "token:ops",
		summary: "token:ops changed for the whole fleet: stream.replicas: refused (validation_error)",
	}, {
		name: "an object store that somebody gave up",
		payload: NewObjectStoreGivenUp(ObjectStoreGivenUp{ActorName: "jane-founder", ActorKind: "human",
			OperatorID: "session:0f3c", Store: "s3:https://s3.example.com/files/acme/", Outcome: AuditApplied}),
		actor:   "jane-founder",
		summary: "jane-founder gave up the object store s3:https://s3.example.com/files/acme/",
	}, {
		name: "an object store that files still go into, which nobody gives up",
		payload: NewObjectStoreGivenUp(ObjectStoreGivenUp{ActorName: "jane-founder", ActorKind: "human",
			OperatorID: "session:0f3c", Store: "nats", Outcome: AuditRefused, Refusal: "object_store_not_left"}),
		actor:   "jane-founder",
		summary: "jane-founder gave up the object store nats: refused (object_store_not_left)",
	}, {
		name: "an object store that nobody knows of",
		payload: NewObjectStoreGivenUp(ObjectStoreGivenUp{ActorName: "token:ops", ActorKind: "operator",
			OperatorID: "token:ops", Outcome: AuditRefused, Refusal: "object_store_not_left"}),
		actor:   "token:ops",
		summary: "token:ops gave up an object store that the company's files were never in: refused (object_store_not_left)",
	}, {
		name: "another encryption key that somebody asked for",
		payload: NewFleetKeyActed(FleetKeyActed{ActorName: "jane-founder", ActorKind: "human", OperatorID: "session:0f3c",
			Action: FleetKeyRenew, KeyID: "0b0b0b0b0b0b", Outcome: AuditApplied}),
		actor:   "jane-founder",
		summary: "jane-founder renewed the encryption key",
	}, {
		name: "one that waits for a node",
		payload: NewFleetKeyActed(FleetKeyActed{ActorName: "jane-founder", ActorKind: "human", OperatorID: "session:0f3c",
			Action: FleetKeyRenew, KeyID: "0b0b0b0b0b0b", Outcome: AuditPending}),
		actor:   "jane-founder",
		summary: "jane-founder renewed the encryption key: pending",
	}, {
		name: "one asked of a node that can't renew it",
		payload: NewFleetKeyActed(FleetKeyActed{ActorName: "token:ops", ActorKind: "operator", OperatorID: "token:ops",
			Action: FleetKeyRenew, Outcome: AuditRefused, Refusal: "fleet_key_shut"}),
		actor:   "token:ops",
		summary: "token:ops renewed the encryption key: refused (fleet_key_shut)",
	}, {
		name: "one that came into use, whoever asked for it",
		payload: NewFleetKeyActed(FleetKeyActed{ActorName: "Crewlet", ActorKind: "system",
			Action: FleetKeyUse, KeyID: "0b0b0b0b0b0b", Outcome: AuditApplied}),
		actor:   "Crewlet",
		summary: "Crewlet brought another encryption key into use",
	}, {
		name: "a change of the whole fleet's settings that names none",
		payload: NewFleetSettingsChanged(FleetSettingsChanged{ActorName: "token:ops", ActorKind: "operator",
			OperatorID: "token:ops", Outcome: AuditFailed}),
		actor:   "token:ops",
		summary: "token:ops changed the whole fleet's settings: failed",
	}, {
		name: "a credential set on a model, named and never valued",
		payload: NewModelActed(ModelActed{ActorName: "jane-founder", ActorKind: "human",
			OperatorID: "session:0f3c", Action: ModelCredential, ProviderKey: "sonnet",
			Names: []string{"ANTHROPIC_API_KEY_SONNET"}, Outcome: AuditApplied}),
		actor:   "jane-founder",
		summary: "jane-founder set the credential of model sonnet (ANTHROPIC_API_KEY_SONNET)",
	}, {
		name: "a credential the vendor refused, on a dry run",
		payload: NewModelActed(ModelActed{ActorName: "jane-founder", ActorKind: "human",
			Action: ModelCredential, ProviderKey: "sonnet", DryRun: true,
			Names: []string{"K"}, Outcome: AuditRefused, Refusal: "credential_refused"}),
		actor:   "jane-founder",
		summary: "jane-founder tested a credential for model sonnet (K): refused (credential_refused)",
	}, {
		name: "a retry",
		payload: NewModelActed(ModelActed{ActorName: "token:ops", ActorKind: "operator",
			Action: ModelRetry, ProviderKey: "default", Outcome: AuditApplied}),
		actor:   "token:ops",
		summary: "token:ops retried model default",
	}, {
		name: "an MCP server restarted on every node",
		payload: NewMCPServerActed(MCPServerActed{ActorName: "jane-founder", ActorKind: "human",
			OperatorID: "session:0f3c", Action: MCPServerRestart, Server: "tracker",
			Outcome: AuditApplied}),
		actor:   "jane-founder",
		summary: "jane-founder restarted MCP server tracker",
	}, {
		name: "one seat's instance of an MCP server, refused",
		payload: NewMCPServerActed(MCPServerActed{ActorName: "token:ops", ActorKind: "operator",
			Action: MCPServerRestart, Server: "tracker", Seat: "cto", Outcome: AuditRefused,
			Refusal: "conflict"}),
		actor:   "token:ops",
		summary: "token:ops restarted MCP server tracker for seat cto: refused (conflict)",
	}, {
		name: "an MCP server tested for one seat",
		payload: NewMCPServerActed(MCPServerActed{ActorName: "jane-founder", ActorKind: "human",
			Action: MCPServerCheck, Server: "tracker", Seat: "cto", Outcome: AuditApplied}),
		actor:   "jane-founder",
		summary: "jane-founder tested MCP server tracker for seat cto",
	}, {
		name: "a draft of an MCP server tested, refused",
		payload: NewMCPServerActed(MCPServerActed{ActorName: "jane-founder", ActorKind: "human",
			Action: MCPServerCheck, Server: "wiki", Draft: true, Outcome: AuditRefused,
			Refusal: "step_up_required"}),
		actor:   "jane-founder",
		summary: "jane-founder tested a draft of MCP server wiki: refused (step_up_required)",
	}, {
		name: "an MCP server address checked",
		payload: NewMCPServerActed(MCPServerActed{ActorName: "jane-founder", ActorKind: "human",
			Action: MCPServerProbe, Address: "https://mcp.example.com/mcp", Outcome: AuditApplied}),
		actor:   "jane-founder",
		summary: "jane-founder checked the MCP server address https://mcp.example.com/mcp",
	}, {
		name: "an MCP server's header stored for one seat, by name alone",
		payload: NewMCPServerActed(MCPServerActed{ActorName: "jane-founder", ActorKind: "human",
			Action: MCPServerStoreValue, Server: "tracker", Seat: "cto", Key: "TOKEN",
			Variable: "MCP_TRACKER_TOKEN_CTO", Outcome: AuditApplied}),
		actor:   "jane-founder",
		summary: "jane-founder stored TOKEN of MCP server tracker as MCP_TRACKER_TOKEN_CTO for seat cto",
	}, {
		name: "an MCP server's header whose test failed",
		payload: NewMCPServerActed(MCPServerActed{ActorName: "jane-founder", ActorKind: "human",
			Action: MCPServerStoreValue, Server: "linear", Key: "Authorization",
			Variable: "MCP_LINEAR_AUTHORIZATION", Outcome: AuditRefused, Refusal: "value_test_failed"}),
		actor: "jane-founder",
		summary: "jane-founder stored Authorization of MCP server linear as MCP_LINEAR_AUTHORIZATION: " +
			"refused (value_test_failed)",
	}, {
		name: "an MCP server's tool levels set",
		payload: NewMCPServerActed(MCPServerActed{ActorName: "jane-founder", ActorKind: "human",
			Action: MCPServerSetTools, Server: "github", Outcome: AuditApplied}),
		actor:   "jane-founder",
		summary: "jane-founder set the tool levels of MCP server github",
	}, {
		name: "a change to an MCP server's tool levels checked and refused, said as a check",
		payload: NewMCPServerActed(MCPServerActed{ActorName: "jane-founder", ActorKind: "human",
			Action: MCPServerSetTools, Server: "github", DryRun: true, Outcome: AuditRefused,
			Refusal: "validation_error"}),
		actor:   "jane-founder",
		summary: "jane-founder checked a change to the tool levels of MCP server github: refused (validation_error)",
	}, {
		name: "a device sign-in cancelled, said apart from its start",
		payload: NewModelActed(ModelActed{ActorName: "jane-founder", ActorKind: "human",
			Action: ModelDeviceSignInCancel, ProviderKey: "codex", Outcome: AuditApplied}),
		actor:   "jane-founder",
		summary: "jane-founder cancelled the device sign-in for model codex",
	}, {
		name: "a device sign-in that expired, as what became of the person's",
		payload: NewModelActed(ModelActed{ActorName: "jane-founder", ActorKind: "human",
			Action: ModelDeviceSignInEnded, ProviderKey: "codex", Status: "expired",
			Outcome: AuditApplied}),
		actor:   "jane-founder",
		summary: "jane-founder's device sign-in for model codex expired before it was approved",
	}, {
		name: "a device sign-in approved whose login was not stored",
		payload: NewModelActed(ModelActed{ActorName: "jane-founder", ActorKind: "human",
			Action: ModelDeviceSignInEnded, ProviderKey: "codex", Status: "approved",
			Outcome: AuditFailed}),
		actor: "jane-founder",
		summary: "jane-founder's device sign-in for model codex was approved, and its login " +
			"was not stored everywhere",
	}, {
		name: "a seat trusting a repository's config in its own run",
		payload: NewRepoConfigTrustActed(RepoConfigTrustActed{ActorName: "cto", ActorKind: "agent",
			Action: RepoConfigTrust, AgentHandle: "cto", Repo: "web", Harness: "antigravity-cli",
			Digest: "3f2a9c1b7d04e5f6", Outcome: AuditApplied}),
		actor:   "cto",
		summary: "cto trusted the antigravity-cli config of repository web (3f2a9c1b7d04)",
	}, {
		name: "a person revoking a seat's trust",
		payload: NewRepoConfigTrustActed(RepoConfigTrustActed{ActorName: "jane-founder", ActorKind: "human",
			OperatorID: "session:0f3c", Action: RepoConfigRevoke, AgentHandle: "cto", Repo: "web",
			Harness: "antigravity-cli", Digest: "3f2a9c1b7d04e5f6", Outcome: AuditApplied}),
		actor:   "jane-founder",
		summary: "jane-founder revoked seat cto's trust in the antigravity-cli config of repository web (3f2a9c1b7d04)",
	}}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := actorOf(tc.payload, OperatorSource); got != tc.actor {
				t.Errorf("the actor is %q, want the author %q", got, tc.actor)
			}
			if got := summaryOf(tc.payload, OperatorSource); got != tc.summary {
				t.Errorf("summary = %q, want %q", got, tc.summary)
			}
		})
	}
}

// A GIT PUSH IS SUMMARISED WITH ITS REPOSITORY: a refused push writes no row
// in the code domain, so its audit record is the only one that says where it
// was refused — a summary without the repository says somebody was refused
// somewhere.
func TestAGitPushIsSummarisedWithItsRepository(t *testing.T) {
	t.Parallel()
	payload := NewOperatorActed(OperatorActed{ActorName: "jane-founder", ActorKind: "human",
		OperatorID: "pat:4b1e", Transport: TransportGit, Tool: "git_push", Repo: "nimbus-web",
		Outcome: AuditRefused, Refusal: "protected_force"})
	const want = "jane-founder ran git_push on nimbus-web: refused (protected_force)"
	if got := summaryOf(payload, OperatorSource); got != want {
		t.Errorf("summary = %q, want %q", got, want)
	}
}

// A REFUSED OR FAILED CALL IS MARKED FAILED, and nothing else is: the flag is
// what the event store tags a row by, and the log's failure filter is how an
// operator finds the call that did not happen. It is derived from the outcome
// rather than set beside it, so the two cannot disagree.
func TestOnlyARefusedOrFailedCallIsMarkedFailed(t *testing.T) {
	t.Parallel()
	all := []AuditOutcome{AuditApplied, AuditPending, AuditUnknown, AuditRefused, AuditFailed}
	for _, o := range all {
		if !o.Valid() {
			t.Errorf("%q is not a valid outcome", o)
		}
		want := o == AuditRefused || o == AuditFailed
		if got := NewOperatorActed(OperatorActed{Outcome: o}).Failed; got != want {
			t.Errorf("an act that was %s is failed=%v, want %v", o, got, want)
		}
		if got := NewBackupRequested(BackupRequested{Outcome: o}).Failed; got != want {
			t.Errorf("a backup that was %s is failed=%v, want %v", o, got, want)
		}
		if got := NewCodeRepairRequested(CodeRepairRequested{Outcome: o}).Failed; got != want {
			t.Errorf("a repair of the damaged copies that was %s is failed=%v, want %v", o, got, want)
		}
		if got := NewNodeOrdered(NodeOrdered{Outcome: o}).Failed; got != want {
			t.Errorf("an order to a node that was %s is failed=%v, want %v", o, got, want)
		}
		if got := NewNodeJoinActed(NodeJoinActed{Outcome: o}).Failed; got != want {
			t.Errorf("a server's join that was %s is failed=%v, want %v", o, got, want)
		}
		if got := NewFleetSettingsChanged(FleetSettingsChanged{Outcome: o}).Failed; got != want {
			t.Errorf("a change of the fleet's settings that was %s is failed=%v, want %v", o, got, want)
		}
		if got := NewObjectStoreGivenUp(ObjectStoreGivenUp{Outcome: o}).Failed; got != want {
			t.Errorf("a store given up that was %s is failed=%v, want %v", o, got, want)
		}
		if got := NewFleetKeyActed(FleetKeyActed{Outcome: o}).Failed; got != want {
			t.Errorf("another key asked for that was %s is failed=%v, want %v", o, got, want)
		}
		if got := NewRepoConfigTrustActed(RepoConfigTrustActed{Outcome: o}).Failed; got != want {
			t.Errorf("a repository config trust that was %s is failed=%v, want %v", o, got, want)
		}
	}
	if AuditOutcome("maybe").Valid() || slices.Contains(all, "") {
		t.Error("an outcome outside the five is valid")
	}
}
