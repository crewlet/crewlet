package executor

import (
	"fmt"
	"strings"
)

// THE FORM OF A SESSION THE RESUME'S MODEL READS. The model answers a thread by
// what the thread holds, never by the release that wrote or resumes it: a
// thread of these names alone is one whose records it knows the resume's making
// of, whichever release that is. One name outside them is a shape no model
// holds (whyForm), so the whole thread is cannot tell. The daily check is red on a
// name a new release writes: find what the resume makes of it, then ADD IT.
//
// NAMES AT THE LEVELS THE RESUME DECIDES A RECORD BY: a record's `type`, a
// system record's `subtype`, an attachment's `type`, a content block's `type`,
// and the keys of a record the load keeps and of its message. Not what a tool
// answered nor a key's own value: a tool's words are any at all.
var (
	formRecords = formNames(`
		agent-color agent-name agent-setting ai-title api-request api-request-blob api-request-resumed
		api-request-route api-request-shape artifact-autoreact-ledger artifact-comment-monitor assistant atis-latch
		attachment attribution-snapshot bridge-session call-started content-replacement continued-in cost-state
		custom-title data-flow-incomplete data-flow-records derived-from dev-mods ended-by-model file-history-delta
		file-history-snapshot fork-context-ref frame-link history-suppression isolation-latch last-prompt memory-mode
		mode observer-ref permission-mode pr-link progress queue-operation resume-head-vouch session-owner summary
		system tools-used user worktree-state`)
	formKeys = formNames(`
		acceptedSuggestion advisorModel agentId answeredWithoutRequest apiBlockIndex apiError apiErrorCode
		apiErrorParams apiErrorStatus apiErrorType attachment attributionAgent attributionMcpServer attributionMcpTool
		attributionPlugin attributionSkill batchToolUses brief classifierBoundary commandRun compactMetadata content
		cron cronKind cwd dataFlowOn durationMs earlierMessages earlierMessagesSawNoMemory effort entrypoint error
		failedHookErrorIndexes failedResponseHadNoToolCall foldedUuids forkedFrom gitBranch hasOutput
		hookAdditionalContext hookCount hookErrors hookInfos interruptedByShutdown interruptedBySystem
		interruptedMessageId invokedSkill isApiErrorMessage isCompactSummary isMeta isSidechain isUnmetered isVirtual
		isVisibleInTranscriptOnly joinedNoticeLengths joinedNoticeOwn joinedNoticeRunIds level logicalParentUuid
		madeBy mcpCallNotReadOnly mcpMeta message messageCount noOpStreak origin ownNote ownNoteText parentUuid
		pendingBackgroundAgentCount perTurnEffort permissionDecision permissionMode preventedContinuation prompt
		promptCacheRequested promptId promptSource queueOrigin queuePriority queueSkipAttachments
		queueSkipSlashCommands queueTranscriptOnly quotaLimits refusedMessageId rendered renderedBesideToolResult
		renderedInHumanTurn renderedRole replacesSpan requestId requestRef requestSessionId requestedModel
		resultEndsInWaitingNote retractedMessageUuids rowSource rowsAheadOfPutBack sandboxed scheduledFireId
		scheduledTaskId sentAtMs serverClassifierContext serverClassifierRequest sessionId session_id slug
		sourceToolAssistantUUID sourceToolUseID staysIfReplyIsCut stopReason streakStartedAt streamCutCause subtype
		summarizedTurnPromptUuids tag taskDelivery taskId taskKind textAuthors thinkingDisplay thinkingDurationMs
		timestamp toolCallEnded toolDenialAskedLater toolDenialKind toolEndsTurn toolInputStreamMs toolLimits
		toolRefusal toolResultFileRefusal toolResultForClaude toolResultParts toolResultRemedy toolResultScreened
		toolResultWriteKind toolUseID toolUseResult turnCompanion turnOrigin turnPosition turnPromptId type
		usageReport userType uuid version wakeupSource wakeupText wireIngestContext wireToolInputs`)
	formMessageKeys = formNames(`
		container content context_management diagnostics id input_transformations model role safeguard_results
		stop_details stop_reason stop_sequence type usage`)
	formBlocks = formNames(`
		document image redacted_thinking text thinking tool_result tool_use`)
	formSubtypes = formNames(`
		api_error away_summary compact_boundary file_snapshot informational local_command microcompact_boundary
		model_refusal_fallback scheduled_task_fire stop_hook_summary turn_duration`)
	formAttachments = formNames(`
		account_memory_recall advisor_stripped advisor_tool agent_ask_notice agent_listing_delta agent_mention
		already_read_file artifact_opening_prefetch async_hook_response auto_mode auto_mode_exit auto_mode_rules
		batching_reminder batching_reminder_sent claude_app_notice command_permissions compact_file_reference
		context_sections coordinator_context cowork_memory_context credential_org critical_system_reminder date
		deferred_tools_delta deferred_tools_record dir_sync_notice directory dynamic_skill edited_text_file
		environment file first_week fork_briefing hook_additional_context hook_blocking_error hook_cancelled
		hook_deferred_tool hook_error_during_execution hook_non_blocking_error hook_permission_decision
		hook_stopped_continuation hook_success hook_system_message inlined_image_paths instruction_files_not_loaded
		instructions invoked_skills language max_turns_reached mcp_instructions_delta message_pdf_reads model
		nested_memory output_limit_note output_style_instructions peer_mention plan_mode plan_mode_exit
		plan_mode_reentry plugin_note poll_events project_doc_reads projects_thread_ask prompt_as_file
		prompt_render_point prompt_snapshot queued_command read_truncation_notice relevant_memories
		remote_session_change repl_mcp_needs_auth sandbox_instructions secondary_reminder secondary_reminder_sent
		session_context session_cron_carry silent_turn_reminder skill_listing structured_output task_reminder
		task_status team_context teammate_mailbox thinking_drop thinking_stripped todo_reminder tool_host_result_lines
		tool_hosts_notice tool_offer_record tool_results_cut total_tokens_reminder ultra_effort_enter
		ultra_effort_exit withheld_memory workflow_size_guideline_change`)
)

// formNames is the set of names' words.
func formNames(names string) map[string]bool {
	set := map[string]bool{}
	for name := range strings.FieldsSeq(names) {
		set[name] = true
	}
	return set
}

// formNameMax is the most bytes of an unknown name a log repeats.
const formNameMax = 64

// strange is the unknown name, of what, as a log may repeat it: a name of
// another form than Claude Code's own is said to be one, since any program in
// the box can write the file.
func strange(what, name string) string {
	if name == "" || len(name) > formNameMax || strings.ContainsFunc(name, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '_' && r != '-'
	}) {
		name = "of no form Claude Code writes"
	}
	return fmt.Sprintf("%s %s", what, name)
}

// UnknownForm is the first name of line outside the form the resume's model
// reads, "" where it holds none: of a record the load keeps, any; of another,
// its type alone, since the load reads no more of it.
func (l threadLine) UnknownForm() string {
	kind := l.Head.Type
	switch kind {
	case recordUser, recordAssistant, recordAttachment, recordSystem:
	default:
		if !formRecords[kind] {
			return strange("a record of type", kind)
		}
		return ""
	}
	f := l.facts()
	if f.unknown != "" {
		return f.unknown
	}
	if (kind == recordUser || kind == recordAssistant) && f.message.unknown != "" {
		return f.message.unknown
	}
	switch kind {
	case recordSystem:
		if !formSubtypes[l.Head.Subtype] {
			return strange("a system record of subtype", l.Head.Subtype)
		}
	case recordAttachment:
		if attachment, err := l.AttachmentType(); err == nil && !formAttachments[attachment] {
			return strange("an attachment of type", attachment)
		}
	}
	return ""
}

// unknownName files name, a key or a block's type the pass met, at first where
// it is outside known and first holds none.
func (d *lineDecoder) unknownName(first *string, known map[string]bool, what string, name []byte) {
	if *first != "" || known[string(name)] {
		return
	}
	if said := strange(what, string(name)); d.meter.take(len(said)) {
		*first = said
	}
}
