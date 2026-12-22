package store_test

import (
	"encoding/json"
	"testing"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/store"
)

// serialize is an event as it reaches the tag derivation: the bytes the
// publish listener marshalled, envelope and payload flattened together.
//
// Raw JSON rather than a typed event, which is deliberate and is the whole
// reason the derivation reads bytes: it is the only way to produce the case
// that matters most below, a type this build has never heard of.
func serialize(t *testing.T, body string) []byte {
	t.Helper()
	if !json.Valid([]byte(body)) {
		t.Fatalf("fixture is not JSON: %s", body)
	}
	return []byte(body)
}

func TestExtractTagsPromotesTheDimensions(t *testing.T) {
	t.Parallel()
	tags := store.ExtractTags(serialize(t, `{
		"id": "6f1a2b3c-0000-4000-8000-000000000001",
		"type": "task_assigned",
		"timestamp": "2026-04-01T12:00:00Z",
		"source": "engine",
		"trace_id": "tr-1",
		"agent_id": "agent-9",
		"role": "engineer",
		"task_id": "task-4",
		"turn_id": "turn-3",
		"sender": "alice",
		"conversation_key": "slack:C1/T1",
		"failed": false
	}`))

	want := map[string]string{
		"agent_id":         "agent-9",
		"agent_role":       "engineer",
		"task_id":          "task-4",
		"turn_id":          "turn-3",
		"sender":           "alice",
		"conversation_key": "slack:C1/T1",
	}
	for k, v := range want {
		if tags[k] != v {
			t.Errorf("tag %s = %q, want %q", k, tags[k], v)
		}
	}
	// Only set when true, so the tag doubles as a filter for failures.
	if _, present := tags["failed"]; present {
		t.Errorf("failed tag stamped on a successful event: %v", tags)
	}
}

func TestExtractTagsStampsFailure(t *testing.T) {
	t.Parallel()
	tags := store.ExtractTags(serialize(t, `{
		"id": "6f1a2b3c-0000-4000-8000-000000000002",
		"type": "agent_phase_completed",
		"timestamp": "2026-04-01T12:00:00Z",
		"source": "engine",
		"failed": true
	}`))
	if tags["failed"] != "true" {
		t.Fatalf("failed tag = %q; a listing never selects the payload, so this "+
			"is the only thing that survives into history", tags["failed"])
	}
}

// A TURN'S COMPLETION IS TAGGED WHERE ITS MESSAGES WENT BACK to its seat's inbox, and
// nowhere else: a listing holds no payload, so a count of the work that ended failed
// reads the tag, and one stamped on every completion would tell it nothing.
//
// Mutations, each red: drop the tag; stamp it whatever the completion says.
func TestExtractTagsStampsATurnTriedAgain(t *testing.T) {
	t.Parallel()
	for back, want := range map[bool]string{true: "true", false: ""} {
		body, err := json.Marshal(types.AgentTurnCompleted{TurnID: "t-1", Failed: true, WillRetry: back})
		if err != nil {
			t.Fatal(err)
		}
		if got, tagged := store.ExtractTags(body)[store.WillRetryTagKey]; got != want || tagged != back {
			t.Errorf("a completion whose messages went back: %v is tagged %q, want %q", back, got, want)
		}
	}
}

// A RECORD IS TAGGED WITH THE MCP SERVERS ITS CALLS NAMED, each once, sorted
// and delimited at both ends, so a server's recent calls are found by the tag
// rather than by reading every phase record whole: a refused call's server
// included, since it was that server's tool that was asked for, and a builtin's
// or an unknown name's never. A record that named none carries no tag.
//
// Mutation: tag by `origin` instead of `source`, and linear (refused, so
// unanswered) drops out; drop the delimiters, or the sort, and the value moves.
func TestExtractTagsNamesTheMCPServersARecordsCallsWereFor(t *testing.T) {
	t.Parallel()
	tags := store.ExtractTags(serialize(t, `{
		"type": "agent_phase_completed",
		"tool_executions": [
			{"name": "github_get_issue", "source": "mcp:github", "origin": "mcp:github"},
			{"name": "remember", "source": "builtin", "origin": "builtin"},
			{"name": "linear_list", "source": "mcp:linear", "refusal": "forbidden"},
			{"name": "github_search", "source": "mcp:github", "origin": "mcp:github"},
			{"name": "ghost", "refusal": "not_found"}
		]
	}`))
	if got := tags["mcp_servers"]; got != ",github,linear," {
		t.Errorf("mcp_servers = %q, want \",github,linear,\"", got)
	}
	none := store.ExtractTags(serialize(t, `{
		"type": "agent_phase_completed",
		"tool_executions": [{"name": "remember", "source": "builtin"}]
	}`))
	if _, present := none["mcp_servers"]; present {
		t.Errorf("a record that called no MCP server is tagged %q", none["mcp_servers"])
	}
}

// TestExtractTagsReadsUnknownTypes is why these dimensions are read off the
// envelope rather than off a decoded payload: a reader that needs the concrete
// type sees nothing at all on a type it does not know. A rolling upgrade
// publishes types the older half has never heard of; those events must still
// be indexed by the agent they concern.
func TestExtractTagsReadsUnknownTypes(t *testing.T) {
	t.Parallel()
	tags := store.ExtractTags(serialize(t, `{
		"id": "6f1a2b3c-0000-4000-8000-000000000003",
		"type": "an_event_type_from_the_future",
		"timestamp": "2026-04-01T12:00:00Z",
		"source": "engine",
		"role": "from-the-future",
		"some_field_this_build_has_never_seen": 42
	}`))
	if tags["agent_role"] != "from-the-future" {
		t.Errorf("agent_role = %q", tags["agent_role"])
	}
}

// TestExtractTagsIgnoresAWrongTypedField pins the per-field degradation: a
// value that is not a string zeroes that tag alone rather than failing the
// whole derivation, which is why every field is read on its own.
func TestExtractTagsIgnoresAWrongTypedField(t *testing.T) {
	t.Parallel()
	tags := store.ExtractTags(serialize(t, `{
		"type": "task_assigned",
		"task_id": 42,
		"sender": "alice"
	}`))
	if _, present := tags["task_id"]; present {
		t.Errorf("a numeric task_id became a tag: %v", tags)
	}
	if tags["sender"] != "alice" {
		t.Errorf("one wrong-typed field cost the rest: %v", tags)
	}
}

// TestCategoriesAreKnownValues guards the map against a typo that would file
// events under a category no dashboard filter offers — the row would be
// stored and unreachable.
func TestCategoriesAreKnownValues(t *testing.T) {
	t.Parallel()
	known := map[string]bool{
		"lifecycle": true, "task": true, "meet": true,
		"decision": true, "notification": true,
		"system": true, "turn": true,
	}
	for _, typ := range []string{
		"org_started", "task_assigned", "meet_called",
		"decision_requested", "external_notification",
		"budget_exhausted", "prefetch_summary", "executor_launched",
		"config_revision_activated",
	} {
		cat, ok := store.Category(typ)
		if !ok {
			t.Errorf("%s is not stored", typ)
			continue
		}
		if !known[cat] {
			t.Errorf("%s -> unknown category %q", typ, cat)
		}
	}
}

func TestAnUntrackedTypeIsNotStored(t *testing.T) {
	t.Parallel()
	if _, ok := store.Category("agent_turn_progress"); ok {
		t.Fatal("agent_turn_progress is a live-only signal; " +
			"agent_phase_completed is its durable record")
	}
}

// THE RUNTIME AUDIT READS ITS ROWS FROM A LISTING, which never selects the
// payload — so what sort of author acted, through which credential, with which
// tool, on which repository, into which directory and on which node must each
// survive as a tag, or the Audit log and the backup history can say only the
// summary's prose. Built from the real types, so a renamed wire field fails
// here rather than as a blank column.
func TestTheRuntimeAuditsDimensionsSurviveIntoAListing(t *testing.T) {
	t.Parallel()
	backupEvent := events.New(types.NewBackupRequested(types.BackupRequested{
		ActorName: "token:ops", ActorKind: "operator", OperatorID: "token:ops",
		Dir: "/var/backups/one", Outcome: types.AuditApplied, Streams: 12,
	}), events.TraceContext{})
	backupEvent.Node = "node-b"
	acted := events.New(types.NewOperatorActed(types.OperatorActed{
		ActorName: "maya", ActorKind: "human", OperatorID: "pat:42",
		Transport: types.TransportAct, Tool: "update_work_item",
		Outcome: types.AuditRefused, Refusal: "conflict",
	}), events.TraceContext{})
	acted.Node = "node-a"
	pushed := events.New(types.NewOperatorActed(types.OperatorActed{
		ActorName: "maya", ActorKind: "human", OperatorID: "pat:43", Transport: types.TransportGit,
		Tool: "git_push", Repo: "nimbus-web", Outcome: types.AuditRefused, Refusal: "protected_force",
	}), events.TraceContext{})
	pushed.Node = "node-c"

	for _, c := range []struct {
		event *events.Event
		want  map[string]string
	}{
		{backupEvent, map[string]string{
			"node": "node-b", "actor_kind": "operator", "operator_id": "token:ops",
			"dir": "/var/backups/one",
		}},
		{acted, map[string]string{
			"node": "node-a", "actor_kind": "human", "operator_id": "pat:42",
			"tool": "update_work_item", "failed": "true",
		}},
		{pushed, map[string]string{
			"node": "node-c", "actor_kind": "human", "operator_id": "pat:43",
			"tool": "git_push", "repo": "nimbus-web", "failed": "true",
		}},
	} {
		raw, err := json.Marshal(c.event)
		if err != nil {
			t.Fatal(err)
		}
		tags := store.ExtractTags(raw)
		for key, want := range c.want {
			if tags[key] != want {
				t.Errorf("%s: tag %s = %q, want %q (tags %v)", c.event.Type, key,
					tags[key], want, tags)
			}
		}
		// NO SEAT BESIDE THE ACTOR: a person bound to a seat is recorded
		// as the seat, so a second name would be a second author.
		if seat, held := tags["actor_seat"]; held {
			t.Errorf("%s: tagged actor_seat %q — the actor is the author", c.event.Type, seat)
		}
	}
}
