/**
 * The runtime audit: what a person did through a running node on the surfaces
 * that keep no record of their own — every operator tool call that is not a
 * proven read, every `POST /backup`, every repair asked of the damaged
 * repository copies (the Advisor's own among them), every node told to restart, to
 * drain or to start, every other key that somebody asked to encrypt under or that came into
 * use, every gesture on a model or an MCP server, every watch, take and hand-back of an
 * agent's browser, and every trust and revoke of a repository's harness config for a seat.
 * The Audit log's fifth source.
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
  "code_repair_requested",
  "node_ordered",
  "node_join_acted",
  "fleet_settings_changed",
  "object_store_given_up",
  "fleet_key_acted",
  "model_acted",
  "mcp_server_acted",
  "assistant_conversation_read",
  "assistant_turn_completed",
  "executor_browser_watched",
  "executor_browser_controlled",
  "repo_config_trust_acted",
] as const;
