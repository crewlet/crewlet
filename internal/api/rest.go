package api

import (
	"errors"
	"net/http"
	"net/url"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/api/stream"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/plainjson"
	"github.com/crewlet/crewlet/internal/tools/toolargs"
)

// The named read routes — the public REST API.
//
// EVERY ONE OF THEM IS AN ADAPTER, never a second implementation. A named
// route resolves its path values, hands them to the SAME registry entry the
// socket's query channel reaches, and renders the same answer; the four that
// are not registry questions read the SAME functions that build the socket's
// handshake snapshot. Two implementations of one question drift apart, and the
// registry keeps a route from forgetting the grant check. The paths are those
// of docs/reference/api-endpoints.md.

// namedRoutes maps a path to the registry question behind it.
//
// The path values a route captures are named too, because that is the whole
// difference between /agents/{id} and asking `agent` with an id: the route
// carries it in the URL and the query channel carries it in a JSON object,
// and both have to arrive at the answer as the same parameter.
var namedRoutes = []struct {
	method  string
	pattern string
	what    string

	// path maps a route wildcard to the parameter it supplies.
	path map[string]string

	// body is a route whose parameters come as one JSON object in its body, for a question that
	// takes something no URL may hold. It is a POST that changes nothing.
	body bool
}{
	// What a seat's HARNESS keeps between turns: the files and their
	// entries, then one file's text by `?path=`, since a path holds slashes
	// no segment may.
	{method: "GET", pattern: "/agents/{id}/memory/harness", what: "seat_harness_memory", path: map[string]string{"id": "id"}},
	{method: "GET", pattern: "/agents/{id}/memory/harness/{harness}/file", what: "seat_harness_file",
		path: map[string]string{"id": "id", "harness": "harness"}},
	// One seat's EXECUTOR SESSIONS, under /agents/{id}/ beside its harness
	// memory, because they are the same kind of fact — what this seat has
	// said and remembered — rather than a company-wide listing: what its
	// harness wrote on each turn, kept when the turn's run ended, and one
	// turn's transcript under the listing that names it, and its plans
	// under that.
	{method: "GET", pattern: "/agents/{id}/sessions", what: "executor_sessions", path: map[string]string{"id": "handle"}},
	{method: "GET", pattern: "/agents/{id}/sessions/{turn_id}", what: "executor_session",
		path: map[string]string{"id": "handle", "turn_id": "turn_id"}},
	{method: "GET", pattern: "/agents/{id}/sessions/{turn_id}/plans", what: "executor_session_plans",
		path: map[string]string{"id": "handle", "turn_id": "turn_id"}},
	{method: "GET", pattern: "/agents/{id}", what: "agent", path: map[string]string{"id": "id"}},
	// The literal segment beats the wildcard, so /events/trace/{id} is not
	// read as an event whose id is "trace" — net/http resolves the more
	// specific pattern rather than the first registered.
	{method: "GET", pattern: "/events/trace/{trace_id}", what: "trace", path: map[string]string{"trace_id": "trace_id"}},
	// THE LOG'S OWN TIME AXIS, beside the listing rather than a parameter
	// of it: the two answers have different shapes, and one route returning
	// either would make every caller branch on what came back. The literal
	// segment beats the wildcard below, so this is not read as an event
	// whose id is "series".
	{method: "GET", pattern: "/events/series", what: "event_series"},
	{method: "GET", pattern: "/events/{id}", what: "event", path: map[string]string{"id": "id"}},
	{method: "GET", pattern: "/events", what: "events"},
	// THE LIST OF TURNS. Not under /events/: a turn is not an event, and
	// filing it there would put the unit of work under the log that
	// records it.
	{method: "GET", pattern: "/turns", what: "turns"},
	{method: "GET", pattern: "/tokens/breakdown", what: "tokens"},
	// THE SAME SPEND WITH A TIME AXIS. Beside the breakdown rather than a
	// parameter of it: the two answers have different shapes, and one route
	// returning either would make every caller branch on what came back.
	{method: "GET", pattern: "/tokens/series", what: "token_series"},
	{method: "GET", pattern: "/tokens/turn-outcomes", what: "turn_outcomes"},
	// EVERY SEAT'S TURNS over company days. A literal segment under
	// /agents, which the stream service serves exactly and nothing deeper.
	{method: "GET", pattern: "/agents/activity", what: "seat_activity"},
	{method: "GET", pattern: "/schedules", what: "schedules"},
	// ONE SCHEDULE'S OWN HISTORY. Three path segments because a schedule's
	// identity is all three — two units may each declare a "standup", and a
	// role and a unit may both — so a name alone would merge two teams'
	// histories into one list.
	{method: "GET", pattern: "/schedules/{scope_type}/{scope_id}/{name}/runs", what: "schedule_runs", path: map[string]string{"scope_type": "scope_type", "scope_id": "scope_id", "name": "name"}},
	{method: "GET", pattern: "/fleet", what: "fleet"},
	// THE BROKER'S MEMBERSHIP, beside the fleet view rather than inside it:
	// it asks a member for the metadata group, which the lease table the
	// fleet view is read from cannot say.
	{method: "GET", pattern: "/fleet/broker", what: "fleet_broker"},
	// WHAT IT TAKES FOR THREE NODES TO KEEP THE COMPANY'S DATA in place of one: looked at on all three, and nothing changed.
	{method: "GET", pattern: "/fleet/growth", what: "fleet_growth"},
	// WHAT EACH NODE'S MACHINE DID, a node that is gone included: which have a
	// history, and one's, as `window=` that ends at `until=`.
	{method: "GET", pattern: "/fleet/history", what: "machine_histories"},
	{method: "GET", pattern: "/fleet/history/{node}", what: "machine_history", path: map[string]string{"node": "node"}},
	// WHAT ONE NODE LOGGED, from `since=` until `until=`, by that node's own copy.
	{method: "GET", pattern: nodeLogPath, what: "node_log", path: map[string]string{"node": "node"}},
	// AND WHAT RUNS ON ITS MACHINE, watched for a moment.
	{method: "GET", pattern: nodeProgramsPath, what: "node_programs", path: map[string]string{"node": "node"}},
	// AND WHAT ITS ENGINE IS BUSY WITH, likewise.
	{method: "GET", pattern: nodeProfilePath, what: "node_profile", path: map[string]string{"node": "node"}},
	// WHAT THE COMPANY REPORTED AND WHAT A REPORT WOULD SAY. The write is the
	// setting's own, `diagnostics.issue_reports.enabled` under /config.
	{method: "GET", pattern: "/diagnostics/issue-reports", what: "issue_reports"},
	// WHETHER THE COMPANY'S AGENTS HAVE EMAIL, why not, and how each mail server
	// stands. The switch is `email.enabled` under /config, and the stop is
	// `/email/stop` (internal/api/emailapi).
	{method: "GET", pattern: "/email/status", what: "email_status"},
	// WHAT AN AGENT GOT AND SENT BY EMAIL, and one email as plain text. A list of one address's
	// is asked in a body, as every list can be: an address stands in no URL. The original and
	// the erase are internal/api/emailapi's own routes.
	{method: "GET", pattern: "/email/messages", what: "email_messages"},
	{method: "POST", pattern: "/email/messages/search", what: "email_messages", body: true},
	{method: "GET", pattern: "/email/messages/{id}", what: "email_message", path: map[string]string{"id": "id"}},
	// WHAT THE NODES LOGGED AT ERROR in the last hour, by name.
	{method: "GET", pattern: "/diagnostics/errors", what: "engine_errors"},
	// WHAT CHANGED in a window: the configuration, what each node runs on, its starts.
	{method: "GET", pattern: "/diagnostics/changes", what: "changes"},
	// THE OPERATING INSIGHTS: the consent, the catalogue and every record kept;
	// the consent is the setting's own, `diagnostics.insights` under /config.
	{method: "GET", pattern: "/diagnostics/insights", what: "diagnostics_insights"},
	// THE ADVISOR'S FINDINGS as its duty keeps them (ADR-0164): a page of
	// them, one with its history and earlier episodes, the steps one rests on
	// (ADR-2996), the latest run, and the platform notices its blocking findings
	// and the alarms raise.
	{method: "GET", pattern: "/advisor/findings", what: "advisor_findings"},
	{method: "GET", pattern: "/advisor/findings/{id}", what: "advisor_finding", path: map[string]string{"id": "id"}},
	{method: "GET", pattern: "/advisor/findings/{id}/steps", what: "advisor_finding_steps", path: map[string]string{"id": "id"}},
	{method: "GET", pattern: "/advisor/runs/latest", what: "advisor_run"},
	{method: "GET", pattern: "/advisor/reports", what: "advisor_reports"},
	{method: "GET", pattern: "/advisor/reports/{week}", what: "advisor_report", path: map[string]string{"week": "week"}},
	{method: "GET", pattern: "/advisor/snapshot", what: "advisor_snapshot"},
	{method: "GET", pattern: "/advisor/capacity", what: "advisor_capacity"},
	{method: "GET", pattern: "/advisor/notices", what: "advisor_notices"},
	// WHAT WHATEVER RUNS THE ENGINE TELLS EVERY MEMBER, set through the
	// operate grant on the limits record: not the advisor's, read off a
	// condition an administrator fixes.
	{method: "GET", pattern: "/operator-notices", what: "operator_notices"},
	// THE CHANGE AN ACCESS REQUEST WOULD MAKE, `seat=` and `access=`.
	{method: "GET", pattern: "/advisor/access", what: "advisor_access"},
	{method: "GET", pattern: "/advisor/review", what: "go_live_review"},
	// WHAT DELEGATES DECIDED, the rules and limits they decide under, the
	// day's digest and the week's spot-checks (ADR-0125).
	{method: "GET", pattern: "/delegated-decisions", what: "delegated_decisions"},
	// WHAT A RULE CAN NAME FROM THE COMPANY'S CODE HOSTS: its repositories, one's
	// branches (`repo=`) and the checks on a branch's newest commit (`branch=`).
	{method: "GET", pattern: "/delegated-decisions/repositories", what: "delegated_repositories"},
	{method: "GET", pattern: "/delegated-decisions/branches", what: "delegated_branches"},
	{method: "GET", pattern: "/delegated-decisions/checks", what: "delegated_checks"},
	// WHAT AGENTS ASKED FOR AT A MODULE'S APP, every step of a
	// call that was not a read, off the access log (ADR-0171).
	{method: "GET", pattern: "/growth/changes", what: "growth_changes"},
	{method: "GET", pattern: "/executors", what: "executors"},
	// ONE RUNNING RUN'S LIVE OUTPUT, with the job as `launch_id=`: a run is
	// one execution of a turn and may launch more than one job.
	{method: "GET", pattern: "/executors/{turn_id}/tail", what: "executor_tail", path: map[string]string{"turn_id": "turn_id"}},
	// AND THE STATE ITS BROWSER IS IN, with the job as `launch_id=`.
	{method: "GET", pattern: "/executors/{turn_id}/browser", what: "executor_browser", path: map[string]string{"turn_id": "turn_id"}},
	{method: "GET", pattern: "/budgets", what: "budgets"},
	{method: "GET", pattern: "/integrations", what: "integrations"},
	// WHERE THE COMPANY'S APPS LIVE IN A BROWSER, everybody's where
	// `/integrations` is an administrator's: a kind and a base address per app.
	{method: "GET", pattern: "/link-hosts", what: "link_hosts"},
	// WHAT EACH MCP SERVER DID ON EACH NODE. Not under /config/mcp-servers,
	// which is the configuration's own collection — this is what the fleet
	// did with it, from the heartbeats.
	{method: "GET", pattern: "/mcp-servers", what: "mcp_servers_status"},
	// WHAT EACH MODEL IS DOING, and what Settings › Models & Fleets offers: the
	// runners a model can be placed on, the models a step suggests, and one
	// device sign-in while its record lingers. The writes beside them are
	// llmapi's own routes under /llm/providers/.
	{method: "GET", pattern: "/llm/entries", what: "llm_entries"},
	// WHICH FLEET MEMBER TAKES WHOSE WORK; the fleets themselves are written
	// under /config/llm-fleets.
	{method: "GET", pattern: "/llm/fleets", what: "llm_fleets"},
	{method: "GET", pattern: "/llm/runners", what: "llm_runners"},
	{method: "GET", pattern: "/llm/models", what: "llm_models"},
	{method: "GET", pattern: "/llm/device-sign-ins/{id}", what: "llm_device_sign_in", path: map[string]string{"id": "id"}},
	// AND ONE MODEL'S LATEST CHECK, which `POST` on the same path starts.
	{method: "GET", pattern: "/llm/providers/{key}/check", what: "llm_check", path: map[string]string{"key": "key"}},
	// WHAT THE FLEET HAS BACKED UP, and every backup a person asked for.
	// Plural beside `POST /backup`, which TAKES one: the read is a
	// collection and the write is one act, and neither is the other's
	// method on one path.
	{method: "GET", pattern: "/backups", what: "backups"},
	// The NATIVE backends. The literal segments beat the wildcards, as
	// above, so /worklet/counters is not read as an item whose key is
	// "counters" — net/http resolves the more specific pattern rather
	// than the first registered.
	{method: "GET", pattern: "/worklet/retention", what: "retention"},
	{method: "GET", pattern: "/worklet/projects/{key}", what: "work_project", path: map[string]string{"key": "key"}},
	{method: "GET", pattern: "/worklet/projects", what: "work_projects"},
	{method: "GET", pattern: "/worklet/workload", what: "work_workload"},
	// THE LANDING SCREEN'S SERIES AND WHAT WAITS ON THE CALLER, both
	// literal segments above /worklet/{id} for the reason given there.
	{method: "GET", pattern: "/worklet/flow", what: "work_flow"},
	{method: "GET", pattern: "/worklet/decisions", what: "decisions"},
	{method: "GET", pattern: "/research/page", what: "research_page"},
	{method: "GET", pattern: "/research/search", what: "research_search"},
	{method: "GET", pattern: "/worklet/decisions/answered", what: "answered_decisions"},
	{method: "GET", pattern: "/worklet/activity", what: "work_activity"},
	{method: "GET", pattern: "/worklet/my-work", what: "work_my_work"},
	{method: "GET", pattern: "/worklet/inbox", what: "work_inbox"},
	// AND THE COMPOSED INBOX, every native domain's notices in one list —
	// no domain's path, since it is no domain's (queries' composedInbox).
	{method: "GET", pattern: "/inbox", what: "inbox"},
	// A TASK'S THREAD, deeper than the detail's own page, with the task as
	// `item=`. A literal segment rather than /worklet/{id}/comments, which
	// net/http refuses beside /worklet/projects/{key}: neither is more specific
	// for "/worklet/projects/comments", so the mux would not start.
	{method: "GET", pattern: "/worklet/comments", what: "work_comments"},
	// A TASK'S TURNS, beside its thread and for the same reason: a literal
	// segment with `id=` rather than /worklet/{id}/turns.
	{method: "GET", pattern: "/worklet/turns", what: "work_item_turns"},
	// SEARCH AND ROUTING, both above /worklet/{id} for the reason the comment
	// there gives: a literal segment beats the wildcard, so neither is read
	// as a task whose key is "search" or "routing".
	{method: "GET", pattern: "/worklet/search", what: "work_search"},
	{method: "GET", pattern: "/worklet/routing/{record_id}", what: "work_routing", path: map[string]string{"record_id": "record_id"}},
	{method: "GET", pattern: "/worklet/views", what: "work_views"},
	// A PROJECT'S FILES. The listing is a question like every other here;
	// one file's BYTES are not, and stream from the human write surface's
	// own route beside it (internal/api/workapi's files.go), which the
	// literal segment keeps apart from /worklet/{id}.
	{method: "GET", pattern: "/worklet/files", what: "work_files"},
	{method: "GET", pattern: "/worklet/views/saved", what: "work_saved_views"},
	{method: "GET", pattern: "/worklet/catalogue", what: "work_catalogue"},
	{method: "GET", pattern: "/worklet/people/{handle}", what: "work_person", path: map[string]string{"handle": "handle"}},
	{method: "GET", pattern: "/worklet/{id}", what: "work_item", path: map[string]string{"id": "id"}},
	{method: "GET", pattern: "/worklet", what: "work_items"},
	// The page ACTIVITY and one REVISION's body. Both above /doclet/pages/{id},
	// for the reason the work routes give: a literal segment beats the
	// wildcard, so neither is read as a page whose id is "activity".
	{method: "GET", pattern: "/doclet/pages/activity", what: "page_activity"},
	{method: "GET", pattern: "/doclet/pages/{id}/revisions/{version}", what: "page_revision", path: map[string]string{"id": "page", "version": "version"}},
	{method: "GET", pattern: "/doclet/pages/{id}", what: "page", path: map[string]string{"id": "id"}},
	{method: "GET", pattern: "/doclet/pages", what: "pages"},
	{method: "GET", pattern: "/containers", what: "containers"},
	// WHAT THE COMPANY DID, merged across Worklet, Doclet and the schedules,
	// and not under /worklet/, since two of its three sources are not
	// Worklet's.
	{method: "GET", pattern: "/feed", what: "company_feed"},
	// THE COMPANY'S OWN CHAT. Reads only — a write is not a question and
	// the registry answers questions: every ordinary chat write is a tool
	// the dashboard calls through /operator/act (ADR-0024), and the three
	// that destroy or set a room's horizon are the human write surface's
	// (internal/api/workapi/chat.go).
	//
	// The path values are named `channel_id` and `root_id`, which are the
	// names the QUESTIONS take — and those are the domain's own, because
	// [chatlet.Reader]'s refusals name the field they refused and those
	// sentences reach the caller unchanged. A shorter spelling here would
	// send somebody looking for a key this surface does not accept.
	{method: "GET", pattern: "/chatlet/channels", what: "chat_channels"},
	// THE LITERAL SEGMENTS BEAT THE WILDCARD, as they do under /worklet/ and
	// /doclet/pages/: /chatlet/channels/{channel_id}/messages is not read as a room
	// whose id is "messages", and net/http resolves the more specific
	// pattern rather than the first registered.
	{method: "GET", pattern: "/chatlet/channels/{channel_id}/messages", what: "chat_messages",
		path: map[string]string{"channel_id": "channel_id"}},
	// ONE THREAD, addressed by the message it hangs off. A thread here is
	// one level deep by construction, so this is a range in one room
	// rather than a walk — and it is a route of its own rather than a
	// filter on the transcript because the two answers have different
	// shapes: this one carries the root and who has spoken in it.
	{method: "GET", pattern: "/chatlet/channels/{channel_id}/threads/{root_id}", what: "chat_thread",
		path: map[string]string{"channel_id": "channel_id", "root_id": "root_id"}},
	{method: "GET", pattern: "/chatlet/channels/{channel_id}", what: "chat_channel",
		path: map[string]string{"channel_id": "channel_id"}},
	// WHAT NAMED ME. About the caller, so not under /chatlet/channels/, and
	// resolved to a seat by the server: a caller may never name one.
	//
	// THERE IS NO `GET /chatlet/read`: where somebody has read to rides the
	// rail, whose every room carries this viewer's unread count and mute. The
	// WRITE half is the `mark_chat_read` tool, called through /operator/act.
	//
	// THE READER'S OWN VIEWS (Activity, followed threads, saved, sent) are about
	// the caller; a room's links and one of its messages are under the room.
	{method: "GET", pattern: "/chatlet/activity", what: "chat_activity"},
	{method: "GET", pattern: "/chatlet/threads", what: "chat_threads"},
	{method: "GET", pattern: "/chatlet/saved", what: "chat_saved"},
	{method: "GET", pattern: "/chatlet/sent", what: "chat_sent"},
	{method: "GET", pattern: "/chatlet/channels/{channel_id}/links", what: "chat_links",
		path: map[string]string{"channel_id": "channel_id"}},
	// WHOM A DRAFT WOULD REACH, before it is sent: the post's own decision
	// run dry, with the words in `body` and a reply's thread in `reply_to`.
	{method: "GET", pattern: "/chatlet/channels/{channel_id}/reach", what: "chat_reach",
		path: map[string]string{"channel_id": "channel_id"}},
	{method: "GET", pattern: "/chatlet/channels/{channel_id}/messages/{message_id}",
		what: "chat_message",
		path: map[string]string{"channel_id": "channel_id", "message_id": "message_id"}},
	// RANKED, over every room the caller may read. Its own route beside
	// the transcript for the reason the board's search is one beside the
	// board: a transcript is a position in one room and keeps that room's
	// order, while a search ranks a corpus, so its answer IS the order.
	{method: "GET", pattern: "/chatlet/search", what: "chat_search"},
	// THE NAME OF EVERY ROOM THE CALLER MAY READ, joined or not: what prose
	// names a room by, which a reader cannot tell from a colour or an
	// issue's number without knowing the rooms.
	{method: "GET", pattern: "/chatlet/room-names", what: "chat_room_names"},
	// EVERY ROOM THE CALLER MAY BROWSE, with what a person chooses one by:
	// its member count, whether they are in it and when it was last active.
	{method: "GET", pattern: "/chatlet/rooms", what: "chat_rooms"},
	// WHO IS ASKING. Not under /worklet/: the answer is the caller's own
	// identity rather than anything the tracker holds, and a node with no
	// Worklet still has a viewer.
	{method: "GET", pattern: "/viewer", what: "viewer"},
	// THE CALLER'S OWN HOME BOARD, beside the viewer for its reason. The
	// WRITE half is the `save_home_board` tool, called through /operator/act.
	{method: "GET", pattern: "/home/board", what: "home_board"},
	// THE CALLER'S ASK CREWLET INSTRUCTIONS and the company's. Not under
	// /assistant/, which no grant reaches: Ask Crewlet reads them before it
	// proposes a change (`save_assistant_instructions`, through /operator/act).
	{method: "GET", pattern: "/ask/instructions", what: "assistant_instructions"},
	// THE ARTIFACTS. The literals `/artifacts/usage` and `/artifacts/trail`
	// beat the `{id}` wildcard, so neither is read as an artifact of that id; every other
	// read names the artifact, and a version by its number. The writes, the
	// downloads and the source are the artifacts surface's own routes
	// (internal/api/artifactsapi), mounted beside these.
	{method: "GET", pattern: "/artifacts", what: "artifacts"},
	{method: "GET", pattern: "/artifacts/usage", what: "artifact_usage"},
	{method: "GET", pattern: "/artifacts/trail", what: "artifact_trail"},
	{method: "GET", pattern: "/artifacts/{id}", what: "artifact", path: map[string]string{"id": "id"}},
	{method: "GET", pattern: "/artifacts/{id}/versions", what: "artifact_versions", path: map[string]string{"id": "id"}},
	{method: "GET", pattern: "/artifacts/{id}/versions/{n}", what: "artifact_version", path: map[string]string{"id": "id", "n": "n"}},
	{method: "GET", pattern: "/artifacts/{id}/history", what: "artifact_history", path: map[string]string{"id": "id"}},
	{method: "GET", pattern: "/artifacts/{id}/assets", what: "artifact_assets", path: map[string]string{"id": "id"}},
	{method: "GET", pattern: "/artifacts/{id}/seen-by", what: "artifact_seen_by", path: map[string]string{"id": "id"}},
	{method: "GET", pattern: "/artifacts/{id}/access", what: "artifact_access", path: map[string]string{"id": "id"}},
	{method: "GET", pattern: "/artifacts/{id}/comments", what: "artifact_comments", path: map[string]string{"id": "id"}},
	// THE FOLDER TREE, under a root of its own: `/artifacts/folders` would
	// meet `/artifacts/{id}/pin`'s wildcard at `/artifacts/folders/pin`,
	// which the mux refuses to register.
	{method: "GET", pattern: "/artifact-folders", what: "artifact_folders"},
	// AN ARTIFACT'S DATA. The literal segments beat the collection
	// wildcard, so none is read as a collection of that name: each is a
	// name the datastore reserves (internal/artifactdata). The company's
	// datastore usage sits under /artifacts/data, a literal no artifact id
	// can be.
	{method: "GET", pattern: "/artifacts/data/usage", what: "artifact_data_usage"},
	{method: "GET", pattern: "/artifacts/{id}/data/schema", what: "artifact_data_schema", path: map[string]string{"id": "id"}},
	{method: "GET", pattern: "/artifacts/{id}/data/history", what: "artifact_data_history", path: map[string]string{"id": "id"}},
	{method: "GET", pattern: "/artifacts/{id}/data/state", what: "artifact_data_state", path: map[string]string{"id": "id"}},
	{method: "GET", pattern: "/artifacts/{id}/data/{collection}/query", what: "artifact_data_query", path: map[string]string{"id": "id", "collection": "collection"}},
	{method: "GET", pattern: "/artifacts/{id}/data/{collection}/{doc}", what: "artifact_data_doc", path: map[string]string{"id": "id", "collection": "collection", "doc": "doc"}},
	{method: "GET", pattern: "/artifacts/{id}/data/{collection}", what: "artifact_data", path: map[string]string{"id": "id", "collection": "collection"}},
	// GITLET'S ROWS: the repositories, one repository in detail, and
	// one repository's push history, each decided per repository by the grant
	// the serving node derives (gitlet.GrantOf, ADR-0088) — and who read a
	// unit's repository, an admin's, decided by its own verb. ON THESE PATHS
	// ALONE: they were Gitlet's own routes, mounted beside git
	// (code.go), and a question answered there too would be the second
	// implementation this table exists to prevent. The verify and its read
	// stay there: they are operations on THIS node's copy, not questions.
	// THE ATLAS (ADR-0126): the literal segments beside the wildcard, which
	// net/http resolves as the more specific patterns, so /atlas/map is never
	// read as an entry whose id is "map".
	{method: "GET", pattern: "/atlas", what: "atlas_entries"},
	{method: "GET", pattern: "/atlas/map", what: "atlas_map"},
	{method: "GET", pattern: "/atlas/facets", what: "atlas_facets"},
	{method: "GET", pattern: "/atlas/log", what: "atlas_log"},
	{method: "GET", pattern: "/atlas/activity", what: "atlas_activity"},
	{method: "GET", pattern: "/atlas/review", what: "atlas_review"},
	{method: "GET", pattern: "/atlas/sources", what: "atlas_sources"},
	{method: "GET", pattern: "/atlas/work", what: "atlas_work"},
	{method: "GET", pattern: "/atlas/named", what: "atlas_named"},
	{method: "GET", pattern: "/atlas/{id}", what: "atlas_entry", path: map[string]string{"id": "id"}},
	{method: "GET", pattern: "/atlas/{id}/trace", what: "atlas_trace", path: map[string]string{"id": "id"}},
	{method: "GET", pattern: "/atlas/{id}/log", what: "atlas_log", path: map[string]string{"id": "id"}},
	{method: "GET", pattern: "/atlas/{id}/work", what: "atlas_entry_work", path: map[string]string{"id": "id"}},
	{method: "GET", pattern: "/gitlet/repos", what: "code_repos"},
	{method: "GET", pattern: "/gitlet/repos/{name}", what: "code_repo", path: map[string]string{"name": "name"}},
	{method: "GET", pattern: "/gitlet/repos/{name}/pushes", what: "code_pushes", path: map[string]string{"name": "name"}},
	{method: "GET", pattern: "/gitlet/repos/{name}/readers", what: "code_repo_readers", path: map[string]string{"name": "name"}},
	// AND A CHANGE'S ROWS AND ITS ROUTING: the changes, one change a part at
	// a time, whom its records reached, and one reviewer's reviews — each
	// decided per repository as the rows are, a change named on its
	// repository's path by its number.
	{method: "GET", pattern: "/gitlet/changes", what: "code_changes"},
	{method: "GET", pattern: "/gitlet/repos/{name}/changes/{n}", what: "code_change", path: map[string]string{"name": "name", "n": "change"}},
	{method: "GET", pattern: "/gitlet/repos/{name}/changes/{n}/routing", what: "code_change_routing", path: map[string]string{"name": "name", "n": "change"}},
	{method: "GET", pattern: "/gitlet/reviews", what: "code_reviews"},
	// AND A REPOSITORY'S CONTENT: its refs, a directory, a file found by its
	// name, a file, a path's history, a file's blame, the last commit of each
	// entry of a directory, a diff, many tips at once, its tags by their date,
	// a comparison with its merge preview and one commit with the changes it
	// belongs to: each read by object id of the repository's home Gitlet node,
	// and decided per repository as the rows are.
	{method: "GET", pattern: "/gitlet/repos/{name}/refs", what: "code_refs", path: map[string]string{"name": "name"}},
	{method: "GET", pattern: "/gitlet/repos/{name}/tree", what: "code_tree", path: map[string]string{"name": "name"}},
	{method: "GET", pattern: "/gitlet/repos/{name}/find", what: "code_find", path: map[string]string{"name": "name"}},
	{method: "GET", pattern: "/gitlet/repos/{name}/blob", what: "code_blob", path: map[string]string{"name": "name"}},
	{method: "GET", pattern: "/gitlet/repos/{name}/log", what: "code_log", path: map[string]string{"name": "name"}},
	{method: "GET", pattern: "/gitlet/repos/{name}/blame", what: "code_blame", path: map[string]string{"name": "name"}},
	{method: "GET", pattern: "/gitlet/repos/{name}/tree-commits", what: "code_tree_commits", path: map[string]string{"name": "name"}},
	{method: "GET", pattern: "/gitlet/repos/{name}/diff", what: "code_diff", path: map[string]string{"name": "name"}},
	{method: "GET", pattern: "/gitlet/repos/{name}/tips", what: "code_tips", path: map[string]string{"name": "name"}},
	{method: "GET", pattern: "/gitlet/repos/{name}/tags", what: "code_tags", path: map[string]string{"name": "name"}},
	{method: "GET", pattern: "/gitlet/repos/{name}/compare", what: "code_compare", path: map[string]string{"name": "name"}},
	{method: "GET", pattern: "/gitlet/repos/{name}/commits/{sha}", what: "code_commit", path: map[string]string{"name": "name", "sha": "sha"}},
	// AND ITS MERGE QUEUES AND ITS CHECKS: the live queues, the attempts of
	// checks (a repository's, a change's, a commit's or every repository's
	// in a window), one attempt whole on its repository's path, a page of
	// the log a failed run kept, and the marks a history page's commits
	// carry: their checks and the changes they landed with, each decided per
	// repository as the rows are. The branch an attempt was checked for rides
	// the query as `target`: a ref's slashes are no path segment's.
	{method: "GET", pattern: "/gitlet/queue", what: "code_queue"},
	{method: "GET", pattern: "/gitlet/checks", what: "code_checks"},
	{method: "GET", pattern: "/gitlet/repos/{name}/checks/{oid}/{check}/{attempt}", what: "code_check", path: map[string]string{"name": "name", "oid": "oid", "check": "check", "attempt": "attempt"}},
	{method: "GET", pattern: "/gitlet/repos/{name}/checks/{oid}/{check}/{attempt}/log", what: "code_check_log", path: map[string]string{"name": "name", "oid": "oid", "check": "check", "attempt": "attempt"}},
	{method: "GET", pattern: "/gitlet/repos/{name}/commit-marks", what: "code_commit_marks", path: map[string]string{"name": "name"}},
	// AND GITLET'S SECTION COUNTS: a scope's changes by state, every readable repository's or `?repo=`'s.
	{method: "GET", pattern: "/gitlet/counts", what: "code_counts"},
	// AND A SEARCH OF THEIR LINES, across every repository the caller may
	// read or the ones its repo: filters name, each decided per repository
	// by the Gitlet node that answers it.
	{method: "GET", pattern: "/gitlet/search", what: "code_search"},
}

// mountReads registers the named read routes.
func (a *App) mountReads(mux httpjson.Router) {
	for _, route := range namedRoutes {
		mux.Handle(route.method+" "+route.pattern, a.serveNamed(route.what, route.path, route.body))
	}
	// The four served from the stream service rather than the registry.
	// They are the CONFIG-DERIVED surfaces plus the whole bundle, and the
	// socket builds them from these same functions for its handshake —
	// so a browser that cannot upgrade sees what one that could sees.
	//
	// EACH ONE IS DECIDED BY ITS PUSH KIND'S NEED AND SHAPED AS ITS PUSH
	// IS, from the same tables the socket reads (stream's
	// [stream.Audience]), so a fact is not reachable over REST by a caller
	// the socket would withhold it from: all four are the overview and
	// everybody's, and a seat's live call reaches a reader the seat's
	// trail is not open to as its status alone, exactly as the push hands
	// it to them.
	for _, route := range a.overviewRoutes() {
		mux.Handle(route.pattern, a.serveFrom(route.kind, route.build, route.narrow))
	}
}

// asksInABody reports whether a request is a named read whose parameters come in its body.
func asksInABody(method, path string) bool {
	for _, route := range namedRoutes {
		if route.body && route.method == method && route.pattern == path {
			return true
		}
	}
	return false
}

// overviewRoute is one of the reads served from the stream service.
type overviewRoute struct {
	pattern string
	kind    stream.Kind
	build   func(stream.Audience) any
	// narrow, where a read takes a query, is its answer as the query asks for
	// it: the answer already shaped for its reader, so it only takes away.
	narrow func(q url.Values, answer any) any
}

// overviewRoutes are the four reads served from the stream service rather than
// the registry, in mount order.
func (a *App) overviewRoutes() []overviewRoute {
	return []overviewRoute{
		{pattern: "GET /agents", kind: stream.KindAgents,
			build: func(stream.Audience) any { return a.stream.Roster() }},
		{pattern: "GET /org", kind: stream.KindOrg,
			build: func(stream.Audience) any { return a.stream.Org() }, narrow: directoryOf},
		{pattern: "GET /tools", kind: stream.KindTools,
			build: func(stream.Audience) any { return a.stream.Tools() }},
		{pattern: "GET /stream/snapshot", kind: stream.KindSnapshot,
			build: func(audience stream.Audience) any { return a.stream.Snapshot(audience) }},
	}
}

// maxQuestionBody bounds a question's parameters in a body: a handful of short words and an
// address, every sign of them escaped.
const maxQuestionBody = 8 << 10

// serveNamed answers one registry question from a named route, its parameters off the URL or,
// with body, off the request's body alone.
func (a *App) serveNamed(what string, path map[string]string, body bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		params := queries.FromQuery(r.URL.Query())
		if body {
			// NEVER PASSED OVER: whoever narrows a question there gets the answer to a wider one.
			if r.URL.RawQuery != "" {
				httpjson.FailWith(w, http.StatusBadRequest, httpjson.CodeBadParams, map[string]string{
					"detail": "this question is asked in the body alone: send every parameter there, and none in the URL"})
				return
			}
			raw, err := httpjson.ReadBody(w, r, maxQuestionBody)
			if err != nil {
				httpjson.Refuse(w, err)
				return
			}
			args, err := toolargs.Decode(raw)
			if err != nil {
				httpjson.FailWith(w, http.StatusBadRequest, httpjson.CodeInvalidBody, map[string]string{
					"detail": plainjson.Unreadable("the body", err) + ". Send the question's parameters as one JSON object"})
				return
			}
			params = queries.FromMap(args)
		}
		for wildcard, param := range path {
			if value := r.PathValue(wildcard); value != "" {
				params = params.With(param, value)
			}
		}
		a.answerHTTP(w, r, what, params)
	}
}

// serveFrom renders a value the stream service already knows how to build,
// for a caller whose audience receives a push of kind, in the shape that push
// hands them.
//
// No registry entry: these are sections of the handshake snapshot, built by
// the functions the socket uses. They are decided by the table that decides the
// socket's pushes ([stream.Audience]) over the audience the socket would open
// with ([stream.Service.AudienceFor]), and shaped for it ([stream.ShapeFor]),
// so the bundle carries only what that caller may read.
//
// A PRINCIPAL ACTING THROUGH THE ASSISTANT reads them as its person does
// (ADR-0052's parity), shaped for the same audience, with no credential.
func (a *App) serveFrom(kind stream.Kind, build func(stream.Audience) any,
	narrow func(url.Values, any) any) http.HandlerFunc {

	return func(w http.ResponseWriter, r *http.Request) {
		principal, ok := auth.Caller(w, r)
		if !ok {
			return
		}
		out, err := a.overview(r.Context(), principal, kind, build)
		var refusal *queries.Refusal
		if errors.As(err, &refusal) {
			// THE ENVELOPE every refusal on authority is answered in,
			// rather than a sentence naming the permission: a client
			// reading `grants` off a refused question reads it off this
			// too, worded by the table's one mapping.
			authz.EnvelopeRefusal(w, r, authz.Policy{}, refusal.Decision)
			return
		}
		if narrow != nil {
			out = narrow(r.URL.Query(), out)
		}
		writeJSON(w, http.StatusOK, out)
	}
}

// answerHTTP runs a question and renders it, sharing serveQuery's error
// mapping so a named route and the generic form cannot answer one failure two
// ways.
func (a *App) answerHTTP(w http.ResponseWriter, r *http.Request, what string, params queries.Params) {
	// THE PRINCIPAL TRAVELS IN THE CONTEXT and nothing is passed beside
	// it: the registry reads [iam.From] for the grant and every personal
	// question reads it for the caller, so there is no second, converted
	// identity for the two to disagree about.
	data, err := a.queries.AnswerWith(r.Context(), what, params)
	if err != nil {
		writeQueryError(w, r, what, err)
		return
	}
	writeAnswer(w, r, data)
}

// writeAnswer renders a question's answer, shared by every named route and the
// generic form (see [writeQueryError]): as JSON, and for an answer that is a
// function of the object ids its question named ([queries.Immutable]), asked by
// a request that names who it is for, with the entity tag and caching that say
// it never changes, `304` to a holder ([httpjson.Immutable]). The socket sends
// JSON alone: [queries.Immutable] encodes as what it wraps.
//
// A REQUEST THAT NAMES NOBODY IS KEPT BY NO CACHE. A browser keys a kept answer
// on what `Vary` names (the bearer, the dashboard's reader), so a session-cookie
// tab would keep one copy for whoever signs in next, and a read of the
// company's code differs per person (ADR-0110). Such a request gets the value
// itself, `no-store`.
func writeAnswer(w http.ResponseWriter, r *http.Request, data any) {
	if answer, ok := data.(queries.Immutable); ok {
		if !namesItsReader(r) {
			w.Header().Set("Cache-Control", "no-store")
			writeJSON(w, http.StatusOK, answer.Answer)
			return
		}
		httpjson.Immutable(w, r, answer.Answer)
		return
	}
	writeJSON(w, http.StatusOK, data)
}

// namesItsReader reports whether r says who its answer is for in what a
// browser keys a kept answer on: a bearer in `Authorization`, or the
// dashboard's reader ([httpjson.ReaderHeader]), which the guard holds to the
// session it rides beside, so neither can name somebody the request is not.
func namesItsReader(r *http.Request) bool {
	return r.Header.Get("Authorization") != "" || r.Header.Get(httpjson.ReaderHeader) != ""
}
