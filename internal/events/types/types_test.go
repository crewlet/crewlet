package types

import (
	"encoding/json"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/redact/redacttest"
)

// catalogue is every payload this package registers, one prototype each. It is
// written by hand and checked against the registry below: a type added to a
// domain file and forgotten in an init, or registered and never listed here,
// fails the build rather than becoming an event nobody can decode.
func catalogue() []events.Payload {
	return []events.Payload{
		// org.go
		OrgStarted{}, OrgStopped{}, AgentSpawned{}, AgentTerminated{},
		// config.go
		ConfigRevisionActivated{}, ConfigRevisionApplied{},
		// task.go
		TaskAssigned{}, WorkPickup{}, DelegatedReview{},
		// schedule.go
		ScheduledTaskFired{},
		ScheduledFireSuperseded{},
		// notification.go
		ExternalNotification{}, TurnTriggerSkipped{},
		NotificationsCoalesced{}, NotificationSkipped{}, WakeHeld{},
		// meet.go
		MeetMessage{}, MeetStart{},
		MeetCalled{}, MeetJoined{}, MeetDeclined{}, MeetLeft{}, MeetMessageSent{}, MeetClosed{}, MeetDone{},
		MeetOutcomePosted{},
		// budget.go
		BudgetExhausted{}, BudgetMeters{},
		// waiting.go
		SeatInboxWaiting{},
		// seat.go, placement
		SeatPlaced{}, SeatReleased{},
		// auxiliary.go
		AuxiliarySpend{},
		// provider.go
		LLMUnavailable{}, ProviderFallback{}, SeatProviderParked{}, SeatProviderReleased{},
		// llmfleet.go
		LLMFleetMoved{}, LLMFleetFull{}, LLMFleetRoom{},
		// agent.go
		AgentTurnStarted{}, AgentTurnCompleted{}, TurnCompleted{}, AgentPhaseStarted{},
		AgentPhaseCompleted{}, AgentTurnProgress{},
		// turnstart.go
		SkillUsed{}, PrefetchSummary{},
		// executor.go
		ExecutorLaunched{}, ExecutorFinished{}, ExecutorPassesOver{}, ExecutorCollected{}, ExecutorFailed{},
		ExecutorStopped{}, ExecutorAsked{}, ExecutorAnswerGiven{}, ExecutorWaitOver{}, ExecutorAnswered{},
		// turn.go
		ToolSkillGuardBlocked{}, PromptSize{}, TurnGuardBreach{},
		// toolskill.go
		ToolSkillPageChanged{},
		// knowledge.go
		KnowledgeRead{},
		// code.go
		CodeFetched{}, CodeCheckFinished{}, ChangeMerged{}, ChangeOpened{}, ReviewSubmitted{}, CodeQueueEjected{},
		CodeTargetBroken{}, CodeMirrorPushed{}, CodeImported{}, CodeExpunged{},
		// webhook.go
		RawWebhook{}, InboundDelivery{},
		// custody.go
		CustodyBatch{},
		// recorded.go
		EventRecorded{},
		// auth.go
		IAMSessionStarted{}, IAMSessionEnded{},
		IAMLoginFailures{}, IAMStepUpCompleted{}, IAMCredentialMinted{},
		IAMCredentialRevoked{}, IAMDeviceAdded{}, IAMDeviceRemoved{}, IAMGrantsChanged{},
		IAMRecoveryCodeUsed{}, IAMSecondFactorThrottled{},
		IAMMFAReset{}, IAMInvitationCancelled{}, IAMPasswordChanged{},
		IAMPasswordResetIssued{}, IAMPasswordReset{},
		IAMSessionGenerationBumped{}, RecordUnverifiable{}, RecordTampered{},
		// operator.go
		OperatorActed{}, OwnRecordMarked{}, BackupRequested{}, ModelActed{},
		// coderepair.go
		CodeRepairRequested{},
		// nodeordered.go
		NodeOrdered{},
		// nodejoinacted.go
		NodeJoinActed{},
		// fleetsettingschanged.go
		FleetSettingsChanged{},
		// objectstoregivenup.go
		ObjectStoreGivenUp{},
		// fleetkeyacted.go
		FleetKeyActed{},
		// backup.go
		ScheduledBackupEnded{}, BackupTested{},
		// nodechanged.go
		NodeChanged{},
		// operatortools.go
		OperatorToolsChanged{},
		// mcpservers.go
		MCPServerActed{},
		// repoconfig.go
		RepoConfigTrustActed{},
		// assistant_read.go
		AssistantConversationRead{},
		// assistant.go
		AssistantTurnCompleted{},
		// browser.go
		ExecutorBrowserWatched{}, ExecutorBrowserControlled{}, AgentTurnBrowserHeld{},
		// seat.go
		SeatPaused{}, SeatResumed{}, SessionPlansReset{}, SeatMemoryDeleted{}, AgentTurnStopped{}, AgentTurnSteered{}, AgentTurnJoined{},
		// seataccess.go
		SeatAccessDriftRestored{},
		SeatGrantChanged{},
		AgentCapabilityTold{},
	}
}

// wireTypes is the wire contract: the exact set of type strings this build
// publishes and decodes. Sorted, because it is compared against
// events.RegisteredTypes.
var wireTypes = []string{
	"agent_phase_completed",
	"agent_phase_started",
	"agent_spawned",
	"agent_terminated",
	"agent_turn_browser_held",
	"agent_turn_completed",
	"agent_turn_joined",
	"agent_turn_progress",
	"agent_turn_started",
	"agent_turn_steered",
	"agent_turn_stopped",
	"assistant_conversation_read",
	"assistant_turn_completed",
	"auxiliary_spend",
	"backup_requested",
	"code_repair_requested",
	"node_ordered",
	"node_join_acted",
	"fleet_settings_changed",
	"object_store_given_up",
	"fleet_key_acted",
	"backup_tested",
	"node_changed",
	"model_acted",
	"mcp_server_acted",
	"budget_exhausted",
	"budget_meters",
	"change_merged",
	"change_opened",
	"code_check_finished",
	"code_fetched",
	"code_queue_ejected",
	"code_target_broken",
	"code_mirror_pushed",
	"code_imported",
	"code_expunged",
	"config_revision_activated",
	"config_revision_applied",
	"custody_batch",
	"event_recorded",
	"external_notification",
	"iam_credential_minted",
	"iam_credential_revoked",
	"iam_device_added",
	"iam_device_removed",
	"iam_grants_changed",
	"iam_invitation_cancelled",
	"iam_login_failures",
	"iam_mfa_reset",
	"iam_password_changed",
	"iam_password_reset",
	"iam_password_reset_issued",
	"iam_recovery_code_used",
	"iam_second_factor_throttled",
	"iam_session_ended",
	"iam_session_generation_bumped",
	"iam_session_started",
	"iam_stepup_completed",
	"inbound_delivery",
	"knowledge_read",
	"llm_fleet_full",
	"llm_fleet_moved",
	"llm_fleet_room",
	"llm_unavailable",
	"meet_called",
	"meet_closed",
	"meet_declined",
	"meet_done",
	"meet_joined",
	"meet_left",
	"meet_message",
	"meet_message_sent",
	"meet_outcome_posted",
	"meet_start",
	"notification_skipped",
	"notifications_coalesced",
	"operator_acted",
	"own_record_marked",
	"operator_tools_changed",
	"org_started",
	"org_stopped",
	"phase.tool_skill_blocked",
	"prefetch_summary",
	"prompt.size",
	"provider_fallback",
	"raw_webhook",
	"repo_config_trust_acted",
	"review_submitted",
	"executor_answer_given",
	"executor_asked",
	"executor_answered",
	"executor_browser_watched",
	"executor_browser_controlled",
	"executor_collected",
	"executor_finished",
	"executor_passes_over",
	"executor_failed",
	"executor_launched",
	"executor_wait_over",
	"executor_stopped",
	"scheduled_backup_ended",
	"scheduled_fire_superseded",
	"scheduled_task_fired",
	"seat_access_drift_restored",
	"seat_grant_changed",
	"agent_capability_told",
	"seat_inbox_waiting",
	"seat_paused",
	"seat_provider_parked",
	"seat_provider_released",
	"seat_placed",
	"seat_memory_deleted",
	"seat_released",
	"seat_resumed",
	"session_plans_reset",
	"skill_used",
	"statelog_record_tampered",
	"statelog_record_unverifiable",
	"task_assigned",
	"tool_skill_page_changed",
	"turn.guard_breach",
	"turn_completed",
	"turn_trigger_skipped",
	"wake_held",
	"work_pickup",
	"delegated_review",
}

func TestRegistryMatchesWireTypes(t *testing.T) {
	t.Parallel()
	got := events.RegisteredTypes()
	want := slices.Clone(wireTypes)
	slices.Sort(want)
	if slices.Equal(got, want) {
		return
	}
	t.Errorf("registry and the declared wire contract disagree\n"+
		"declared but not registered (a forgotten Register call): %v\n"+
		"registered but not declared (an undeclared type on the wire): %v",
		missing(want, got), missing(got, want))
}

func TestCatalogueCoversRegistry(t *testing.T) {
	t.Parallel()
	seen := map[string]int{}
	for _, payload := range catalogue() {
		seen[payload.EventType()]++
	}
	for typeName, count := range seen {
		if count > 1 {
			t.Errorf("catalogue lists %s %d times", typeName, count)
		}
	}
	for _, typeName := range events.RegisteredTypes() {
		if _, ok := seen[typeName]; !ok {
			t.Errorf("registered type %s is not in the test catalogue", typeName)
		}
	}
	if len(seen) != len(events.RegisteredTypes()) {
		t.Errorf("catalogue has %d types, registry has %d",
			len(seen), len(events.RegisteredTypes()))
	}
}

// envelopeOwnedKeys mirrors the key set event.go reserves for the envelope. A
// payload field colliding with one of these is dropped on the way out with no
// error anywhere, so the collision has to be caught here.
var envelopeOwnedKeys = map[string]struct{}{
	"id": {}, "type": {}, "timestamp": {}, "source": {}, "payload": {},
	"trace_id": {}, "span_id": {}, "parent_span_id": {},
	"delegation_depth": {}, "parent_turn_id": {}, "delegation_chain": {},
	"node": {},
}

var snakeCase = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

func TestPayloadRoundTripsThroughEnvelope(t *testing.T) {
	t.Parallel()
	for _, prototype := range catalogue() {
		t.Run(prototype.EventType(), func(t *testing.T) {
			t.Parallel()
			payload := filled(prototype)

			original := &events.Event{
				ID:              uuid.New(),
				Type:            payload.EventType(),
				Timestamp:       sampleTime,
				Source:          "engine",
				TraceID:         "abcd1234abcd1234abcd1234abcd1234",
				SpanID:          "1234abcd1234abcd",
				DelegationDepth: 3,
				ParentTurnID:    "turn-1",
				DelegationChain: []string{"cto", "eng"},
				Data:            payload,
			}
			raw, err := json.Marshal(original)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			var restored events.Event
			if err := json.Unmarshal(raw, &restored); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			if restored.Data == nil {
				t.Fatalf("typed body did not decode; the type is not registered")
			}
			if !reflect.DeepEqual(restored.Data, payload) {
				t.Errorf("payload changed across the wire\n got: %+v\nwant: %+v",
					restored.Data, payload)
			}
			// A known type leaves nothing for Extra: every key it wrote is one
			// it can read back.
			if len(restored.Extra) != 0 {
				t.Errorf("known type left %v in Extra", restored.Extra)
			}
		})
	}
}

func TestPayloadTagsAreDistinctAndSnakeCase(t *testing.T) {
	t.Parallel()
	for _, prototype := range catalogue() {
		t.Run(prototype.EventType(), func(t *testing.T) {
			t.Parallel()
			payload := filled(prototype)
			raw, err := json.Marshal(payload)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			keys := map[string]json.RawMessage{}
			if err := json.Unmarshal(raw, &keys); err != nil {
				t.Fatalf("remap: %v", err)
			}
			// Every field is populated, so omitempty drops nothing: a key count
			// below the field count means two fields share a tag, which
			// encoding/json resolves by silently emitting neither.
			// AN EMBEDDED RECORD'S FIELDS ARE THE PAYLOAD'S OWN, flattened
			// on the wire as encoding/json flattens them (OwnRecordMarked
			// is OperatorActed's fields under its own type).
			fields := 0
			for _, f := range reflect.VisibleFields(reflect.TypeOf(prototype)) {
				if !f.Anonymous {
					fields++
				}
			}
			if len(keys) != fields {
				t.Errorf("%d JSON keys for %d fields — a duplicate or missing tag",
					len(keys), fields)
			}
			for key := range keys {
				if _, reserved := envelopeOwnedKeys[key]; reserved {
					t.Errorf("field %q collides with an envelope key and would be dropped", key)
				}
				if !snakeCase.MatchString(key) {
					t.Errorf("field %q is not snake_case, which every wire field here is", key)
				}
			}
		})
	}
}

// wireTags is the OTHER HALF OF THE WIRE CONTRACT: the exact JSON keys each
// registered type publishes. `wireTypes` above pins the type strings.
//
// A RENAME IS A SILENT DELETE. ADR-0006 is additive-only, because a rolling
// upgrade runs both directions at once: a renamed tag is a dropped field on
// the half not upgraded, and rows already written keep the old key forever.
//
// GOLDEN, NOT DERIVED: computing the keys from the struct asserts the code
// equals itself; the literals live in a file a rename has to edit, in a diff a
// reviewer reads. Sorted per type, as the marshalled keys are.
var wireTags = map[string][]string{
	"org_started":               {"org_name"},
	"org_stopped":               {"org_name"},
	"agent_spawned":             {"agent_handle", "agent_id", "role", "seat_epoch"},
	"agent_terminated":          {"agent_handle", "agent_id", "reason", "role"},
	"config_revision_activated": {"created_by", "created_by_kind", "operator_id", "revision_id", "revision_source", "revision_summary"},
	"operator_acted":            {"actor", "actor_kind", "assistant", "conversation_id", "count", "failed", "limits", "operator_id", "outcome", "position", "refusal", "remote", "repo", "request_id", "tool", "transport"},
	"own_record_marked":         {"actor", "actor_kind", "assistant", "conversation_id", "count", "failed", "limits", "operator_id", "outcome", "position", "refusal", "remote", "repo", "request_id", "tool", "transport"},
	"backup_requested":          {"actor", "actor_kind", "dir", "failed", "operator_id", "outcome", "remote", "streams"},
	"code_repair_requested":     {"actor", "actor_kind", "copies", "failed", "operator_id", "outcome", "refusal"},
	"node_ordered": {"action", "actor", "actor_kind", "failed", "force", "now", "operator_id", "ordered_node",
		"outcome", "refusal", "remote", "settings", "without_copies", "without_roles"},
	"node_join_acted": {"action", "actor", "actor_kind", "failed", "join", "machine", "operator_id", "ordered_node", "outcome", "refusal",
		"remote", "was"},
	"fleet_settings_changed": {"actor", "actor_kind", "failed", "operator_id", "outcome", "refusal", "remote", "settings"},
	"object_store_given_up":  {"actor", "actor_kind", "failed", "operator_id", "outcome", "refusal", "remote", "store"},
	"fleet_key_acted":        {"action", "actor", "actor_kind", "failed", "key_id", "operator_id", "outcome", "refusal", "remote"},
	"scheduled_backup_ended": {"dir", "error", "failed", "outcome", "streams"},
	"backup_tested":          {"dir", "error", "error_kind", "failed", "outcome"},
	"node_changed":           {"after", "before", "more", "name", "run_in", "what"},
	"model_acted": {"action", "actor", "actor_kind", "dry_run", "failed", "names",
		"operator_id", "outcome", "provider_key", "refusal", "revision_id", "status"},
	"mcp_server_acted": {"accepted", "action", "actor", "actor_kind", "address", "answer", "approval", "blocked", "changes", "draft",
		"dry_run", "failed", "key", "mcp_server", "operator_id", "outcome", "refusal", "seat", "tool", "variable"},
	"repo_config_trust_acted": {"action", "actor", "actor_kind", "agent_handle", "agent_id", "commit", "digest", "dropped",
		"failed", "harness", "operator_id", "outcome", "reason", "refusal", "repo", "repo_key"},
	"config_revision_applied":     {"applied_subsystems", "error", "revision_id", "status"},
	"task_assigned":               {"agent_id", "description", "followup", "missed", "requested_by", "role", "schedule", "scheduled_at", "scope_id", "scope_type", "task_id", "timeout_seconds"},
	"work_pickup":                 {"agent_id", "check_back", "dead_waits", "item", "key", "moved", "progressed", "project", "quiet", "ready", "ready_capped", "role", "status", "submitted_by", "wait_by", "wait_from_outside", "wait_reason", "waited", "waits_on", "why", "working_for"},
	"delegated_review":            {"agent_handle", "agent_id", "at", "held_launch", "held_turn", "kind", "panel", "request", "requester", "rule"},
	"scheduled_fire_superseded":   {"schedule_name", "scheduled_at", "scope_id", "scope_type", "superseded_by", "target_handle", "task_id"},
	"scheduled_task_fired":        {"requested_by", "schedule_name", "scheduled_at", "scope_id", "scope_name", "scope_type", "target_handle"},
	"external_notification":       {"addressed", "agent_id", "body", "comment", "fence_boundary", "happened", "messages", "metadata", "notification_source", "origin", "owes", "salient_body", "sender", "sender_name", "sent_for", "source_event_type", "subject", "subject_from_outside", "subject_is_label", "subject_refs", "writer"},
	"turn_trigger_skipped":        {"agent_handle", "agent_id", "disposition", "reason", "trigger_id", "trigger_type", "wake"},
	"notifications_coalesced":     {"agent_handle", "count", "first_at", "last_at", "notification_source", "partition_key"},
	"notification_skipped":        {"detail", "handle", "notification_source", "reason"},
	"wake_held":                   {"agent_handle", "agent_id", "notification_source", "origin"},
	"budget_exhausted":            {"agent_id", "budget_type", "max_tokens", "period", "resets_at", "role", "turn_id", "used_tokens", "window", "work_key"},
	"budget_meters":               {"meter_id", "org", "seats", "seq", "timezone"},
	"seat_inbox_waiting":          {"reporter_id", "seats", "seq"},
	"assistant_conversation_read": {"actor", "actor_kind", "conversation_id", "file_id", "operator_id", "owner_id", "reason"},
	"assistant_turn_completed":    {"actor", "actor_kind", "assistant_turn_id", "conversation_id", "duration_ms", "error_code", "failed", "fleet", "fleet_reason", "model", "operator_id", "outside_unlinked", "plan_missed", "prompt_version", "provider_key", "share_at_pick", "state", "steps", "strategy"},
	"auxiliary_spend":             {"actor_role", "actor_seat", "agent_handle", "agent_id", "cache_read_tokens", "cache_write_tokens", "calls", "duration_ms", "ended_at", "failed_calls", "input_tokens", "model", "output_tokens", "provider_key", "purpose", "role", "spend_days", "stage", "started_at", "total_tokens", "turn_id"},
	"custody_batch":               {"events"},
	"event_recorded":              {"record_id", "record_type", "turn_id"},
	"llm_unavailable":             {"agent_id", "attempt_count", "last_error", "last_error_kind", "provider_chain", "role", "turn_id", "work_key"},
	"llm_fleet_moved":             {"agent_id", "fleet", "from", "job", "role", "subject", "to", "turn_id", "why", "work"},
	"llm_fleet_full":              {"first_room_at", "first_room_member", "fleet", "waiting"},
	"llm_fleet_room":              {"fleet", "member", "released"},
	"meet_message": {"asks_answer", "awaits", "conversation", "elsewhere", "for", "from", "from_kind", "from_turn", "kind",
		"meet_id", "seq", "since", "text", "to", "work_item", "work_item_basis", "working_for"},
	"meet_start":    {"caller", "claim_id", "meet_id", "message", "seat", "summary"},
	"meet_called":   {"caller", "depth", "meet_id", "runs", "seats", "summary", "turn_id", "work", "work_key"},
	"meet_joined":   {"how", "launch_id", "meet_id", "run", "seat", "turn_id", "work_key"},
	"meet_declined": {"meet_id", "reason", "run", "seat", "turn_id", "work_key"},
	"meet_left":     {"meet_id", "reason", "run", "seat", "turn_id", "work_key"},
	"meet_message_sent": {"asks_answer", "content", "kind", "meet_id", "operator_id", "sender", "sender_kind", "seq",
		"to", "turn_id", "work_key"},
	"meet_closed": {"close_reason", "closed_by", "duration_ms", "meet_id", "message_count", "outcome_seq", "turn_id",
		"without", "work_key"},
	"meet_done":                     {"meet_id", "outcome_seq", "run", "seat", "turn_id", "work_key"},
	"meet_outcome_posted":           {"meet_id", "on", "seat", "turn_id", "work_key"},
	"provider_fallback":             {"agent_id", "error_kind", "from_harness", "from_provider_key", "from_subscription", "iteration", "phase", "resets_at", "role", "to_provider_key", "turn_id", "work_key"},
	"seat_provider_parked":          {"agent_handle", "agent_id", "harness", "provider_keys", "resets_at", "retry_at", "role", "said", "subscription"},
	"seat_provider_released":        {"agent_handle", "agent_id", "reason", "role"},
	"seat_placed":                   {"agent_handle", "agent_id", "epoch", "on_node", "role", "since"},
	"seat_released":                 {"agent_handle", "agent_id", "epoch", "on_node", "reason", "role"},
	"agent_turn_started":            {"agent_handle", "agent_id", "conversation_key", "resumed", "role", "started_at", "trigger", "turn_id", "work_item", "work_item_basis", "work_key", "seat_epoch"},
	"agent_turn_completed":          {"agent_id", "cache_read_tokens", "cache_write_tokens", "calls_elided", "conversation_key", "decision", "elided_calls", "error", "error_file", "error_function", "error_kind", "execute_model", "failed", "input_tokens", "iterations", "model", "output_tokens", "prompt", "prompt_messages", "provider_key", "response", "review_model", "role", "stopped", "suspended", "tool_executions", "total_tokens", "trigger", "turn_id", "will_retry", "work_item", "work_item_basis", "work_key", "seat_epoch"},
	"turn_completed":                {"agent_handle", "agent_id", "ask", "ask_provenance", "conversation_key", "duration_ms", "ended_at", "handed_to", "interactions", "iterations", "outcome", "park", "pickup_answer", "plan_summary", "review_outcome", "role", "started_at", "suspended", "task_summary", "turn", "turn_id", "work_item", "work_item_basis", "work_key"},
	"agent_phase_started":           {"agent_id", "iteration", "phase", "role", "trigger", "turn_id", "work_item", "work_key", "seat_epoch"},
	"agent_phase_completed":         {"agent_id", "cache_read_tokens", "cache_write_tokens", "calls_elided", "fleet", "fleet_reason", "harness", "conversation_key", "decision", "delivered_refs", "delivered_refs_elided", "duration_ms", "elided_calls", "empty_answer_rounds", "error", "error_kind", "exhausted_rounds", "failed", "input_tokens", "invocations", "iteration", "launch_id", "max_rounds", "model", "notes", "output_tokens", "phase", "provider_key", "pushed_refs", "pushed_refs_elided", "pushed_refs_unread", "rescue_fired", "response", "role", "round_narration", "rounds", "rounds_elided", "rounds_used", "sandbox_id", "share_at_pick", "spend_days", "started_at", "steers", "step_marks", "strategy", "system_prompt", "system_sections", "tool_executions", "tools_available", "tools_available_elided", "total_tokens", "trigger", "turn_id", "user_prompt", "user_sections", "work_item", "work_key", "seat_epoch"},
	"agent_turn_progress":           {"agent_id", "cache_read_tokens", "cache_write_tokens", "calls_elided", "elided_calls", "input_tokens", "invocations", "iteration", "max_rounds", "model", "output_tokens", "partial_round", "phase", "prompt", "prompt_messages", "response", "role", "round_narration", "round_num", "round_started_at", "rounds", "rounds_elided", "run_started_at", "running_calls", "running_calls_elided", "steers", "tool_executions", "total_tokens", "trigger", "turn_id", "work_item", "work_key", "seat_epoch"},
	"skill_used":                    {"agent_handle", "agent_id", "role", "skill_name", "source_container", "source_page_id", "turn_id", "work_key"},
	"knowledge_read":                {"agent_handle", "agent_id", "backend", "pages", "phase", "query", "role", "turn_id", "via", "work_key"},
	"code_fetched":                  {"bytes", "kind", "principal", "principal_kind", "reads", "repo_id", "repo_name", "seat", "via"},
	"code_check_finished":           {"agent_id", "attempt", "change_id", "duration_ms", "name", "oid", "owner", "owner_kind", "placement", "purpose", "reason", "repo_id", "repo_name", "replaces", "required", "state", "target"},
	"change_merged":                 {"change_id", "commit", "merged_by", "merged_by_kind", "method", "number", "override", "repo_id", "repo_name", "target"},
	"change_opened":                 {"agent_id", "by_push", "change_id", "number", "owner", "owner_kind", "repo_id", "repo_name", "target_ref", "title"},
	"review_submitted":              {"agent_id", "change_id", "findings", "number", "owner", "owner_agent_id", "owner_kind", "repo_id", "repo_name", "review_id", "reviewer", "reviewer_kind", "revision", "verdict"},
	"code_queue_ejected":            {"change_id", "checks", "enqueued_by", "enqueued_by_kind", "entry_id", "number", "owner", "owner_agent_id", "owner_kind", "paths", "reason", "repo_id", "repo_name", "target"},
	"code_target_broken":            {"change_id", "checks", "commit", "kind", "landed_by", "number", "repo_id", "repo_name", "target"},
	"code_mirror_pushed":            {"as", "deleted", "deleted_count", "repo_id", "repo_name", "updated", "updated_count", "url", "waiting", "waiting_count"},
	"code_imported":                 {"bytes", "chunks", "default_branch", "error", "mirrored", "position", "refs", "repo_id", "repo_name", "url"},
	"code_expunged":                 {"dropped_bytes", "dropped_objects", "expunge", "position", "repo_id", "repo_name", "request", "store_until"},
	"prefetch_summary":              {"agent_handle", "agent_id", "duration_ms", "open_asks_bytes", "open_asks_hit", "role", "started_at", "systems_bytes", "systems_hit", "systems_named", "thread_context_bytes", "thread_context_hit", "thread_context_posts", "thread_context_read", "thread_context_stopped_short", "turn_id", "work_key"},
	"executor_launched":             {"agent_handle", "agent_id", "asked_in", "browser", "fleet", "fleet_reason", "harness", "conversation_key", "launch_id", "model", "provider_key", "role", "sandbox_id", "share_at_pick", "started_at", "strategy", "task", "turn_id", "work_item", "work_key", "session_not_continued", "sessions_searched"},
	"executor_finished":             {"agent_handle", "agent_id", "finishing", "harness", "launch_id", "role", "sandbox_id", "turn_id", "unreached", "work_key"},
	"executor_passes_over":          {"agent_handle", "agent_id", "harness", "launch_id", "over", "role", "sandbox_id", "turn_id", "work_key"},
	"executor_collected":            {"activity_transcript", "activity_transcript_elided_bytes", "activity_transcript_elided_lines", "agent_id", "cache_read_tokens", "cache_write_tokens", "harness_turns", "harness", "conversation_key", "cost_usd", "delivered_refs", "delivered_refs_elided", "duration_ms", "error", "error_kind", "failed", "harness_session", "harness_version", "input_tokens", "iteration", "launch_id", "model", "notes", "output_tokens", "provider_key", "pushed_refs", "pushed_refs_elided", "pushed_refs_unread", "response", "role", "sandbox_id", "session_not_kept", "session_taken_bytes", "spend_days", "spend_gap", "spend_gap_expected", "spend_gap_why", "subagent_gap", "passes", "passes_unread", "started_at", "total_tokens", "turn_id", "work_item", "work_key", "brief", "harness_session_continued", "context_window_tokens", "memory_kills", "memory_bytes", "session_not_continued", "session_not_kept_loss", "sessions_search_skipped", "sessions_search_unremoved"},
	"executor_failed":               {"agent_handle", "agent_id", "error_kind", "harness", "detail", "reason", "role", "sandbox_id", "turn_id", "work_key", "launch_id"},
	"executor_stopped":              {"agent_handle", "agent_id", "harness", "launch_id", "operator_id", "reason", "role", "sandbox_id", "stopped_by", "stopped_by_kind", "turn_id", "work_key"},
	"executor_asked":                {"agent_handle", "agent_id", "audience", "audience_administrators", "audience_fallback", "audience_handles", "conversation_key", "decision", "held", "held_call", "launch_id", "question", "question_context", "questions", "role", "sandbox_id", "turn_id", "work_item", "work_key"},
	"seat_paused":                   {"agent_handle", "agent_id", "operator_id", "paused_at", "paused_by", "paused_by_kind", "reason", "role", "stop_running"},
	"seat_resumed":                  {"agent_handle", "agent_id", "operator_id", "paused_at", "paused_by", "paused_by_kind", "resumed_by", "resumed_by_kind", "role"},
	"seat_memory_deleted":           {"agent_handle", "agent_id", "deleted_by", "deleted_by_kind", "entry", "harness", "operator_id", "path", "position", "records_kept", "role", "unmerged"},
	"session_plans_reset":           {"agent_handle", "agent_id", "conversation_key", "named_turn", "operator_id", "position", "reset_by", "reset_by_kind", "role"},
	"seat_access_drift_restored":    {"after", "agent_handle", "before", "integration", "lane", "restored_at"},
	"seat_grant_changed":            {"agent_handle", "at", "by", "change", "detail", "grant", "integration", "lane", "request"},
	"agent_capability_told":         {"agent_handle", "baseline", "changes", "digest", "lines", "revision_from", "revision_to", "told_at"},
	"agent_turn_stopped":            {"agent_handle", "agent_id", "operator_id", "reason", "role", "stopped_by", "stopped_by_kind", "turn_id", "work_key"},
	"agent_turn_steered":            {"agent_handle", "agent_id", "boundary", "iteration", "launch_id", "note", "note_id", "operator_id", "outcome", "phase", "retold", "role", "round", "sent_at", "steered_by", "steered_by_kind", "turn_id", "work_key"},
	"agent_turn_browser_held":       {"agent_handle", "agent_held_off", "agent_id", "armed_at", "box_report", "cut", "ended_by", "epoch", "from", "hubs", "latency", "launch_id", "model_refused", "note", "origins", "person", "result", "role", "tabs_closed", "tabs_more", "tabs_opened", "to", "turn_id", "work_key"},
	"agent_turn_joined":             {"agent_handle", "agent_id", "boundary", "happened", "iteration", "launch_id", "outcome", "owes_answer", "role", "sent_at", "trigger_ids", "turn_id", "wake_id", "work_key", "written_by", "written_by_kind", "written_on"},
	"executor_answer_given":         {"agent_handle", "agent_id", "answer", "answered_by", "answered_by_kind", "answers", "approval", "choice", "delegated_rule", "launch_id", "operator_id", "turn_id"},
	"executor_wait_over":            {"agent_handle", "agent_id", "launch_id", "turn_id"},
	"executor_browser_watched":      {"actor", "actor_kind", "agent_handle", "agent_id", "duration_ms", "ended_by", "launch_id", "operator_id", "phase", "run_turn_id", "session"},
	"executor_browser_controlled":   {"actor", "actor_kind", "agent_handle", "agent_id", "epoch", "launch_id", "noted", "operator_id", "phase", "result", "run_turn_id"},
	"executor_answered":             {"agent_handle", "agent_id", "answer", "answer_bytes", "answer_max_bytes", "answered_by", "answered_by_kind", "answers", "asked_at", "audience_administrators", "audience_fallback", "audience_handles", "choice", "decision", "delegated_rule", "launch_id", "operator_id", "outcome", "question", "question_context", "questions", "role", "turn_id", "via", "work_item", "work_key"},
	"phase.tool_skill_blocked":      {"agent_id", "iteration", "phase", "role", "skill_keys", "tool_name", "turn_id", "work_key"},
	"prompt.size":                   {"agent_id", "approximate_tokens", "iteration", "phase", "role", "system_bytes", "tool_bytes", "tool_count", "turn_id", "user_bytes", "work_key"},
	"turn.guard_breach":             {"agent_id", "detail", "kind", "role", "turn_id", "work_key"},
	"tool_skill_page_changed":       {"backend", "container", "page_id", "walk"},
	"operator_tools_changed":        {},
	"raw_webhook":                   {"body", "body_raw", "first_party", "handle", "headers", "query", "replayed", "settings_at", "trigger"},
	"inbound_delivery":              {"body", "delivery_key", "label", "recipient", "summary"},
	"iam_session_started":           {"expires_at", "lineage", "login", "method", "person", "remote", "second_factor"},
	"iam_session_ended":             {"by", "lineage", "operator_id", "person", "reason"},
	"iam_login_failures":            {"minute", "overflow", "sources"},
	"iam_stepup_completed":          {"lineage", "login", "person", "remote", "replaces", "second_factor"},
	"iam_credential_minted":         {"by", "credential", "expires_at", "grants", "kind", "operator_id", "owner", "reason"},
	"iam_credential_revoked":        {"by", "credential", "kind", "operator_id", "owner", "reason"},
	"iam_device_added":              {"device", "lineage", "login", "person", "remote"},
	"iam_device_removed":            {"by", "device", "operator_id", "person"},
	"iam_grants_changed":            {"added", "by", "operator_id", "person", "removed", "version"},
	"iam_recovery_code_used":        {"login", "person", "remaining", "remote"},
	"iam_second_factor_throttled":   {"login", "person", "remote"},
	"iam_mfa_reset":                 {"by", "operator_id", "person", "reason"},
	"iam_invitation_cancelled":      {"by", "invitation", "operator_id", "reason"},
	"iam_password_changed":          {"login", "person", "remote"},
	"iam_password_reset_issued":     {"by", "credential", "expires_at", "first", "operator_id", "person", "reason"},
	"iam_password_reset":            {"credential", "first", "login", "person", "remote"},
	"iam_session_generation_bumped": {"by", "generation", "operator_id", "reason"},
	"statelog_record_unverifiable":  {"domain", "held", "key_id", "position"},
	"statelog_record_tampered":      {"domain", "held", "key_id", "position"},
}

// TestPayloadTagsMatchTheWireContract pins every payload's keys, both ways: a
// type whose keys moved fails, and so does a type missing from the golden map
// or listed in it after being retired.
//
// This is ADR-0006's field-level clause, which had no gate until now — both
// of the records it named cover unknown-TYPE preservation, so the rule that
// existing fields are never removed or repurposed was held by prose alone.
func TestPayloadTagsMatchTheWireContract(t *testing.T) {
	t.Parallel()
	declared := make(map[string]bool, len(wireTags))
	for name := range wireTags {
		declared[name] = true
	}
	for _, prototype := range catalogue() {
		t.Run(prototype.EventType(), func(t *testing.T) {
			t.Parallel()
			want, ok := wireTags[prototype.EventType()]
			if !ok {
				t.Fatalf("no declared wire keys: a new type adds its keys to " +
					"wireTags, which is what puts them in front of a reviewer")
			}
			// `filled` populates every field, so omitempty drops nothing and
			// the key set is the whole contract rather than whatever a zero
			// value happened to emit.
			raw, err := json.Marshal(filled(prototype))
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			keys := map[string]json.RawMessage{}
			if err := json.Unmarshal(raw, &keys); err != nil {
				t.Fatalf("remap: %v", err)
			}
			got := make([]string, 0, len(keys))
			for key := range keys {
				got = append(got, key)
			}
			slices.Sort(got)
			sorted := slices.Clone(want)
			slices.Sort(sorted)
			if slices.Equal(got, sorted) {
				return
			}
			t.Errorf("wire keys moved — a renamed key is a DROPPED FIELD on "+
				"whichever half of a rolling upgrade has not upgraded, and a "+
				"silent one on every row already stored (ADR-0006)\n"+
				"declared but not published (a rename or a removal): %v\n"+
				"published but not declared (an additive field, or a rename): %v",
				missing(sorted, got), missing(got, sorted))
		})
		delete(declared, prototype.EventType())
	}
	// THE OTHER DIRECTION: an entry whose type left the catalogue is stale,
	// and a stale entry is how a golden list stops describing the build.
	for name := range declared {
		t.Errorf("wireTags declares %q, which the catalogue no longer carries", name)
	}
}

// TestUnknownTypeSurvivesIntact is the rolling-upgrade invariant: an event this
// build has never heard of must decode into the envelope with every unknown
// field preserved and re-encode identically. Dropping or erroring on one would
// make every upgrade an outage, since the newer half of a fleet publishes types
// the older half does not know.
func TestUnknownTypeSurvivesIntact(t *testing.T) {
	t.Parallel()
	raw := []byte(`{
		"id":"6f1c3d2e-0000-4000-8000-000000000001",
		"type":"quantum_turn_entangled",
		"timestamp":"2031-04-01T09:08:07.654321Z",
		"source":"engine",
		"payload":{"free":"form"},
		"trace_id":"aaaa1111aaaa1111aaaa1111aaaa1111",
		"span_id":"bbbb2222bbbb2222",
		"parent_span_id":"cccc3333cccc3333",
		"delegation_depth":2,
		"parent_turn_id":"turn-9",
		"delegation_chain":["cto","eng"],
		"entangled_with":["turn-7","turn-8"],
		"coherence":0.75,
		"observer":{"handle":"dana","collapsed":false}
	}`)

	var event events.Event
	if err := json.Unmarshal(raw, &event); err != nil {
		t.Fatalf("an unknown type must never fail to decode: %v", err)
	}
	if event.Data != nil {
		t.Fatalf("unknown type decoded a typed body: %#v", event.Data)
	}
	if event.Type != "quantum_turn_entangled" || event.DelegationDepth != 2 {
		t.Fatalf("envelope did not decode: %+v", event)
	}
	for _, key := range []string{"entangled_with", "coherence", "observer"} {
		if _, ok := event.Extra[key]; !ok {
			t.Errorf("unknown field %q was dropped", key)
		}
	}

	out, err := json.Marshal(&event)
	if err != nil {
		t.Fatalf("re-marshal: %v", err)
	}
	var before, after map[string]any
	if err := json.Unmarshal(raw, &before); err != nil {
		t.Fatalf("decode source: %v", err)
	}
	if err := json.Unmarshal(out, &after); err != nil {
		t.Fatalf("decode result: %v", err)
	}
	if !reflect.DeepEqual(before, after) {
		t.Errorf("round trip through an older build was lossy\n got: %v\nwant: %v", after, before)
	}
}

func TestFailed(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name          string
		eventType     string
		payloadFailed bool
		tagFailed     bool
		want          bool
	}{
		{"failure by type alone", "executor_failed", false, false, true},
		// A RUN A PERSON STOPPED IS NOT A LOST ONE: its turn is closed as
		// stopped, and a type that failed by name would count it with the
		// runs that broke.
		{"a run a person stopped", "executor_stopped", false, false, false},
		{"llm chain exhausted", "llm_unavailable", false, false, true},
		{"budget refused a charge", "budget_exhausted", false, false, true},
		{"guard breach", "turn.guard_breach", false, false, true},
		{"live payload flag", "agent_phase_completed", true, false, true},
		{"history tag, payload unread", "agent_phase_completed", false, true, true},
		{"both", "agent_turn_completed", true, true, true},
		{"ordinary event", "agent_turn_completed", false, false, false},
		{"unknown type from a newer build", "quantum_turn_entangled", false, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := Failed(tc.eventType, tc.payloadFailed, tc.tagFailed); got != tc.want {
				t.Errorf("Failed(%q, %v, %v) = %v, want %v",
					tc.eventType, tc.payloadFailed, tc.tagFailed, got, tc.want)
			}
		})
	}
}

func TestDescribeTriggerWithNoTrigger(t *testing.T) {
	t.Parallel()
	trigger := DescribeTrigger(nil)
	if !trigger.IsZero() {
		t.Errorf("a nil event must describe no trigger, got %+v", trigger)
	}
	if got := trigger.Map(); len(got) != 0 {
		t.Errorf("the zero trigger renders as {}, got %v", got)
	}
	raw, err := json.Marshal(trigger)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if string(raw) != "{}" {
		t.Errorf("the zero trigger marshals to {}, got %s", raw)
	}
}

// A TRIGGER THAT NAMES ANYTHING IS NOT ZERO, whichever field names it.
//
// Trigger.IsZero lists its fields by hand, since its Origins slice makes the
// struct incomparable, and a field added later and left off that list would
// make a trigger that names something read as no trigger at all. This sets
// each field alone, so the list is held to the struct rather than to memory.
func TestTriggerIsZeroSeesEveryField(t *testing.T) {
	t.Parallel()
	if !(Trigger{}).IsZero() {
		t.Fatal("the zero Trigger must be zero")
	}
	typ := reflect.TypeFor[Trigger]()
	for i := range typ.NumField() {
		field := typ.Field(i)
		var trigger Trigger
		value := reflect.ValueOf(&trigger).Elem().Field(i)
		switch {
		case field.Type == reflect.TypeFor[time.Time]():
			value.Set(reflect.ValueOf(time.Unix(1, 0).UTC()))
		case field.Type == reflect.TypeFor[TriggerOrigin]():
			value.Set(reflect.ValueOf(TriggerOrigin{Kind: OriginChatMessage, ID: "msg-1"}))
		case field.Type.Kind() == reflect.String:
			value.SetString("set")
		case field.Type.Kind() == reflect.Slice:
			value.Set(reflect.MakeSlice(field.Type, 1, 1))
		default:
			t.Fatalf("Trigger.%s is a %s this test cannot set: teach it, and "+
				"Trigger.IsZero, the new field", field.Name, field.Type)
		}
		if trigger.IsZero() {
			t.Errorf("a trigger naming only its %s reads as zero: Trigger.IsZero "+
				"does not look at the field", field.Name)
		}
	}
}

func TestDescribeTriggerCompactDescriptor(t *testing.T) {
	t.Parallel()
	// AN EVENT WITH NO ROLE OF ITS OWN, so the actor falls back to the
	// envelope's source — which is the link this case is about.
	event := events.New(OrgStarted{OrgName: "Acme"}, events.TraceContext{})
	event.Source, event.Timestamp = "PM", sampleTime

	trigger := DescribeTrigger(event)
	if trigger.ID != event.ID.String() {
		t.Errorf("id = %q, want %q", trigger.ID, event.ID.String())
	}
	if trigger.Type != "org_started" {
		t.Errorf("type = %q", trigger.Type)
	}
	if trigger.Summary != event.Summary() {
		t.Errorf("summary = %q, want the event's own %q", trigger.Summary, event.Summary())
	}
	if trigger.Actor != "PM" {
		t.Errorf("actor = %q, want PM", trigger.Actor)
	}
	if !trigger.Timestamp.Equal(event.Timestamp) {
		t.Errorf("timestamp = %v, want %v", trigger.Timestamp, event.Timestamp)
	}

	// Only an integration trigger carries these; their ABSENCE is what tells a
	// dashboard to use its plain type label instead of a branded badge.
	descriptor := trigger.Map()
	for _, key := range []string{"integration", "sender", "source_event_type"} {
		if _, present := descriptor[key]; present {
			t.Errorf("non-integration trigger carries %q", key)
		}
	}
	for _, key := range []string{"id", "type", "summary", "actor", "timestamp"} {
		if _, present := descriptor[key]; !present {
			t.Errorf("descriptor is missing %q", key)
		}
	}
}

func TestDescribeTriggerNamesTheIntegration(t *testing.T) {
	t.Parallel()
	event := events.New(ExternalNotification{
		NotificationSource: "slack",
		SourceEventType:    "message",
		Sender:             "alice",
		Subject:            "Need a hand",
	}, events.TraceContext{})

	descriptor := DescribeTrigger(event).Map()
	want := map[string]any{
		"type": "external_notification", "integration": "slack",
		"sender": "alice", "source_event_type": "message",
	}
	for key, value := range want {
		if descriptor[key] != value {
			t.Errorf("descriptor[%q] = %v, want %v", key, descriptor[key], value)
		}
	}
}

// A TRIGGER'S SUMMARY IS ONE LINE WITHIN ITS BOUND. It rides every record of
// the turn it woke, each one event of one message, and an integration's
// subject is any length: a subject past MaxTriggerSummaryBytes keeps its
// opening, the sender before it, cut on a character with the cut marked, and
// a subject within it is kept as it is.
//
// Mutation: take the event's summary whole, and a mail with a megabyte of
// subject puts a megabyte on every record of its turn.
func TestATriggersSummaryIsOneLineWithinItsBound(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("ü", MaxTriggerSummaryBytes)
	summary := DescribeTrigger(events.New(ExternalNotification{NotificationSource: "mail", Sender: "alice",
		Subject: long}, events.TraceContext{})).Summary
	if len(summary) > MaxTriggerSummaryBytes || !strings.HasPrefix(summary, "Message from alice: ü") ||
		!strings.HasSuffix(summary, "…") || !utf8.ValidString(summary) {
		t.Errorf("a subject of %d bytes is summarised in %d bytes as %.40q…, want the opening within %d, cut on "+
			"a character and marked", len(long), len(summary), summary, MaxTriggerSummaryBytes)
	}
	short := DescribeTrigger(events.New(ExternalNotification{NotificationSource: "mail", Sender: "alice",
		Subject: "Need a hand"}, events.TraceContext{})).Summary
	if short != "Message from alice: Need a hand" {
		t.Errorf("a short subject is summarised as %q, want it whole", short)
	}
}

// A TRIGGER'S SUMMARY HOLDS NO SECRET HOWEVER ITS CUT FALLS. The summary rides
// every record of the turn it woke, and a subject is somebody's words: a key in
// the kept opening, and a bearer token with the bound falling at every offset
// of it and of its marker, reach the summary as markers, never in part.
//
// Mutation: cut before redacting, and the cut keeps the head of the credential
// it ran across; drop the move back off a marker, and a cut inside one keeps
// it in part.
func TestATriggersSummaryHoldsNoSecretHoweverItsCutFalls(t *testing.T) {
	t.Parallel()
	sample := map[string]string{}
	for _, s := range redacttest.Shapes() {
		sample[s.Name] = s.Sample
	}
	opening, value := sample["anthropic-key"], sample["jwt"]
	straddling := "Authorization: Bearer " + value
	summarise := func(subject string) string {
		return DescribeTrigger(events.New(ExternalNotification{NotificationSource: "mail", Sender: "alice",
			Subject: subject}, events.TraceContext{})).Summary
	}
	// THE CUT AT EVERY OFFSET of the token and of its marker, placed in the
	// redaction's bytes, which the opening's own marker shortens.
	head := "deploy key " + opening + " "
	lead := len("Message from alice: ") + len(redact.Secrets(head))
	for at := 1; at < len(redact.Secrets(straddling))+2*redact.LongestMarker(); at++ {
		subject := head + strings.Repeat("x", MaxTriggerSummaryBytes-lead-at) + " " + straddling + " " +
			strings.Repeat("y", 256)
		got := summarise(subject)
		if len(got) > MaxTriggerSummaryBytes || !strings.HasSuffix(got, "…") {
			t.Fatalf("a %d-byte subject is summarised in %d bytes, want it cut within %d and marked",
				len(subject), len(got), MaxTriggerSummaryBytes)
		}
		for _, secret := range []string{opening, value} {
			for i := 0; i+6 <= len(secret); i++ {
				if strings.Contains(got, secret[i:i+6]) {
					t.Errorf("the bound %d bytes into the token's line: the summary holds %q of a credential", at,
						secret[i:i+6])
					break
				}
			}
		}
		for _, words := range redact.OwnWords(got) {
			if strings.Contains(words, "REDACTED") {
				t.Errorf("the bound %d bytes into the token's line: the summary holds a marker in part", at)
				break
			}
		}
	}
	if got := summarise("deploy key " + opening); strings.Contains(got, opening[:12]) ||
		!strings.HasPrefix(got, "Message from alice: deploy key ") {
		t.Errorf("a short subject is summarised as %q, want its credential redacted and the rest kept", got)
	}
}

// An integration that named itself but no sender must not invent one: the sender
// and source-event-type keys stay absent rather than arriving blank.
func TestDescribeTriggerOmitsUnnamedSender(t *testing.T) {
	t.Parallel()
	event := events.New(NotificationsCoalesced{
		AgentHandle:        "eng",
		NotificationSource: "jira",
		Count:              3,
	}, events.TraceContext{})

	descriptor := DescribeTrigger(event).Map()
	if descriptor["integration"] != "jira" {
		t.Errorf("integration = %v, want jira", descriptor["integration"])
	}
	for _, key := range []string{"sender", "source_event_type"} {
		if _, present := descriptor[key]; present {
			t.Errorf("descriptor carries an empty %q", key)
		}
	}
}

// A descriptor built from a trigger slots onto the phase events a dashboard
// reads as the turn's source, and survives the wire path to get there.
func TestTriggerRidesOnPhaseEvents(t *testing.T) {
	t.Parallel()
	source := events.New(TaskAssigned{Description: "Build API"}, events.TraceContext{})
	source.Source = "PM"
	trigger := DescribeTrigger(source)

	phase := events.New(AgentPhaseCompleted{Phase: PhaseExecute, Trigger: trigger},
		events.TraceContext{})
	raw, err := json.Marshal(phase)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var restored events.Event
	if err := json.Unmarshal(raw, &restored); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	completed, ok := events.DataAs[*AgentPhaseCompleted](&restored)
	if !ok {
		t.Fatalf("phase event lost its typed body")
	}
	if !reflect.DeepEqual(completed.Trigger, trigger) {
		t.Errorf("trigger changed across the wire\n got: %+v\nwant: %+v",
			completed.Trigger, trigger)
	}
}

func TestPhaseEventsDefaultToNoTrigger(t *testing.T) {
	t.Parallel()
	carriers := []events.Payload{
		AgentPhaseStarted{}, AgentPhaseCompleted{}, AgentTurnProgress{},
		AgentTurnCompleted{},
	}
	for _, carrier := range carriers {
		t.Run(carrier.EventType(), func(t *testing.T) {
			t.Parallel()
			raw, err := json.Marshal(carrier)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(raw, &fields); err != nil {
				t.Fatalf("remap: %v", err)
			}
			if string(fields["trigger"]) != "{}" {
				t.Errorf("trigger = %s, want {} — the no-source contract",
					fields["trigger"])
			}
		})
	}
}

// A descriptor whose timestamp cannot be parsed must not take the rest of the
// event down with it: the envelope drops the WHOLE typed body when a payload
// fails to decode.
func TestTriggerToleratesAnUnparseableTimestamp(t *testing.T) {
	t.Parallel()
	raw := []byte(`{"id":"x","type":"org_started","timestamp":"last tuesday"}`)
	var trigger Trigger
	if err := json.Unmarshal(raw, &trigger); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if trigger.ID != "x" || trigger.Type != "org_started" {
		t.Errorf("the other fields were lost: %+v", trigger)
	}
	if !trigger.Timestamp.IsZero() {
		t.Errorf("timestamp = %v, want the zero time", trigger.Timestamp)
	}
}

// --- fixtures --------------------------------------------------------------

// sampleTime has nanosecond precision and no monotonic reading, so it survives
// RFC3339Nano exactly and compares by value.
var sampleTime = time.Date(2026, 8, 22, 12, 34, 56, 789012345, time.UTC)

// filled returns a pointer to a copy of the prototype with every field set to a
// distinct non-zero value, which is what makes a round trip prove that every
// field has a working tag rather than that the zero values matched.
func filled(prototype events.Payload) events.Payload {
	value := reflect.New(reflect.TypeOf(prototype))
	f := &filler{}
	f.fill(value.Elem(), reflect.TypeOf(prototype).Name())
	payload, ok := value.Interface().(events.Payload)
	if !ok {
		panic("filled: *T does not implement Payload for " + prototype.EventType())
	}
	return payload
}

type filler struct{ n int }

func (f *filler) next() int { f.n++; return f.n }

func (f *filler) fill(v reflect.Value, name string) {
	switch v.Kind() {
	case reflect.String:
		v.SetString(name + "-" + strconv.Itoa(f.next()))
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		v.SetInt(int64(f.next()))
	case reflect.Uint8:
		// Only reached as the element of a []byte, which JSON carries as
		// base64. Filling it like any other field is what makes the round
		// trip prove the tag rather than prove that two empty slices match.
		v.SetUint(uint64(f.next()))
	case reflect.Uint, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		// A counter that can never be negative — a revocation epoch, a
		// session generation — is unsigned on the wire as it is in the
		// engine, and an unhandled kind here panics the whole suite rather
		// than naming the payload.
		v.SetUint(uint64(f.next()))
	case reflect.Float32, reflect.Float64:
		v.SetFloat(float64(f.next()) + 0.5)
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Pointer:
		p := reflect.New(v.Type().Elem())
		f.fill(p.Elem(), name)
		v.Set(p)
	case reflect.Struct:
		if v.Type() == reflect.TypeOf(time.Time{}) {
			v.Set(reflect.ValueOf(sampleTime.Add(time.Duration(f.next()) * time.Second)))
			return
		}
		if v.Type() == reflect.TypeOf(events.Event{}) {
			// AN ENVELOPE CARRIED INSIDE A PAYLOAD (custody's batch) is
			// filled as a real event of a registered type, since its
			// round trip is the codec's own: the id, the instant and a
			// filled payload are what a lost field would show in.
			n := f.next()
			inner := events.New(TaskAssigned{
				TaskID:      name + "-task-" + strconv.Itoa(n),
				Agent:       name + "-agent-" + strconv.Itoa(n),
				Description: name + "-description-" + strconv.Itoa(n),
			}, events.TraceContext{})
			inner.ID = uuid.NewSHA1(uuid.NameSpaceOID, []byte(name+strconv.Itoa(n)))
			inner.Timestamp = sampleTime.Add(time.Duration(n) * time.Second)
			inner.Source = name + "-source"
			v.Set(reflect.ValueOf(*inner))
			return
		}
		for i := range v.NumField() {
			field := v.Type().Field(i)
			if field.IsExported() {
				f.fill(v.Field(i), field.Name)
			}
		}
	case reflect.Slice:
		if v.Type() == reflect.TypeOf(json.RawMessage(nil)) {
			// RAW JSON IS JSON, so it is filled as a document rather than
			// as bytes: a delivery's body travels verbatim, and the round
			// trip proves it arrives as the same document. Compact, since
			// that is the form an encoder writes it back in.
			v.SetBytes([]byte(`{"` + name + `":` + strconv.Itoa(f.next()) + `}`))
			return
		}
		slice := reflect.MakeSlice(v.Type(), 2, 2)
		for i := range 2 {
			f.fill(slice.Index(i), name)
		}
		v.Set(slice)
	case reflect.Array:
		// A uuid.UUID: every element its own value, so the round trip proves
		// the id arrives whole rather than that two zero ids match.
		for i := range v.Len() {
			f.fill(v.Index(i), name)
		}
	case reflect.Map:
		m := reflect.MakeMap(v.Type())
		for range 2 {
			key := reflect.ValueOf(name + "-key-" + strconv.Itoa(f.next()))
			element := reflect.New(v.Type().Elem()).Elem()
			f.fill(element, name)
			m.SetMapIndex(key.Convert(v.Type().Key()), element)
		}
		v.Set(m)
	case reflect.Interface:
		// Strings only: a number would come back from JSON as a float64 and
		// compare unequal for reasons that have nothing to do with the tag
		// under test.
		v.Set(reflect.ValueOf(name + "-any-" + strconv.Itoa(f.next())))
	default:
		panic("filler: unhandled kind " + v.Kind().String() + " for " + name)
	}
}

// missing returns the members of want that are absent from got, for a readable
// diff on the registry comparison.
func missing(want, got []string) []string {
	var out []string
	for _, w := range want {
		if !slices.Contains(got, w) {
			out = append(out, w)
		}
	}
	return out
}

// A summary's leading rune is upper-cased, not its leading BYTE. s[:1] on a
// multi-byte lead hands ToUpper an invalid UTF-8 fragment, which it
// substitutes — so an "Éditeur" phrase would reach the event feed and the
// store's summary column as "\uFFFD\x89diteur". Every phrase is ASCII-led
// today, which makes this latent rather than live, and one variable-led
// phrase is all it takes.
func TestASummaryLeadIsUpperCasedByRuneNotByte(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ in, want string }{
		{"éditeur plan (done)", "Éditeur plan (done)"},
		{"über alles", "Über alles"},
		{"日本語", "日本語"},
		{"completed a turn", "Completed a turn"},
		{"", ""},
	} {
		got := lead("", tc.in)
		if got != tc.want {
			t.Errorf("lead(\"\", %q) = %q, want %q", tc.in, got, tc.want)
		}
		if !utf8.ValidString(got) {
			t.Errorf("lead(\"\", %q) produced invalid UTF-8", tc.in)
		}
	}
}

// A PROMOTED TAG MEANS ONE THING, AND THE CATALOGUE IS WHERE THAT IS HELD.
//
// internal/store promotes the flat wire field `conversation_key` out of every
// event into one event-log column, which must mean the same thing whichever
// row matched. The conversation IDENTITY and the inbox PARTITION differ exactly
// where it matters (a direct message's identity is the bare channel, its
// partition can be a thread inside it), so mixing them makes a filter conflate
// the thread a seat talks on with the batch a wake arrived in.
//
// The rule held is the naming one, which a reviewer can check: a field spelled
// `conversation_key` on the wire is the conversation and is called
// ConversationKey; a partition is PartitionKey and spells `partition_key`.
func TestNoPayloadPutsAPartitionInTheConversationField(t *testing.T) {
	t.Parallel()
	for _, payload := range catalogue() {
		typ := reflect.TypeOf(payload)
		for i := range typ.NumField() {
			field := typ.Field(i)
			wire, _, _ := strings.Cut(field.Tag.Get("json"), ",")
			switch {
			case wire == "conversation_key" && field.Name != "ConversationKey":
				t.Errorf("%s.%s is `conversation_key` on the wire: that tag is "+
					"the conversation identity on every event, so a field "+
					"holding anything else must not be promoted through it",
					typ.Name(), field.Name)
			case field.Name == "PartitionKey" && wire != "partition_key":
				t.Errorf("%s.PartitionKey is `%s` on the wire, want partition_key: "+
					"the partition has its own tag so the conversation's keeps "+
					"one meaning", typ.Name(), wire)
			}
		}
	}
}

// A TRIGGER NAMES WHAT STARTED THE TURN, and survives the wire: the waking
// event's origin (a chat message and why it reached the seat, a schedule) is
// copied into the descriptor and read back from it.
//
// Mutation: drop the Originated read in DescribeTrigger, or the origin's
// decode, and this fails.
func TestATriggerNamesWhatStartedTheTurn(t *testing.T) {
	t.Parallel()
	chat := TriggerOrigin{Kind: OriginChatMessage, ID: "msg-1", Reason: "answerer"}
	early := TriggerOrigin{Kind: OriginChatMessage, ID: "msg-0", Reason: "answerer"}
	meetOrigin := uuid.MustParse("6f1c2d3e-4a5b-4c6d-8e7f-9a0b1c2d3e4f")
	trace := events.TraceContext{}
	for name, tc := range map[string]struct {
		event *events.Event
		want  TriggerOrigin
	}{
		"a chat message": {events.New(ExternalNotification{NotificationSource: "chat",
			Origin: chat}, trace), chat},
		"a schedule": {events.New(TaskAssigned{Schedule: "daily standup"}, trace),
			TriggerOrigin{Kind: OriginSchedule, ID: "daily standup"}},
		"a code notice": {events.New(ExternalNotification{NotificationSource: "code",
			Origin: TriggerOrigin{Kind: OriginCodeChange, ID: "web!42", Reason: "review_requested"}}, trace),
			TriggerOrigin{Kind: OriginCodeChange, ID: "web!42", Reason: "review_requested"}},
		"an alarm": {events.New(ExternalNotification{NotificationSource: "alarms",
			Origin: TriggerOrigin{Kind: OriginAlarm, ID: "feed_stopped:code", Reason: "fired"}}, trace),
			TriggerOrigin{Kind: OriginAlarm, ID: "feed_stopped:code", Reason: "fired"}},
		"a meet's call": {events.New(MeetStart{MeetID: meetOrigin, Seat: "swe"}, trace),
			TriggerOrigin{Kind: OriginMeet, ID: meetOrigin.String()}},
		"a meet's message": {events.New(MeetMessage{MeetID: meetOrigin, Seq: 3, From: "lead"}, trace),
			TriggerOrigin{Kind: OriginMeet, ID: meetOrigin.String()}},
		"a vendor's message": {events.New(ExternalNotification{NotificationSource: "slack"},
			trace), TriggerOrigin{}},
		"a burst of messages": {events.New(ExternalNotification{NotificationSource: "chat",
			Origin: chat, Messages: []CoalescedMessage{{Origin: early}, {Origin: chat}}}, trace),
			chat},
	} {
		got := DescribeTrigger(tc.event)
		if got.Origin != tc.want {
			t.Errorf("%s: origin %+v, want %+v", name, got.Origin, tc.want)
		}
		raw, err := json.Marshal(got)
		if err != nil {
			t.Fatal(err)
		}
		var back Trigger
		if err := json.Unmarshal(raw, &back); err != nil {
			t.Fatal(err)
		}
		if back.Origin != tc.want {
			t.Errorf("%s: read back as %+v from %s", name, back.Origin, raw)
		}
		// A BURST NAMES EVERY MESSAGE IT TOOK IN, oldest first, on the
		// wire as in hand.
		if name == "a burst of messages" {
			want := []TriggerOrigin{early, chat}
			if !slices.Equal(got.Origins, want) || !slices.Equal(back.Origins, want) {
				t.Errorf("a burst names %+v and reads back %+v, want %+v", got.Origins,
					back.Origins, want)
			}
		} else if len(got.Origins) != 0 {
			t.Errorf("%s: names %+v beside its origin, want none", name, got.Origins)
		}
		if _, present := got.Map()["origin"]; present == tc.want.IsZero() {
			t.Errorf("%s: the wire form's origin key is present=%v for %+v", name,
				present, tc.want)
		}
	}
}
