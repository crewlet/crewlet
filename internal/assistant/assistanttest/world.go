package assistanttest

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"

	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/assistant/exec"
	"github.com/crewlet/crewlet/internal/assistant/wire"
)

// RecordID is the one record id the examples and [World] name, so a call
// built from [ExampleArgs] or [ProposalArgs] reads a record World holds.
const RecordID = "5f0c5c8e-1a2b-4c3d-8e9f-0a1b2c3d4e5f"

// The atlas entries [World] holds: a service a person confirmed, a second
// service somebody retired, and the server the first runs on.
const (
	AtlasServiceID = "0b6e1a52-3c4d-4e5f-8a9b-0c1d2e3f4a5b"
	AtlasTwinID    = "1c7f2b63-4d5e-4f60-9b0c-1d2e3f4a5b6c"
	AtlasHostID    = "2d803c74-5e6f-4071-8c1d-2e3f4a5b6c7d"
)

// atlasEntry is one atlas entry as `GET /atlas/{id}` answers it.
func atlasEntry(id, kind, key, name, state string, facts, relations, sources []any) map[string]any {
	return map[string]any{"revision": "r1", "coverage": []any{}, "withheld": 0, "used_by": []any{},
		"entry": map[string]any{"id": id, "ref": map[string]any{"kind": kind, "key": key}, "name": name,
			"members": []any{map[string]any{"kind": kind, "key": key}}, "state": state,
			"facts": facts, "relations": relations, "sources": sources}}
}

// person and github are the two sources the atlas entries cite.
var (
	byPerson = map[string]any{"kind": "person", "name": "pm"}
	byGitHub = map[string]any{"kind": "integration", "name": "github"}
)

// World is a small company as the routes a write's preview reads answer it,
// by request path and in each route's own shape: a task with a decision on its
// thread, a person's priorities, an agent, a parked executor, a page, an
// artifact, and a private chat room with a message in it. Every proposing tool
// called with its [ProposalArgs] previews against it.
func World() map[string]any {
	return map[string]any{
		"/worklet/ENG-42": map[string]any{"task": map[string]any{"id": RecordID, "key": "ENG-42",
			"title": "Ship it", "status": "todo", "priority": "normal", "assignee": "pm",
			"body": "The old description.", "version": 3, "tags": []any{"release"}}},
		"/worklet/comments": map[string]any{"item": RecordID, "key": "ENG-42", "title": "Ship it",
			"comments": []any{map[string]any{"id": "c1", "ask": "pm", "body": "Which day?",
				"decision": map[string]any{"question": "Which day?", "options": []any{
					map[string]any{"id": "a", "label": "Monday"}}}}}},
		"/worklet/my-work": map[string]any{"handle": "pm"},
		// WHOSE QUESTIONS ARE WHOSE: the person's own record, which a
		// question put to them is asked of.
		"/worklet/decisions": map[string]any{"handle": "pm", "items": []any{}, "more": false},
		// WHO IS ASKING, and where a create of theirs that names no project or
		// container lands: what a create's preview resolves its default from.
		"/viewer": map[string]any{"handle": "pm", "project": "ENG", "space": "ENG"},
		"/worklet/inbox": map[string]any{"handle": "pm", "notices": []any{
			map[string]any{"record_id": "r1", "subject_key": "ENG-42", "excerpt": "Ship it moved to review."},
			map[string]any{"record_id": "r2", "subject_key": "SEC-7", "excerpt": "Rotate the signing key."}}},
		"/worklet/people/pm": map[string]any{"handle": "pm", "version": 7, "priorities": []any{"ENG-9"}},
		"/org": map[string]any{"timezone": "Europe/Berlin",
			"roles": []any{map[string]any{"handle": "pm", "name": "Product manager", "kind": "agent"},
				map[string]any{"handle": "qa", "name": "QA Engineer", "kind": "agent"}},
			"units": []any{map[string]any{"name": "Platform", "roles": []any{
				map[string]any{"handle": "ada", "name": "Ada Lovelace", "kind": "human"}},
				"children": []any{map[string]any{"name": "Backend", "roles": []any{
					map[string]any{"handle": "engineer", "name": "Backend engineer", "kind": "agent"},
					map[string]any{"handle": "dev", "name": "Developer", "kind": "agent"}}}}}}},
		"/agents/pm": map[string]any{"handle": "pm", "role": "Product manager",
			"live": map[string]any{"activity": "working"}},
		"/executors": map[string]any{"runs": []any{map[string]any{"turn_id": RecordID,
			"launch_id": "launch-1", "agent_handle": "dev", "work_key": "ENG-42",
			"question": "Which branch?", "question_context": "",
			"decision": map[string]any{"question": "Which branch?", "role": "approver",
				"options": []any{map[string]any{"id": "main", "label": "Target main"},
					map[string]any{"id": "next", "label": "Target next"}}}}}},
		"/doclet/pages/" + RecordID: map[string]any{"page": map[string]any{"id": RecordID,
			"title": "Runbook", "body": "Step one.", "version": 2}},
		"/artifacts/" + RecordID: map[string]any{"id": RecordID, "title": "Q3 deck",
			"kind": "slides", "head_number": 5},
		// THE ATLAS: checkout-api, which a person confirmed, runs on web-2 and
		// is owned by pm; checkout, which somebody retired; and web-2.
		"/atlas/" + AtlasServiceID: atlasEntry(AtlasServiceID, "service", "checkout-api", "Checkout API",
			"confirmed", []any{
				map[string]any{"fact": "name", "value": map[string]any{"type": "label", "text": "Checkout API"},
					"source": byGitHub, "word": "confirmed", "standing": "settled"},
				map[string]any{"fact": "environment", "value": map[string]any{"type": "word", "text": "production"},
					"source": byPerson, "word": "confirmed", "standing": "settled"}},
			[]any{map[string]any{"relation": "runs_on", "to": AtlasHostID, "source": byPerson,
				"word": "confirmed", "standing": "settled"},
				map[string]any{"relation": "owned_by", "external": "seat", "name": "pm", "source": byPerson,
					"word": "confirmed", "standing": "settled"}},
			[]any{byGitHub, byPerson}),
		"/atlas/" + AtlasTwinID: atlasEntry(AtlasTwinID, "service", "checkout", "checkout", "retired",
			[]any{}, []any{}, []any{byPerson}),
		"/atlas/" + AtlasHostID: atlasEntry(AtlasHostID, "host", "addr/web-2.acme.example", "web-2",
			"confirmed", []any{}, []any{}, []any{byPerson}),
		"/config/charter": Charter(WorldMission, "Settling up takes seconds.",
			"Morgan is the final authority.", "Money is an integer number of cents."),
		// A PRIVATE ROOM pm follows whole and ada is in, and the message pm
		// wrote in it, as the room's read and the thread read answer them.
		"/chatlet/channels/" + RecordID: map[string]any{"read_level": "stale", "complete": true,
			"channel": map[string]any{"id": RecordID, "kind": "private", "name": "launch",
				"topic": "Friday's release", "purpose": "Shipping the release",
				"created_by": "pm"},
			"revision": 4, "message_seq": 12, "member": true,
			"members": []any{map[string]any{"handle": "pm", "follow_all": true},
				map[string]any{"handle": "ada"}}},
		// WHOM A DRAFT IN IT WOULD REACH: pm, who follows the room whole.
		"/chatlet/channels/" + RecordID + "/reach": map[string]any{"channel_id": RecordID,
			"reach": map[string]any{"recipients": []any{
				map[string]any{"handle": "pm", "reason": "follow_all"}}}},
		"/chatlet/channels/" + RecordID + "/threads/" + RecordID: map[string]any{
			"channel_id": RecordID, "root": map[string]any{
				"message": map[string]any{"id": RecordID, "channel_id": RecordID,
					"author": "pm", "author_kind": "agent", "body": "The old words.",
					"links": []any{"https://example.com/plan"}},
				"channel_seq": 12,
				"position":    map[string]any{"stream": "chat", "generation": 1, "seq": 42}}},
		"/config/roles/qa": Entity(`"rev-4"`, map[string]any{"handle": "qa",
			"name": "QA Engineer", "goal": "Review the tests.",
			"token_budget": map[string]any{"day": 1000000}}),
		"/config": Entity(`"rev-4"`, map[string]any{"name": "Acme",
			"token_budget": map[string]any{"day": 10000000, "month": 120000000}}),
		// GOOGLE PLAY'S SETUP: Google Cloud connected, the Play switch off.
		"/setup/integrations/google_play": Entity(`"rev-4"`, map[string]any{"key": "google_play", "configured": false,
			"requirements": []any{map[string]any{"field": "enabled", "label": "Let agents reach Google Play",
				"kind": "toggle", "config_path": "integrations.google_play.enabled", "required": true,
				"hidden": true, "default": "true", "present": false, "resolved": nil}},
			"prepare": []any{
				map[string]any{"id": "connect-google-cloud-first", "title": "Connect Google Cloud first", "where": "Crewlet",
					"text":  []any{map[string]any{"text": "Connect Google Cloud first."}},
					"needs": "google_cloud", "connected": true, "done": true},
				map[string]any{"id": "turn-google-play-on", "title": "Turn Google Play on", "where": "Crewlet", "asks": []any{"enabled"},
					"text": []any{map[string]any{"text": "Press Connect here."}}, "done": false}}}),
		// DATADOG'S AGENTS TAB: the QA engineer off, and the roles the
		// organization lists, under the company revision's tag.
		"/setup/integrations/datadog/access": Entity(`"rev-4"`, map[string]any{
			"kind": "datadog", "revision": "rev-4", "syncing": false,
			"options": []any{map[string]any{"lane": "datadog", "live": true, "levels": []any{
				map[string]any{"id": "role-ro", "name": "Datadog Read Only Role"},
				map[string]any{"id": "role-admin", "name": "Datadog Admin Role",
					"administers": true}}}},
			"seats": []any{map[string]any{"handle": "qa", "name": "QA Engineer",
				"lanes": map[string]any{"datadog": map[string]any{
					"desired": map[string]any{"enabled": false}, "observed": map[string]any{
						"exists": false, "enabled": false}, "plan": []any{}, "tool": "off"}}}}}),
	}
}

// Entity is a configuration read's answer: the record as JSON under the
// strong entity tag tag, as `GET /config` and `GET /config/{kind}/{id}`
// answer one.
func Entity(tag string, record map[string]any) exec.Response {
	raw, _ := json.Marshal(record)
	return exec.Response{Status: http.StatusOK, Header: http.Header{"Etag": {tag}}, Body: raw}
}

// WorldMission is the mission [World]'s principles state, with the stray word
// a person asks the assistant to remove.
const WorldMission = "Help friends share costs fairly. test"

// Charter is `GET /config/charter`'s answer for the three parts: the
// principles as JSON, and an entity tag that is a digest of them, as the route
// answers one (a strong tag naming exactly these bytes).
func Charter(mission, vision string, policies ...string) exec.Response {
	if policies == nil {
		policies = []string{}
	}
	raw, _ := json.Marshal(map[string]any{"mission": mission, "vision": vision,
		"policies": policies})
	sum := sha256.Sum256(raw)
	return exec.Response{Status: http.StatusOK,
		Header: http.Header{"Etag": {`"charter-` + hex.EncodeToString(sum[:16]) + `"`}},
		Body:   raw}
}

// ProposalArgs are each proposing tool's call against [World], the page
// change's against a page that accepts `work.filter.apply` ([FilterPage]).
var ProposalArgs = map[string]map[string]any{
	"create_task": {"title": "File the report", "assignee": "pm", "body": "Details."},
	"update_task": {"item": "ENG-42", "if_match": float64(3), "status": "in_progress",
		"assignee": "dev", "body": "A new description."},
	"comment_on_task":           {"item": "ENG-42", "body": "Done on my side."},
	"answer_decision":           {"item": "ENG-42", "choice": "a"},
	"set_my_priorities":         {"items": []any{"ENG-42", "ENG-9"}},
	"mark_inbox":                {"read": []any{"r1", "r2"}},
	"pause_agent":               {"handle": "pm", "reason": "Too many hand-offs.", "stop_running": true},
	"resume_agent":              {"handle": "pm"},
	"steer_turn":                {"turn_id": RecordID, "note": "Use the staging branch."},
	"reset_agent_plans":         {"handle": "pm", "turn_id": RecordID},
	"delete_agent_memory":       {"handle": "pm", "harness": "claude-code", "path": "memory/notes.md"},
	"answer_executor":           {"turn_id": RecordID, "launch_id": "launch-1", "choice": "main"},
	"create_page":               {"title": "Onboarding", "body": "Welcome."},
	"edit_page":                 {"page": RecordID, "base_version": float64(2), "body": "Step one, then two."},
	"share_artifact":            {"artifact": RecordID, "to": "company", "role": "viewer"},
	"unshare_artifact":          {"artifact": RecordID, "from": "unit:platform"},
	"propose_page_change":       {"action": "work.filter.apply", "args": map[string]any{"status": "blocked"}},
	"read_screen":               {},
	"update_company_principles": {"mission": "Help friends share costs fairly."},
	"post_chat_message":         {"channel": RecordID, "body": "Ship it on Friday."},
	"reply_in_chat_thread":      {"channel": RecordID, "reply_to": RecordID, "body": "Agreed."},
	"send_direct_message":       {"to": []any{"ada"}, "body": "Can you review the plan?"},
	"hand_over_chat":            {"to": "engineer", "body": "Find out why checkout is slow."},
	"edit_chat_message":         {"channel": RecordID, "message_id": RecordID, "body": "The new words."},
	"delete_chat_message":       {"channel": RecordID, "message_id": RecordID},
	"update_chat_room":          {"channel": RecordID, "topic": "Monday's release"},
	// THE WHOLE MEMBERSHIP AFTER THE CHANGE: pm stays, by handle alone, the
	// engineer joins and ada, whom the call names, leaves.
	"set_chat_room_members": {"channel": RecordID, "members": []any{
		map[string]any{"handle": "pm"}, map[string]any{"handle": "engineer"}},
		"removes": []any{"ada"}},
	"leave_chat_room":  {"channel": RecordID},
	"set_token_budget": {"seat": "qa", "window": "day", "tokens": float64(1500000)},
	"set_seat_access": {"handle": "qa", "integration": "datadog", "enabled": true,
		"access": "Datadog Read Only Role"},
	"do_setup_step":          {"integration": "google_play", "step": "enabled"},
	"add_atlas_entry":        {"kind": "service", "key": "billing", "name": "Billing"},
	"correct_atlas_fact":     {"atlas_entry": AtlasServiceID, "fact": "environment", "value": "staging"},
	"confirm_atlas_entry":    {"atlas_entry": AtlasServiceID, "fact": "name"},
	"relate_atlas_entries":   {"atlas_entry": AtlasServiceID, "relation": "depends_on", "to": AtlasTwinID},
	"unrelate_atlas_entries": {"atlas_entry": AtlasServiceID, "relation": "runs_on", "to": AtlasHostID},
	"set_atlas_owner":        {"atlas_entry": AtlasServiceID, "seat": "qa"},
	"retire_atlas_entry":     {"atlas_entry": AtlasServiceID},
	"restore_atlas_entry":    {"atlas_entry": AtlasTwinID},
	"merge_atlas_entries":    {"atlas_entry": AtlasServiceID, "other": AtlasTwinID},
	"split_atlas_entries":    {"atlas_entry": AtlasServiceID, "other": AtlasTwinID},
	"purge_atlas_entry":      {"atlas_entry": AtlasTwinID},
}

// Answer is what a route answers world's record at r's path: 200 with it, or
// 404 in the engine's envelope when world holds none. A record that is itself
// a response (one whose route answers a header, [Charter]) is answered as it
// is.
func Answer(world map[string]any, r exec.Request) exec.Response {
	body, ok := world[r.Path]
	if !ok {
		return exec.Response{Status: http.StatusNotFound,
			Body: []byte(`{"error":"not_found","message":"There is no such record here."}`)}
	}
	if resp, whole := body.(exec.Response); whole {
		return resp
	}
	raw, err := json.Marshal(body)
	if err != nil {
		// A world is literals this package writes; one that does not encode
		// is a defect in the fixture, said as the route would say a fault.
		return exec.Response{Status: http.StatusInternalServerError,
			Body: []byte(`{"error":"internal","message":"The fixture does not encode."}`)}
	}
	return exec.Response{Status: http.StatusOK, Header: http.Header{}, Body: raw}
}

// FilterPage is the task list's page context, accepting the filter the page
// change in [ProposalArgs] applies and the screen read every page offers.
func FilterPage() *wire.PageContext {
	return &wire.PageContext{Screen: "worklet-tasks", Title: "Worklet › Tasks",
		Params: map[string]string{}, Query: map[string]string{},
		Resources:      []wire.Resource{{Kind: wire.ResourceProject, ID: "ENG"}},
		SourceRevision: "url:3f9c1a0e", Accepts: []string{"work.filter.apply", catalog.ReadScreen},
		ActionArgs: map[string]*wire.ActionArgs{"work.filter.apply": StatusFilterArgs(),
			catalog.ReadScreen: {Type: wire.ArgTypes{wire.ArgObject}, AdditionalProperties: new(false)}},
		ActionRevisions: map[string]string{catalog.ReadScreen: "screen"}}
}

// StatusFilterArgs are the arguments a task list's filter takes, as the
// screen declares them: a status, by one of its values, or null to clear it.
func StatusFilterArgs() *wire.ActionArgs {
	closed := false
	return &wire.ActionArgs{Type: wire.ArgTypes{wire.ArgObject}, AdditionalProperties: &closed,
		Properties: map[string]*wire.ActionArgs{"status": {
			Type: wire.ArgTypes{wire.ArgString, wire.ArgNull}, Description: "Status",
			Enum: []string{"todo", "in_progress", "in_review", "done", "blocked"}}}}
}
