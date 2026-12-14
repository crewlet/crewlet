/**
 * The runtime audit: what a person did through a running node on the surfaces
 * that keep no record of their own — every operator tool call that is not a
 * proven read, every `POST /backup`, every gesture on a model or an MCP
 * server, and every watch, take and hand-back of an agent's browser. The
 * Audit log's fifth source.
 *
 * EXACTLY WHAT `internal/events/types` PUBLISHES — held there by
 * `TestTheAuditLogReadsEveryRuntimeAuditType`.
 */

/** The envelope source every runtime audit event carries, and what
 *  `events{source}` narrows to. */
export const OPERATOR_SOURCE = "operator";

/** Every event type the runtime audit writes. */
export const RUNTIME_AUDIT_TYPES = [
  "operator_acted",
  "own_record_marked",
  "backup_requested",
  "model_acted",
  "mcp_server_acted",
  "assistant_conversation_read",
  "assistant_turn_completed",
  "executor_browser_watched",
  "executor_browser_controlled",
] as const;
