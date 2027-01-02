/**
 * What the operators of this company did to it.
 *
 * # Why it is one screen and not six
 *
 * Every write in this product is attributed: Worklet records the actor and
 * their kind on every commit, Doclet does the same, a config
 * revision names who created it, a credential row names who last stored it,
 * and the identity estate keeps its own trail of who enrolled, signed in and
 * changed whom. Five subsystems, five honest records, and until now five places
 * to look: a question as ordinary as "what did we change last Tuesday" meant
 * reading Worklet's feed, Doclet's feed, the config history, the
 * credential table and the directory's trail, each in its own chrome, each
 * ordered differently.
 *
 * So this is the one screen that reads them together, in one order, over one
 * window. It writes nothing and asks no new question of the engine.
 *
 * # It is about WHO WAS WRITING, not about a list of people
 *
 * The two feeds narrow on `actor_kinds` rather than on a set of handles, and
 * that is the whole design. Every record names its author the one way
 * `iam.ActorFor` does: a person the identity directory binds to a seat writes
 * AS that seat, kind `human`; a credential bound to none — a machine or a
 * Tier A token — writes under its WHOLE login, kind `operator`; a seat in its own turn is kind
 * `agent`; and the engine is
 * `system`. A login always carries a separator a seat handle cannot, so the
 * name spaces are disjoint — and the set of people is the roster, which
 * changes. An audit assembled from handles would quietly lose every commit
 * made by somebody who has since left the company, which is the one commit
 * somebody is looking for.
 *
 * The kinds are held apart and LABELLED rather than filtered down to one,
 * because "the engine did this" is as much an answer as "a person did": a
 * duty's repair nobody asked for is the thing an operator opens an audit to
 * find.
 *
 * # And THROUGH WHICH CREDENTIAL
 *
 * A machine token acts as its owner, and a browser session is one of a
 * person's several, so the author alone reads a token's write as one its owner
 * made by hand. Every source records the credential beside the author
 * (`operator_id`: `pat:<id>`, `session:<lineage>`), and the Through column says
 * it wherever it names something the author does not ([throughOf]).
 *
 * # A config revision says who wrote it, and this screen believes it
 *
 * Every revision records its writer's KIND beside the name, and the pointer a
 * peer adopts from carries both — so this row reads the same on every node. It
 * used to be drawn as an operator's unconditionally, which labelled a node's
 * boot seed and the reconcile loop's reload after sealing a credential as a
 * person's write. The configuration is the one source read WHOLE rather than
 * narrowed to people: a revision the engine made is a change to the company as
 * much as one a person made, and the row's kind says which it was.
 *
 * # The fifth source: what a person did at runtime
 *
 * Four subsystems keep a record of the CHANGE a write made. None keeps one of
 * the CALL: a tool call that was refused, one whose answer never came back, and
 * a verb that changes no tracker or wiki record at all — a backup — left
 * nothing anywhere. The runtime audit is that record (`operator_acted`, and
 * `own_record_marked` for a call that kept the caller's own bookkeeping,
 * `backup_requested`, `code_repair_requested`, `node_ordered`, `node_join_acted`,
 * `fleet_settings_changed`, `object_store_given_up`, `fleet_key_acted`, `model_acted`, `mcp_server_acted`,
 * the Dashboard Assistant's `assistant_turn_completed` and
 * `assistant_conversation_read`, `executor_browser_watched` for a watch of an agent's browser, and
 * `executor_browser_controlled` for a take of one and its end, a hand-back among them, and
 * `repo_config_trust_acted` for a seat's trust in a repository's harness config and its
 * revoke, each with the envelope source `operator`), and it is read
 * here as `Runtime`: every call, whatever became of it, under the author and
 * kind the engine recorded (`actor`, and the `actor_kind` and `operator_id`
 * tags) and the node that served it. The arguments are never in it — they are
 * the company's content, and they already live in the history of whatever they
 * changed.
 *
 * # The sixth source: the identity estate's own trail
 *
 * Who invited whom, who signed in and when, whose grants changed, which
 * credential was revoked — `GET /iam/audit`, the directory's trail, behind the
 * same Admin access this screen takes. Its author is named the same way
 * every other record's is; its KIND is the record's own word, the principal's
 * (`person`, `machine`, `seat`, `engine`), because that is what the identity
 * estate records and redrawing it in another vocabulary would claim a reading
 * the record does not make.
 *
 * # The seventh source: every artifact's history
 *
 * An administrator may open any artifact, private ones included, and each
 * such read is recorded in the artifact's own history, which only its owner
 * and editors see. An override nobody else can find is one nobody audits when
 * the owner has left or never looks, so the company trail of every artifact
 * (`artifact_trail`, the company-wide trail's verb) is read here as
 * `Artifacts`: every publish, share, trash and transfer of every artifact, and
 * every administrator's read of somebody's private one, each row naming
 * whether only the admin path admitted its author.
 *
 * # What each source can and cannot be asked
 *
 * The tracker's feed and the runtime audit take a wall-clock window, and the
 * identity trail one instant it resolves to a log position; the wiki's pages
 * and the artifacts' trail on a LOG POSITION, and the config and credential
 * reads take neither. So those three are fetched as their newest page and narrowed to the
 * window HERE — and the screen says so rather than implying its window is the
 * engine's. A row count from a client-side narrowing is a count over what was
 * loaded, never over what exists, which is the rule every list in this product
 * is held to. And a windowed page can fill too: a busy week reaches further
 * back than one page, and that is said as well.
 */

import { useMemo, useRef, useState } from "react";
import { useSearchTarget } from "~/app/searchTarget.ts";
import {
  Button,
  Callout,
  Card,
  EmptyValue,
  Input,
  Select,
  Skeleton,
  Tag,
  DownloadButton,
  TableDateCell,
  TableEntityCell,
  TableTextCell,
  toCsv,
  TimeRangePicker,
  useToast,
  downloadText,
} from "@crewlethq/ui";
import { ArrowDownToLineGlyph, SearchGlyph } from "@crewlethq/icons/glyphs";

import { href } from "~/app/router.tsx";
import { useParam } from "~/app/router.tsx";
import { PageActions } from "~/app/frame/PageActions.tsx";
import { usePageMenu } from "~/app/Shell.tsx";
import { DataGrid } from "~/app/frame/DataGrid.tsx";
import { type DataGridColumn } from "@crewlethq/ui";
import { linkedSeat, plainSeat } from "~/app/frame/cells.tsx";
import { QueryState } from "~/components/common.tsx";
import { rangePickerProps } from "~/lib/rangePicker.ts";
import { useQuery } from "~/lib/useQuery.ts";
import { plainText } from "~/lib/markdownText.ts";
import { useAgents, useEngineHealth, useOrg } from "~/lib/store-hooks.ts";
import { CoverageNote } from "~/components/CoverageNote.tsx";
import { OPERATOR_SOURCE, RUNTIME_AUDIT_TYPES } from "~/contract/audit.ts";
import { useClock } from "~/lib/clock.ts";
import { sortGridRows, useGridPage } from "~/lib/gridPage.ts";
import type { AgentAvatar } from "~/lib/avatar.ts";
import { indexOrg, kindOfAuthor, seatHandleOf, type SeatKind } from "~/lib/seats.ts";
import { useTimeRange } from "~/lib/useTimeRange.ts";
import { endOfBucket, windowParam, type Offer } from "~/lib/range.ts";
import { isLogRefusal, rest, RestError } from "~/protocol/index.ts";
import { EngineLine } from "~/components/InlineToken.tsx";
import { useRest, type RestResult } from "~/lib/useRest.ts";
import { authorityWords } from "~/lib/refusal.ts";
import { calledAuthor, throughOf } from "~/lib/attribution.ts";
import { Credential } from "~/components/Credential.tsx";
import { FILES_AT } from "~/lib/fleetFiles.ts";
import { fleetSettingsLink } from "~/lib/fleetSettingsLink.ts";
import { eventHistorySpan, sentence } from "~/lib/format.ts";
import { andList, withoutActor } from "~/lib/words.ts";
import { ACTIONS } from "~/contract/actions.ts";
import type {
  ArtifactTrailEntry,
  FeedRow,
  NamedRef,
  SecretRow,
  WorkActivityRecord,
} from "~/protocol/index.ts";
import { artifactPath } from "~/app/routes.ts";
import { audienceName, useArtifactPeople } from "~/lib/artifacts/people.ts";
import { historyOpTag, historyRefusalWords, historyWords } from "~/lib/artifacts/words.ts";
import { itemPath, subjectItem } from "~/lib/work.ts";
import { PageToolbar } from "~/app/frame/PageToolbar.tsx";
import { useWithheld, WithheldNotice } from "~/components/WithheldNotice.tsx";

/**
 * The window this screen offers.
 *
 * NO `15m`, and a fallback of a week. An audit is read after the fact — "what
 * happened while I was away" — where the event log's own question is "what is
 * happening now", so the two offers differ in both directions: this one starts
 * wider and does not bother with the quarter-hour.
 */
const AUDIT_OFFER: Offer = {
  screen: "settings.audit",
  ranges: ["1d", "7d", "30d", "90d"],
  custom: true,
  fallback: "7d",
  buckets: ["hour", "day"],
};

/**
 * How many rows each source contributes at most.
 *
 * ONE PAGE EACH, not a paging loop. The three sources that cannot be windowed
 * server-side are narrowed here, so a bigger page buys a longer window and
 * nothing else — and a loop that chased cursors until the window was covered
 * would make the cost of opening this screen a property of how busy the
 * company has been, with no bound a reader could see. 200 is the tracker
 * feed's own maximum page (`worklet.MaxActivityRows`); the runtime audit and
 * the identity trail are asked for the same so the three windowed sources
 * reach equally far back, and the others are sized to it: the footer says what
 * was loaded, and a window wider than the page reaches is reported rather than
 * silently cut.
 */
const PAGE = {
  work: 200,
  pages: 100,
  config: 50,
  runtime: 200,
  identity: 200,
  artifacts: 200,
} as const;

/** How often the feeds are re-read. An audit is read, not watched. */
const POLL_MS = 60_000;

/** The file an export is saved as, and its type. */
const AUDIT_CSV = "crewlet-audit.csv";
const CSV_MIME = "text/csv;charset=utf-8";

/** The places a company's own writes are recorded, the runtime audit of every
 *  call a person made, the identity estate's own trail, and every artifact's
 *  history. */
const SOURCES = [
  "worklet",
  "doclet",
  "config",
  "credentials",
  "runtime",
  "identity",
  "artifacts",
] as const;
type Source = (typeof SOURCES)[number];

const SOURCE_LABEL: Record<Source, string> = {
  worklet: "Worklet",
  doclet: "Doclet",
  config: "Configuration",
  credentials: "Credentials",
  runtime: "Tool calls",
  identity: "Identity",
  artifacts: "Artifacts",
};

/**
 * WHERE A ROW HAPPENED, which is not always the trail it was read from. A
 * person's call is read off the runtime audit, and every one was drawn as
 * "Runtime": a chat read and a change opened in Gitlet said nothing about
 * where they were made, and the filter had no Chatlet or Gitlet to pick. A
 * call says the part of the product its tool belongs to (the act contract's
 * `apps`), and a call no part owns keeps the trail's own name.
 */
const WHERE_LABEL = {
  worklet: "Worklet",
  doclet: "Doclet",
  chatlet: "Chatlet",
  gitlet: "Gitlet",
  atlas: "Atlas",
  artifacts: "Artifacts",
  config: "Configuration",
  credentials: "Credentials",
  identity: "Identity",
  models: "Models",
  mcp: "MCP & tools",
  access: "Access",
  backups: "Backups",
  nodes: "Nodes",
  assistant: "Ask Crewlet",
  live: "Live",
  runtime: "Other tool calls",
} as const;
type Where = keyof typeof WHERE_LABEL;

/** What a node was told, or what somebody decided about it, as the kind of a row. */
function orderKind(action?: string): string {
  if (action === "grow" || action === "stay_alone") return "company’s data";
  return action ? `node ${action}` : "node";
}

/** The part of the product a runtime audit row was made in ([WHERE_LABEL]). */
export function runtimeWhere(row: Pick<FeedRow, "type" | "tags">): Where {
  switch (row.type) {
    case "backup_requested":
      return "backups";
    case "code_repair_requested":
      return "gitlet";
    case "node_ordered":
    case "node_join_acted":
    case "fleet_settings_changed":
    case "object_store_given_up":
      return "nodes";
    case "fleet_key_acted":
      return "credentials";
    case "model_acted":
      return "models";
    case "mcp_server_acted":
      return "mcp";
    case "assistant_conversation_read":
    case "assistant_turn_completed":
      return "assistant";
    case "executor_browser_watched":
    case "executor_browser_controlled":
      return "live";
    case "repo_config_trust_acted":
      return "access";
  }
  const tool = row.tags?.tool ?? "";
  const app = (ACTIONS as Readonly<Record<string, { apps: readonly string[] }>>)[tool]?.apps[0];
  if (app && app in WHERE_LABEL) return app as Where;
  // A PUSH OVER GIT is a call with a repository and no act tool.
  if (row.tags?.repo) return "gitlet";
  return "runtime";
}

/**
 * What became of a call, in its own words: the engine's summary leads with
 * the author and the tool ("jane-founder ran mark_chat_read: applied"), which
 * the Who and What cells beside it already say, the author by a handle the
 * page names nobody by. What is left is the outcome, sentence-cased; a
 * summary of another shape keeps its words, the author dropped.
 */
export function runtimeDetail(row: Pick<FeedRow, "type" | "tags" | "summary" | "actor">): string {
  const summary = row.summary ?? "";
  const actor = row.actor ?? "";
  const tool = row.tags?.tool;
  if (row.type === "operator_acted" && tool) {
    const ran = `${actor} ran ${tool}${row.tags?.repo ? ` on ${row.tags.repo}` : ""}: `;
    if (summary.startsWith(ran)) return sentence(summary.slice(ran.length));
  }
  return sentence(withoutActor(summary, actor));
}

type RuntimeType = (typeof RUNTIME_AUDIT_TYPES)[number];

/**
 * What one runtime audit row says was done, and to what — keyed on the
 * engine's own list of runtime audit types, so a record the engine adds is a
 * compile error here rather than a row labelled with nothing. `seatNamed` is
 * the seat a row names by its `agent_id`, by the name the chart gives it.
 */
const RUNTIME_ROW: Record<
  RuntimeType,
  (
    row: FeedRow,
    seatNamed: (row: FeedRow) => string,
  ) => Pick<AuditEntry, "kind" | "subject" | "titled" | "path" | "query" | "noSubject">
> = {
  // A TOOL CALL NAMES ITS TOOL AND NOTHING IT WAS CALLED WITH: the arguments
  // are the company's content, which lives in the history of whatever the call
  // changed, never in the audit — so the empty cell says exactly that. A GIT
  // PUSH's subject is its repository: a refused push writes no row anywhere
  // else, so the record's repository is the only place that says where it
  // was refused.
  operator_acted: (row) => ({
    kind: row.tags?.tool ?? "tool call",
    subject: row.tags?.repo ?? "",
    noSubject: "Not recorded",
  }),
  // A PERSON'S OWN BOOKKEEPING (a read cursor, an inbox's marks, their pins)
  // is a tool call like any other here, kept out of the company's activity
  // feed by its type and named by its tool in the audit.
  own_record_marked: (row) => ({
    kind: row.tags?.tool ?? "own bookkeeping",
    subject: "",
    noSubject: "Their own record",
  }),
  // A BACKUP'S SUBJECT IS WHERE IT WENT — a directory on the row's own node.
  // A row with no directory tag is a fact about the row, not a policy about
  // arguments, and its summary still names the directory beside it.
  backup_requested: (row) => ({
    kind: "backup",
    subject: row.tags?.dir ?? "",
    path: ["settings", "backups"],
    noSubject: "No directory recorded",
  }),
  // A REPAIR OF THE DAMAGED COPIES NAMES NO REPOSITORY, since every damaged
  // copy is asked for at once; how many were being repaired is its detail.
  code_repair_requested: () => ({
    kind: "repository repair",
    subject: "",
    path: ["settings", "gitlet"],
    noSubject: "Every damaged copy",
  }),
  // AN ORDER TO A NODE NAMES THE NODE THAT WAS TOLD, linked to its own page; the
  // row's node is the one that took the request, and what it was told is the detail.
  // Where the company's data goes onto three, that is the one that had it.
  node_ordered: (row) => ({
    kind: orderKind(row.tags?.action),
    subject: row.tags?.ordered_node ?? "",
    path: row.tags?.ordered_node
      ? ["settings", "nodes", row.tags.ordered_node]
      : ["settings", "nodes"],
    noSubject: "No node recorded",
  }),
  // WHAT WAS DONE ABOUT A SERVER THAT JOINS NAMES THE NODE THAT IT BECAME, once somebody let it in:
  // until then it has no page.
  node_join_acted: (row) => ({
    kind: "server joining",
    subject: row.tags?.ordered_node ?? "",
    path: row.tags?.ordered_node
      ? ["settings", "nodes", row.tags.ordered_node]
      : ["settings", "nodes"],
    noSubject: "No node yet",
  }),
  // A CHANGE OF WHAT THE WHOLE FLEET HAS ONE VALUE OF IS ABOUT ALL OF THEM: the row's own node is
  // the one that took the request, and which settings moved is the detail.
  fleet_settings_changed: () => ({
    kind: "fleet settings",
    subject: "Every node",
    titled: true,
    ...fleetSettingsLink(),
  }),
  // A STORE THAT IS GONE FOR GOOD IS ABOUT THE FILES THAT GO ON WITHOUT IT, which have a row among
  // the fleet's settings: which store it was is the detail.
  object_store_given_up: () => ({
    kind: "object store",
    subject: "The company’s files",
    titled: true,
    ...fleetSettingsLink(FILES_AT),
  }),
  // THE KEY THAT EVERYTHING IS ENCRYPTED UNDER is seen to where the company's secrets are: that
  // somebody asked for another one, or that one came into use, is the detail.
  fleet_key_acted: () => ({
    kind: "encryption key",
    subject: "The company’s secrets",
    titled: true,
    path: ["settings", "secrets"],
  }),
  // A MODEL GESTURE NAMES ITS ENTRY AND WHAT WAS DONE TO IT (a check, a
  // retry, a credential, a sign-in), and the secret NAMES a credential call
  // touched are in its summary; a value never is.
  model_acted: (row) => ({
    kind: row.tags?.action ? `model ${row.tags.action.replaceAll("_", " ")}` : "model",
    subject: row.tags?.provider_key ?? "",
    path: ["settings", "models"],
    noSubject: "No model recorded",
  }),
  // AN MCP SERVER GESTURE NAMES ITS SERVER AND WHAT WAS DONE TO IT (a
  // restart), and the seat whose instance it named, if one, in its summary.
  mcp_server_acted: (row) => ({
    kind: row.tags?.action ? `MCP server ${row.tags.action.replaceAll("_", " ")}` : "MCP server",
    subject: row.tags?.mcp_server ?? "",
    path: ["settings", "mcp-tools"],
    noSubject: "No server recorded",
  }),
  // A COMPLIANCE READ NAMES THE CONVERSATION IT OPENED: the reader is the
  // row's actor and the reason is its summary, and what was read stays sealed.
  assistant_conversation_read: (row) => ({
    kind: "conversation read",
    subject: row.tags?.conversation_id ?? "",
    noSubject: "No conversation recorded",
  }),
  // AN ASSISTANT TURN NAMES THE CONVERSATION IT BELONGS TO AND NOTHING IT
  // READ: the steps' arguments and answers are the company's content and the
  // question is the person's own, so neither is in the audit.
  assistant_turn_completed: (row) => ({
    kind: "Ask Crewlet turn",
    subject: row.tags?.conversation_id ?? "",
    noSubject: "No conversation recorded",
  }),
  // A WATCH OF AN AGENT'S BROWSER NAMES THE AGENT, linked to Live's executors,
  // where its runs are; its start and its end read apart by their detail, and
  // nothing the box showed is in either.
  executor_browser_watched: (row, seatNamed) => ({
    kind: "browser watch",
    subject: seatNamed(row),
    path: ["live", "executors"],
    noSubject: "No agent recorded",
  }),
  // A TAKE OF AN AGENT'S BROWSER NAMES THE AGENT, as a watch does; its take,
  // release, revocation and hand-back read apart by their detail, and nothing
  // done in the browser is in any of them, nor the note a hand-back left.
  executor_browser_controlled: (row, seatNamed) => ({
    kind: "browser control",
    subject: seatNamed(row),
    path: ["live", "executors"],
    noSubject: "No agent recorded",
  }),
  // A REPOSITORY CONFIG TRUST NAMES THE REPOSITORY AND WHAT WAS DONE (a trust
  // or a revoke), linked to Settings › Access › Repository configs, where the
  // trusts are read and revoked; the seat, the harness and the digest are in
  // its summary.
  repo_config_trust_acted: (row) => ({
    kind: row.tags?.action ? `repository config ${row.tags.action}` : "repository config",
    subject: row.tags?.repo ?? "",
    path: ["settings", "repo-configs"],
    noSubject: "No repository recorded",
  }),
};

function isRuntimeType(type: string): type is RuntimeType {
  return (RUNTIME_AUDIT_TYPES as readonly string[]).includes(type);
}

/**
 * One entry of the identity estate's trail, as `GET /iam/audit` answers it
 * (`iamapi.auditView`).
 *
 * DECLARED HERE, beside its one reader, rather than in `~/contract`: no engine
 * test reads it.
 */
export interface IdentityAuditEntry {
  id: string;
  /** `change` or `session`. */
  class: string;
  /** What the entry is about: `person`, `email` (an invitation's address), `session`, … */
  object_kind: string;
  object_id?: string;
  /** The person it concerns, by id. */
  person?: string;
  /** The login that person holds now; absent for nobody, or somebody removed. */
  login?: string;
  /** What was done: `invite`, `enrol`, `update`, `revoke`, `open`, `close`, … */
  op: string;
  actor?: string;
  /** The PRINCIPAL's kind — `person`, `machine`, `seat`, `engine`. */
  actor_kind?: string;
  operator_id?: string;
  reason?: string;
  summary?: string;
  at?: string;
  position: number;
}

/** One page of the identity trail, newest first, and where the next starts. */
interface IdentityAuditPage {
  events?: IdentityAuditEntry[];
  /** The position to page back from, zero at the end. */
  next?: number;
  position?: string;
}

/**
 * One recorded action, whichever subsystem recorded it.
 *
 * A SHAPE THIS SCREEN OWNS, deliberately, rather than a union of six wire
 * types: the whole point is that they are read together, and a grid whose
 * every cell begins by asking which of six kinds of row it is holding is a
 * grid with six renderings in it.
 */
export interface AuditEntry {
  id: string;
  at: string;
  source: Source;
  /** Where it happened ([runtimeWhere]): the trail's own name but for a call. */
  where?: Where;
  /** What was done, in the subsystem's own word. */
  kind: string;
  /** The seat handle or login recorded on the write. */
  actor: string;
  /**
   * The kind the record names its author with — `agent`, `human`,
   * `operator`, `system`, or on the identity trail the principal's own
   * `person`, `machine`, `seat`, `engine` — empty where none was recorded.
   */
  actorKind: string;
  /**
   * The credential the write was made through, where it names something the
   * actor does not — a person's machine token or browser session — and empty
   * otherwise ([throughOf]).
   */
  through: string;
  /** What it was done to, as a person would name it. */
  subject: string;
  /** Where that object lives, where it still has an address. */
  path?: string[];
  /** The view of that page, where it isn't the one that opens. */
  query?: Record<string, string>;
  /**
   * `subject` is a title somebody gave the object (a page's, an artifact's),
   * set in the reading face; every other subject is an identifier, set in
   * the monospace one so two of them are told apart by eye.
   */
  titled?: boolean;
  /**
   * WHY `subject` IS EMPTY, said in the To cell, where the row's source has
   * a reason — a tool call's arguments are never recorded, which is a
   * different fact from a record that simply named nothing. Absent, an empty
   * subject reads "None recorded".
   */
  noSubject?: string;
  /** The one line that says what actually changed. */
  detail: string;
  /** What `detail` names, where the engine wrote it (`NamedRef`). */
  refs?: NamedRef[] | undefined;
  /** The node that served the call — the runtime audit's alone. */
  node?: string;
  /** The call was refused or failed, which only the runtime audit records. */
  failed?: true;
}

/**
 * WHAT A WORKLET COMMIT WAS ABOUT, as a person would name it.
 *
 * A FEED OF UUIDS IS A FEED NOBODY READS, which is Worklet's own rule
 * about its own history — and this screen broke it the moment it showed
 * anything but a task. A task carries a key and a project and a person carry
 * their own names, so those three read fine; a SAVED VIEW is addressed by
 * uuid, so five rows in a row read `6dd4b0df-f455-448e-80e9-…` with nothing
 * saying what they were.
 *
 * So a subject with no key is named by its KIND and linked to the page that
 * holds it, with the id shortened to the part a person would actually use to
 * tell two apart. The id is kept because it is what a reader pastes into a
 * tool call; it is not what they read the row by.
 */
function workSubject(record: WorkActivityRecord): Pick<AuditEntry, "subject" | "path"> {
  const kind = record.subject_kind;
  const id = record.subject_id;
  if (record.subject_key) {
    return {
      subject: record.subject_key,
      // A PURGED TASK HAS NO PAGE. Its rows are destroyed and this entry is
      // the only evidence it existed, so a link here would be a NotFound on
      // the one row a reader most wants to follow.
      path: record.kind === "purged" ? undefined : itemPath(subjectItem(record)),
    };
  }
  switch (kind) {
    case "view":
      return { subject: `view ${short(id)}`, path: ["worklet", "views", id] };
    case "person":
      return { subject: id, path: ["company", "org", "seats", id] };
    case "project":
      return { subject: id, path: ["worklet", id] };
    case "file": {
      // A FILE'S ID IS ITS ADDRESS'S TOKEN, never its path — the path is in
      // the change's own fields, whichever side of it is not empty — and
      // the page that holds it is its project's.
      const project = id.split(".")[0] ?? id;
      const path = record.fields?.path?.to || record.fields?.path?.from;
      return {
        subject: path ? `${project}/${path}` : `file in ${project}`,
        path: ["worklet", project],
      };
    }
    default:
      // EVERY OTHER SUBJECT KIND HAS NO PAGE — a counter, a catalogue, a
      // tag set, an alias. Named by its kind rather than linked,
      // because a link to a screen the product does not have is worse than
      // none: the row still says what was changed.
      return { subject: kind ? `${kind} ${short(id)}` : short(id) };
  }
}

/**
 * WHAT AN IDENTITY ENTRY WAS ABOUT. A person, a session and an address are an
 * id, a lineage and a blind, so they are named by the LOGIN of the person the
 * entry concerns where the engine names one — a column of id prefixes said
 * whose session opened and whose row changed to nobody — and otherwise by
 * their kind with the id shortened, except the email, whose id is a keyed
 * blind that says nothing and must never be read as the address. Every one is
 * the People screen's to show.
 */
function identitySubject(entry: IdentityAuditEntry): Pick<AuditEntry, "subject" | "path"> {
  const id = entry.object_id ?? "";
  const path = ["settings", "people"];
  switch (entry.object_kind) {
    case "email":
      return { subject: "an address", path };
    case "person":
      if (entry.login) return { subject: entry.login, path };
      break;
    case "session":
      if (entry.login) return { subject: `${entry.login}'s session`, path };
      break;
  }
  return {
    subject: id ? `${entry.object_kind} ${short(id)}` : entry.object_kind,
    path,
  };
}

/**
 * WHAT AN ARTIFACT TRAIL ROW SAYS HAPPENED, in the sentence the artifact's own
 * history says it in (`historyWords`): an administrator's read of somebody's
 * private artifact says so in words, since that is the row this source exists
 * to surface; a write only the admin path admitted says so once, in the
 * sentence's own words; and a refused record says why, in words rather than
 * the log's reason code.
 */
export function artifactDetail(
  entry: ArtifactTrailEntry,
  names: { audience: (raw: string) => string; seat: (handle: string) => string },
): string {
  if (entry.op === "read_elevated") {
    return entry.number
      ? `Read version ${entry.number} as an administrator, with no share`
      : "Read as an administrator, with no share";
  }
  const line =
    entry.outcome === "refused"
      ? `refused: ${entry.reason ? historyRefusalWords(entry.reason) : "no reason recorded"}`
      : historyWords(entry, names);
  return line.charAt(0).toUpperCase() + line.slice(1);
}

/** A case-blind substring match. */
function includes(value: string, needle: string): boolean {
  return value.toLowerCase().includes(needle.toLowerCase());
}

/** The leading segment of a uuid, which is what tells two of them apart. */
function short(id: string): string {
  return id.length > 8 && id.includes("-") ? id.slice(0, 8) : id;
}

/**
 * A source's rows, or none at all.
 *
 * SEVEN SOURCES AND ONE BAD ANSWER MUST NOT COST THE OTHER SIX. This screen is
 * the only one that reads seven subsystems at once, so what is a blank page
 * anywhere else is six subsystems' worth of history lost here, and the
 * failure mode is not hypothetical: `config_audit` is the one question in this
 * set that answers a BARE ARRAY rather than an object, so `?? []` covers a
 * null and does not cover anything else, and iterating whatever arrived is a
 * throw that takes the whole screen with it.
 *
 * It is not a guard against the engine. It is a guard against the SET: a
 * screen that composes seven independent reads has seven chances at that throw,
 * and an audit is the last screen that should go blank.
 */
function list<T>(value: T[] | null | undefined): T[] {
  return Array.isArray(value) ? value : [];
}

/**
 * Who a row's writer IS, as the Who column draws them.
 *
 * A LOGIN IS NOT A SEAT. An `operator` write carries a credential's whole
 * login as its actor — a machine, or `token:<id>` — and the chart has no seat
 * by that name, so a
 * cell that looked it up drew the chart's default, the agent's squircle, and
 * linked it to a seat page that does not exist. So:
 *
 *  - a seat's write — an agent in its turn, or a person writing AS the seat
 *    the directory binds them to — draws that seat, linking to it, with the
 *    chart's kind or, where the chart no longer holds the seat, the kind the
 *    write was recorded under;
 *  - a login draws the human circle and its name as PLAIN TEXT, since there is
 *    no page to link to;
 *  - `system` names a duty rather than anybody, and an empty actor is the
 *    engine itself.
 *
 * The identity trail's principal kinds read the same way: `machine` is a
 * login, `engine` the system, `seat` a seat, and a `person` is their seat
 * where the chart holds one by that handle and their login where it does not.
 */
export type Writer =
  | { as: "seat"; handle: string; name: string; kind?: SeatKind; avatar?: AgentAvatar | null }
  | { as: "login"; name: string }
  | { as: "system"; name: string }
  | { as: "engine" };

/** A seat by its handle, as the Who cell draws it — or null where the chart holds none. */
export type SeatOf = (
  handle: string,
) => { name: string; kind?: SeatKind; avatar?: AgentAvatar | null } | null;

export function writerOf(row: Pick<AuditEntry, "actor" | "actorKind">, seatOf: SeatOf): Writer {
  if (!row.actor) return { as: "engine" };
  switch (row.actorKind) {
    case "operator":
    case "machine":
      return { as: "login", name: row.actor };
    case "system":
    case "engine":
      // THE ENGINE, NAMED: a config revision the engine wrote carries the
      // node that seeded it or the loop that made it, and neither is a seat
      // to link to or a person to draw.
      return { as: "system", name: calledAuthor(row.actor) };
  }
  const seat = seatOf(row.actor);
  if (!seat && row.actorKind === "person") return { as: "login", name: row.actor };
  return {
    as: "seat",
    handle: row.actor,
    name: seat?.name ?? row.actor,
    kind: seat?.kind ?? kindOfAuthor(row.actorKind === "seat" ? "agent" : row.actorKind),
    avatar: seat?.avatar ?? null,
  };
}

/**
 * THE CHART'S ANSWER ABOUT A HANDLE — the seat, or none — since the only thing
 * a screen naming a writer asks of the chart is how to draw them. One hook, so
 * every surface that names who did something (this trail, a backup's history)
 * draws the same writer the same way.
 */
export function useSeatOf(): SeatOf {
  const org = useOrg();
  return useMemo<SeatOf>(() => {
    const index = indexOrg(org);
    return (handle) => {
      const seat = index.byHandle.get(handle);
      return seat ? { name: seat.name, kind: seat.kind, avatar: seat.avatar } : null;
    };
  }, [org]);
}

/** The Who cell: one [Writer], drawn. */
export function WriterCell({ writer }: { writer: Writer }) {
  switch (writer.as) {
    case "seat":
      return (
        <TableEntityCell
          {...linkedSeat({
            handle: writer.handle,
            name: writer.name,
            kind: writer.kind,
            avatar: writer.avatar,
          })}
        />
      );
    case "login":
      return <TableEntityCell {...plainSeat({ name: writer.name, kind: "human", avatar: null })} />;
    case "system":
      return <TableTextCell>{writer.name}</TableTextCell>;
    case "engine":
      // THE ENGINE IS A WRITER. A chart apply and a repair duty carry no
      // actor at all, and rendering them as a blank would make the five
      // writers with no tool invisible on the one screen that exists to name
      // every writer.
      return <span className="muted">the engine</span>;
  }
}

/**
 * WHOSE WRITES COUNT AS AN OPERATOR'S.
 *
 * A person and a credential acting for the company are the two kinds an audit
 * is about, and they are DIFFERENT kinds rather than two spellings of one: a
 * person bound to a seat writes as the seat, kind `human`, and a credential
 * bound to none writes under its own login, kind `operator`, precisely so that
 * the distinction survives. Both are asked for, and the rows say which.
 */
const OPERATOR_KINDS = "operator,human";

/**
 * THE AUDIT LOG, OR THE NOTICE THAT IT IS WITHHELD (ADR-0209). Withheld, the
 * screen reads none of its sources: the trail is refused, and the rest alone
 * would be a partial log under the log's name. Every record is still written,
 * so adding it to the plan shows the whole log. Asked first, so no source is
 * read before the screen knows.
 */
export function Audit() {
  const held = useWithheld("audit_log");
  if (held === null) return <Skeleton variant="text" rows={6} label="Loading what was done" />;
  if (held.withheld) {
    return (
      <WithheldNotice feature="audit_log" planPage={held.planPage}>
        Every record is still kept, and the whole log is shown here once the plan includes it.
      </WithheldNotice>
    );
  }
  return <AuditTrail />;
}

function AuditTrail() {
  // `/` FOCUSES THIS SCREEN'S SEARCH rather than opening the palette over it.
  const searchBox = useRef<HTMLInputElement>(null);
  useSearchTarget(searchBox);
  const seatOf = useSeatOf();
  // THE WINDOW MOVES ONCE A POLL, NOT ONCE A SECOND. Every windowed source is
  // keyed on the edges it is asked with, and anchored on the one-second clock
  // those edges were a new question every tick: Worklet's feed and the
  // fleet-wide event read were asked once a second where the poll says once a
  // minute, and an answer slower than a second — the event read waits up to
  // two for a node that does not answer — was dropped for the next tick's, so
  // its rows never arrived. Ended where the poll in progress ends, the window
  // still ends after now, so the newest row is in it.
  // Read through `useClock`, so the screen re-renders once a poll rather than
  // once a second; the When cells tick on their own.
  const edge = useClock((now) => endOfBucket(now, POLL_MS));
  const range = useTimeRange(edge, AUDIT_OFFER, false);
  const { since, until } = range;
  const history = useEngineHealth()?.event_history_seconds;
  const [actor, setActor] = useParam("actor", "");
  const [kind, setKind] = useParam("kind", "");

  // THE ONE SOURCE THAT TAKES THE WINDOW. `from` and `to` bound the AUTHORED
  // instants, which is what somebody typing "last week" means.
  const work = useQuery(
    "work_activity",
    {
      container: "workspace",
      actor_kinds: OPERATOR_KINDS,
      from: since,
      to: until,
      limit: PAGE.work,
    },
    { pollMs: POLL_MS },
  );
  // AND THE THREE THAT DO NOT. `page_activity` bounds on a log POSITION
  // rather than a clock, and neither the config history nor the credential
  // table has a window at all — so each is asked for its newest page and
  // narrowed below, with `truncated` saying when that page did not reach back
  // as far as the window does.
  const knowledge = useQuery(
    "page_activity",
    { actor_kinds: OPERATOR_KINDS, limit: PAGE.pages },
    { pollMs: POLL_MS },
  );
  const config = useQuery("config_audit", { limit: PAGE.config }, { pollMs: POLL_MS });
  // THE RUNTIME AUDIT, windowed by the engine like Worklet's feed: the
  // event log narrowed to the source every runtime audit event carries.
  const runtime = useQuery(
    "events",
    { source: OPERATOR_SOURCE, since, until, limit: PAGE.runtime },
    { pollMs: POLL_MS },
  );
  // EVERY ARTIFACT'S HISTORY, the administrators' overrides among it: paged
  // on a log position, so asked for its newest page and narrowed below.
  const artifacts = useQuery("artifact_trail", { limit: PAGE.artifacts }, { pollMs: POLL_MS });
  const secrets = useSecrets();
  const identity = useIdentityTrail(windowParam(range.window), since);
  // A REFUSAL ON AUTHORITY WITHHOLDS ONE SOURCE; IT DOES NOT FAIL THE SCREEN.
  // The section opens on Admin, and the sources answer to different access —
  // Worklet's history to Worklet, Doclet's to Doclet, the
  // configuration's revisions to Admin — so a source withheld from a reader
  // the engine has narrowed (a node that refuses admin keeps every app) is an
  // ordinary answer. The banner replaces the whole grid, so one refused source hid
  // every row of the sources the reader may read and had already read; each
  // says what it withheld instead, as the two REST reads do. The banner is for
  // the first read that failed for any other reason, its code and refusal
  // shown together.
  const reads = [
    { read: work, gesture: "Reading Worklet's history" },
    { read: knowledge, gesture: "Reading Doclet's history" },
    { read: config, gesture: "Reading the configuration's revisions" },
    { read: runtime, gesture: "Reading the runtime audit" },
    { read: artifacts, gesture: "Reading every artifact's history" },
  ];
  const failed = reads
    .map(({ read }) => read)
    .find((read) => read.error !== null && read.error !== "unauthorized");
  const workData = work.data;
  const knowledgeData = knowledge.data;
  const configData = config.data;
  const runtimeData = runtime.data;
  const artifactsData = artifacts.data;
  // A SHARE'S AUDIENCE AND A TRANSFER'S SEAT BY THE NAMES THE CHART GIVES
  // THEM, as the artifact's own Changes tab says them.
  const people = useArtifactPeople();
  const artifactNames = useMemo(
    () => ({ audience: (raw: string) => audienceName(raw, people), seat: people.seatName }),
    [people],
  );

  // THE SEAT A RUNTIME ROW NAMES BY ITS ID, through the agents push, and by
  // the name the chart gives it: "" where no seat this tab knows has the id.
  const agents = useAgents();
  const seatNamed = useMemo(
    () => (row: FeedRow) => {
      const handle = seatHandleOf(row, agents);
      return handle ? (seatOf(handle)?.name ?? handle) : "";
    },
    [agents, seatOf],
  );

  const rows = useMemo<AuditEntry[]>(() => {
    const out: AuditEntry[] = [];
    for (const record of list(workData?.records)) {
      out.push({
        id: `work:${record.id}`,
        at: record.at,
        source: "worklet",
        kind: record.kind,
        actor: record.actor ?? "",
        actorKind: record.actor_kind ?? "",
        through: throughOf(record.actor ?? "", record.operator_id),
        ...workSubject(record),
        // FLATTENED AT THE ROW, so the grid cell and `auditCsv` cannot differ.
        // It also keeps a body's newlines out of a CSV field, where they are
        // legal inside quotes and unreadable in every spreadsheet.
        detail: plainText(record.excerpt ?? ""),
      });
    }
    for (const change of list(knowledgeData?.changes)) {
      out.push({
        id: `page:${change.id}`,
        at: change.at,
        source: "doclet",
        kind: change.kind,
        actor: change.actor ?? "",
        actorKind: change.actor_kind ?? "",
        through: throughOf(change.actor ?? "", change.operator_id),
        subject: change.title || change.page_id,
        // A PURGED PAGE HAS NO TITLE, and no page to open: its entry is the
        // record it ever existed.
        path: change.title ? ["doclet", "pages", change.page_id] : undefined,
        titled: Boolean(change.title),
        detail: plainText(change.excerpt ?? ""),
      });
    }
    for (const revision of list(configData)) {
      out.push({
        id: `config:${revision.revision_id}`,
        at: revision.created_at,
        source: "config",
        // THE SOURCE IS THE KIND HERE — `dashboard`, `cli`, `setup` — because
        // "a revision was created" is the only thing that ever happens to the
        // config history, so the word that distinguishes two rows is how it
        // was created rather than what was done.
        kind: revision.source || "revision",
        actor: revision.created_by ?? "",
        // THE REVISION'S OWN WORD for what wrote it. This was the literal
        // "operator", so a node's seed and the reconcile loop's reloads were
        // drawn as a person's writes.
        actorKind: revision.created_by_kind ?? "",
        through: throughOf(revision.created_by ?? "", revision.operator_id),
        subject: revision.revision_id.slice(0, 8),
        path: ["settings", "config", "revisions", revision.revision_id],
        detail: revision.summary ?? "",
      });
    }
    for (const row of list(secrets.rows)) {
      out.push({
        id: `secret:${row.name}`,
        at: row.updated_at,
        source: "credentials",
        // THE LAST WRITE ONLY, and the row says so. `/secrets` answers the
        // CURRENT state of each name — there is no history of a credential,
        // deliberately, because a history of writes to a secret is a map of
        // when it was weakest. So this is one entry per name, at the instant
        // it was last stored.
        kind: "stored",
        actor: row.updated_by ?? "",
        // THE RECORDED KIND, where there is one, never a guess: a person bound
        // to a seat and a Tier A token read alike under one.
        actorKind: row.updated_by_kind ?? "",
        through: throughOf(row.updated_by ?? "", row.operator_id),
        subject: row.name,
        path: ["settings", "secrets"],
        detail: row.source ? `from ${row.source}` : "",
      });
    }
    for (const event of list(runtimeData?.events)) {
      // A TYPE THIS BUILD DOES NOT KNOW is a newer node's record: drawn under
      // its own type name rather than dropped, because an audit that loses
      // a row during an upgrade is the wrong way round.
      const what = isRuntimeType(event.type)
        ? RUNTIME_ROW[event.type](event, seatNamed)
        : { kind: event.type, subject: "", noSubject: "None recorded" };
      out.push({
        id: `runtime:${event.id}`,
        at: event.timestamp,
        source: "runtime",
        ...what,
        actor: event.actor ?? "",
        // THE KIND AND THE CREDENTIAL THE ENGINE RECORDED, off the row's
        // promoted tags: a call is an operator's only where its author was
        // bound to no seat.
        actorKind: event.tags?.actor_kind ?? "",
        through: throughOf(event.actor ?? "", event.tags?.operator_id),
        where: runtimeWhere(event),
        ...(event.tags?.node ? { node: event.tags.node } : {}),
        ...(event.failed ? { failed: true as const } : {}),
        detail: runtimeDetail(event),
        refs: event.refs,
      });
    }
    for (const entry of list(identity.page?.events)) {
      out.push({
        id: `identity:${entry.id}`,
        at: entry.at ?? "",
        source: "identity",
        kind: entry.op,
        actor: entry.actor ?? "",
        actorKind: entry.actor_kind ?? "",
        through: throughOf(entry.actor ?? "", entry.operator_id),
        ...identitySubject(entry),
        detail: entry.summary || entry.reason || "",
      });
    }
    for (const entry of list(artifactsData?.entries)) {
      out.push({
        id: `artifact:${entry.artifact}:${entry.position}`,
        at: entry.at,
        source: "artifacts",
        kind: historyOpTag(entry.op),
        actor: entry.actor.name,
        actorKind: entry.actor.kind,
        through: throughOf(entry.actor.name, entry.actor.operator_id),
        // A TITLE IS WHAT A PERSON NAMES AN ARTIFACT BY, and the row links to
        // it; one the head no longer holds is named by its id and links
        // nowhere, since a purge takes the page with it.
        subject: entry.title || `artifact ${short(entry.artifact)}`,
        path: entry.title ? artifactPath(entry.artifact) : undefined,
        titled: entry.title !== "",
        detail: artifactDetail(entry, artifactNames),
      });
    }
    return out;
  }, [
    workData,
    knowledgeData,
    configData,
    secrets.rows,
    runtimeData,
    identity.page,
    artifactsData,
    artifactNames,
    seatNamed,
  ]);

  /** Newest first, narrowed to the window and to what the reader asked. */
  const shown = useMemo(() => {
    const from = Date.parse(since);
    const to = Date.parse(until);
    return rows
      .filter((row) => {
        const at = Date.parse(row.at);
        if (Number.isNaN(at) || at < from || at > to) return false;
        if (kind && whereOf(row) !== kind) return false;
        // THE NAME THE ROW DRAWS, or the credential beside it: a reader
        // looking for one of somebody's tokens types the token.
        if (actor && ![row.actor, row.through].some((name) => includes(name, actor))) return false;
        return true;
      })
      .sort((a, b) => Date.parse(b.at) - Date.parse(a.at));
  }, [rows, since, until, kind, actor]);

  // A PAGE THAT DID NOT REACH BACK AS FAR AS THE WINDOW. The three sources
  // narrowed here are asked for their newest N, so a busy company's window can
  // extend past the oldest row that arrived — and a screen that said nothing
  // would be claiming those rows do not exist.
  const truncated = useMemo(() => {
    const short: Source[] = [];
    const from = Date.parse(since);
    const oldest = (list: { at: string }[], page: number, source: Source) => {
      if (list.length < page) return;
      const last = list[list.length - 1];
      if (last && Date.parse(last.at) > from) short.push(source);
    };
    // A WINDOWED PAGE CAN FILL TOO. Every row it holds is inside the window,
    // so a full one whose oldest row is still after the window's start is a
    // busy week reaching further back than a page — the same test.
    oldest(list(workData?.records), PAGE.work, "worklet");
    // THE IDENTITY TRAIL SAYS SO ITSELF: its page ends at a size in bytes as
    // well as at its row count, and `next` is set wherever more follow.
    if (identity.page?.next) short.push("identity");
    oldest(
      list(runtimeData?.events).map((event) => ({ at: event.timestamp })),
      PAGE.runtime,
      "runtime",
    );
    oldest(list(knowledgeData?.changes), PAGE.pages, "doclet");
    oldest(
      list(configData).map((revision) => ({ at: revision.created_at })),
      PAGE.config,
      "config",
    );
    oldest(list(artifactsData?.entries), PAGE.artifacts, "artifacts");
    // ONLY WHAT THE FILTER SHOWS: under Doclet, a notice that Worklet and
    // the tool calls stopped short spoke of rows the reader had filtered out.
    return short.filter((source) => !kind || reaches(source, kind)).map((s) => SOURCE_LABEL[s]);
  }, [workData, identity.page, runtimeData, knowledgeData, configData, artifactsData, since, kind]);

  // A WINDOW WIDER THAN THE EVENT LOG KEEPS, said where tool calls are shown.
  const pastHistory =
    !kind || reaches("runtime", kind) ? pastEventHistory(since, edge, history) : null;

  const anyDetail = rows.some((row) => row.detail);
  const columns = useMemo<DataGridColumn<AuditEntry>[]>(
    () => [
      {
        key: "at",
        align: "right",
        header: "When",
        shrink: true,
        sortValue: (row) => row.at,
        cell: (row) => <TableDateCell value={row.at} />,
      },
      {
        // WHERE GIVES WAY SECOND, after the author's kind: the subsystem is
        // read off What as often as not, and a log whose When, What and To
        // were drawn 46px wide so that Where could stay said nothing at all.
        key: "source",
        header: "Where",
        shrink: true,
        drop: 2,
        sortValue: (row) => WHERE_LABEL[whereOf(row)],
        cell: (row) => <TableTextCell>{WHERE_LABEL[whereOf(row)]}</TableTextCell>,
      },
      {
        key: "actor",
        header: "Who",
        shrink: true,
        sortValue: (row) => row.actor,
        cell: (row) => <WriterCell writer={writerOf(row, seatOf)} />,
      },
      {
        // THE KIND IS ITS OWN COLUMN. It shared the Who cell, where a chip
        // keeps its width and a name gives way — so beside Settings' column
        // at 1280 every writer read "m…" or "fo…" next to a whole "operator"
        // chip, and the log no longer said who did anything. Its own track
        // sizes to the chip, and the name has the Who track to itself.
        key: "as",
        header: "As",
        shrink: true,
        // FIRST TO GIVE WAY: the author's kind is drawn on Who's own badge.
        drop: 1,
        sortValue: (row) => row.actorKind,
        cell: (row) =>
          row.actorKind ? (
            <Tag appearance="outline">{row.actorKind}</Tag>
          ) : (
            <EmptyValue label="No kind recorded" />
          ),
      },
      {
        // THE CREDENTIAL BESIDE THE AUTHOR, in a track of its own for the
        // reason the kind has one.
        key: "through",
        header: "Through",
        shrink: true,
        // LAST TO GIVE WAY of the three: the credential beside the author is
        // what an administrator reads the log for, and at 1440 it was hidden
        // "to fit" while Detail held a page of dashes.
        drop: 3,
        sortValue: (row) => row.through,
        cell: (row) =>
          row.through ? (
            <Credential through={row.through} />
          ) : (
            <EmptyValue label="No credential beside the author" />
          ),
      },
      {
        key: "kind",
        header: "What",
        shrink: true,
        sortValue: (row) => row.kind,
        cell: (row) => <Tag appearance="outline">{row.kind.replaceAll("_", " ")}</Tag>,
      },
      {
        key: "subject",
        header: "To",
        shrink: true,
        sortValue: (row) => row.subject,
        // ONE LINE CUT WITH AN ELLIPSIS, the whole value on the title — a
        // backup's directory is a long absolute path, and clipped hard it
        // read "/tmp/claude-0/-home-use" with half a glyph and no way to see
        // the rest. On a phone card `.truncate` wraps instead (frame.css).
        cell: (row) =>
          !row.subject ? (
            // AN EMPTY CELL SAYS WHY, in the row's own terms, rather than
            // leaving a gap that reads as a lost value.
            <EmptyValue label={row.noSubject ?? "None recorded"} />
          ) : row.path ? (
            <a
              className={`${row.titled ? "" : "mono "}t-link truncate`}
              href={href(row.path, row.query)}
              title={row.subject}
            >
              {row.subject}
            </a>
          ) : (
            <span className={`${row.titled ? "" : "mono "}truncate`} title={row.subject}>
              {row.subject}
            </span>
          ),
      },
      {
        // THE LINE THAT SAYS WHAT CHANGED is the point of the row, so it keeps
        // a reading width: at zero every content-sized column beside it took
        // its share, and an administrator's read printed as "R…" at 1440.
        // The author's kind, the subsystem and the credential give way first
        // (`drop`). 12rem rather than 16: at 16 the floor held 163px of empty
        // track on a page of dashes at 1440 while Through was dropped "to
        // fit", and at 1024 it took half the grid from the columns beside it.
        // AND A PAGE OF DASHES KEEPS NO READING WIDTH: where no row on screen
        // carries a detail, the floor is only the dash's.
        key: "detail",
        header: "Detail",
        floor: anyDetail ? "12rem" : "6rem",
        cell: (row) =>
          row.detail ? (
            // THE WHOLE LINE ON THE TITLE, and the serving node under it: the
            // cell is cut at the column's width.
            <span
              className="truncate"
              title={row.node ? `${row.detail}\nOn ${row.node}` : row.detail}
            >
              <EngineLine text={row.detail} refs={row.refs} cut />
            </span>
          ) : (
            <EmptyValue label="None recorded" />
          ),
      },
    ],
    [seatOf, anyDetail],
  );

  // WHAT EACH SOURCE WITHHELD, said by its source: a socket read refused on
  // authority, with the grants its refusal named, and the two REST reads.
  //
  // EACH SENTENCE ONCE. A refusal naming no grant says no access
  // (`authorityWords`) whichever source it refused, so a reader refused every
  // source was told the same sentence five times — and the notice keys its
  // lines by the sentence, so React drew five lines under one key.
  const withheld = [
    ...new Set(
      [
        ...reads
          .filter(({ read }) => read.error === "unauthorized")
          .map(({ read, gesture }) =>
            authorityWords(
              gesture,
              read.refusal && !isLogRefusal(read.refusal) ? read.refusal : null,
            ),
          ),
        secrets.withheld,
        identity.withheld,
      ].filter((sentence) => sentence !== ""),
    ),
  ];

  // THE WHOLE WINDOW IS SORTED HERE and the grid draws a page of it, so a
  // resize lays out fifty rows rather than every one this window holds.
  const [sort] = useParam("sort", "");
  const ordered = useMemo(
    () => sortGridRows(shown, columns, sort || "-at"),
    [shown, columns, sort],
  );
  const page = useGridPage(ordered, [since, until, actor, kind, sort].join("\n"));

  const loading =
    work.loading || knowledge.loading || config.loading || runtime.loading || artifacts.loading;
  const toast = useToast();
  const exportTitle =
    ordered.length === 0 ? "Nothing in this window to export" : "Every row in this window, as CSV";
  // THE EXPORT WITHHELD (ADR-0209) is pressed as ever and answered with the
  // notice: the engine serves no export, so the download is the one use.
  const exportHeld = useWithheld("audit_export");
  const [exportRefused, setExportRefused] = useState(false);
  usePageMenu([
    {
      key: "export",
      label: "Export CSV",
      description: exportTitle,
      disabled: ordered.length === 0,
      onSelect: () => {
        if (exportHeld?.withheld) {
          setExportRefused(true);
          return;
        }
        const { started, name } = downloadText(auditCsv(ordered), AUDIT_CSV, CSV_MIME);
        if (started) toast.ok(`Download started: ${name}`);
        else toast.show({ variant: "warning", title: "The browser refused the download" });
      },
    },
  ]);
  return (
    <>
      <PageActions>
        <TimeRangePicker {...rangePickerProps(range, "Window")} />
        {/* THROUGH THE ONE DOWNLOAD PATH. This had its own, which revoked the
            file's URL in the same task as the click that queued it — racing
            the read the download is about to make — and said nothing either
            way; `DownloadButton` waits a task and says what happened. */}
        {/* FOLDED INTO "MORE" ON A PHONE (`usePageMenu`, below): beside the
            window's five choices, the bar's "…" and Ask, its label is cut
            short under the menu at 390px. */}
        <span className="page-action-folds">
          {exportHeld?.withheld ? (
            <Button
              variant="ghost"
              size="small"
              leadingIcon={<ArrowDownToLineGlyph />}
              onClick={() => setExportRefused(true)}
              disabled={ordered.length === 0}
              title={exportTitle}
            >
              Export CSV
            </Button>
          ) : (
            <DownloadButton
              label="Export CSV"
              filename={AUDIT_CSV}
              mime={CSV_MIME}
              text={() => auditCsv(ordered)}
              disabled={ordered.length === 0}
              title={exportTitle}
            />
          )}
        </span>
      </PageActions>
      {exportRefused && exportHeld?.withheld && (
        <WithheldNotice feature="audit_export" planPage={exportHeld.planPage}>
          Every row stays readable here; downloading them is what the plan adds.
        </WithheldNotice>
      )}

      {/* ONE BAR, SIZED BY WHAT IT HOLDS. The Who field took the full width
          (the kit's default) and pushed "Everywhere" onto a line of its own
          at every width; a named step is how every other filter field in the
          product is sized, and the toolbar is the row every other screen's
          filters sit in. */}
      <PageToolbar>
        <Input
          inputSize="sm"
          type="search"
          value={actor}
          onChange={(e) => setActor(e.target.value)}
          onClear={() => setActor("")}
          clearLabel="Clear the actor filter"
          leading={<SearchGlyph size="sm" />}
          placeholder="Who"
          aria-label="Actor"
          ref={searchBox}
          width="sm"
        />
        <Select
          size="sm"
          width="auto"
          value={kind}
          onChange={(value) => setKind(String(value))}
          ariaLabel="Where"
          active={kind !== ""}
          options={[
            { value: "", label: "Everywhere" },
            ...(Object.keys(WHERE_LABEL) as Where[]).map((w) => ({
              value: w,
              label: WHERE_LABEL[w],
            })),
          ]}
        />
      </PageToolbar>

      {loading && shown.length === 0 && (
        <Skeleton variant="text" rows={6} label="Loading what was done" />
      )}
      <CoverageNote coverage={[runtimeData?.coverage]} what="the runtime list" />
      {/* A PAGE THAT STOPPED SHORT OF THE WINDOW IS A NOTICE OF ITS OWN, not
          the card's subtitle: a header line is one line, and an earlier
          sentence there was cut at "those rows are the newest, n…", its whole
          point lost at every width. */}
      {truncated.length > 0 && (
        <Callout variant="warning">Only the newest rows of {andList(truncated)} are shown.</Callout>
      )}
      {pastHistory && <Callout variant="info">{pastHistory}</Callout>}
      {withheld.length > 0 && (
        <Callout variant="warning">
          {withheld.map((sentence) => (
            <p key={sentence}>{sentence}</p>
          ))}
        </Callout>
      )}
      <QueryState
        error={failed?.error ?? null}
        // THE REFUSAL OF THE READ WHOSE CODE IS SHOWN, never another's: reads
        // failing for different reasons must not pair one's code with a
        // second's grants.
        refusal={failed?.refusal ?? null}
        featureWithheld={failed?.featureWithheld}
        loading={loading}
      >
        <Card padding="none">
          <Card.Header
            count={shown.length}
            subtitle="Writes, runtime calls, access changes, artifact overrides and configuration revisions"
          >
            <Card.Title>What was done</Card.Title>
          </Card.Header>
          <DataGrid
            rows={page.rows}
            columns={columns}
            rowKey={(row) => row.id}
            defaultSort="-at"
            serverSorted
            isFailed={(row) => row.failed === true}
            empty={{
              title: "Nothing in this window",
              hint: "Widen the window, or clear the filters.",
              icon: "file-text",
            }}
            onLoadMore={page.onLoadMore}
            loadedNote={page.loadedNote}
          />
        </Card>
      </QueryState>
    </>
  );
}

/**
 * The credential rows, over REST — and, where they could not be read, a
 * sentence saying so.
 *
 * `/secrets` IS NOT A SOCKET QUESTION and deliberately is not one: it is the
 * route that can reveal a value, so it is guarded in full, reads included, and
 * a reveal is logged. This screen asks for the listing, which carries who last
 * stored each name and when — never a value, and it does not pass `?reveal`.
 *
 * BEST EFFORT, like every other credential read on a screen that is not about
 * credentials: a reader without the grant for `/secrets` still has an audit of
 * everything else, and a failed read here must not take Worklet's and
 * Doclet's rows down with it. But best effort is not SILENT: its failure is the
 * `withheld` sentence the notice carries.
 */
function useSecrets(): { rows: SecretRow[] | null; withheld: string } {
  const secrets = useRest(
    "/secrets",
    (signal) => rest.get("/secrets", signal) as Promise<{ secrets?: SecretRow[] } | null>,
    { pollMs: POLL_MS },
  );
  return {
    rows: secrets.data ? (secrets.data.secrets ?? []) : null,
    withheld: withheldSentence(CREDENTIALS_WITHHELD, secrets),
  };
}

/**
 * The identity estate's trail from the window's start, newest first, over REST
 * — and, where it could not be read, a sentence saying so.
 *
 * `at=` IS AN INSTANT the route resolves once into a log position: the trail
 * pages by position because no two nodes' clocks are compared. Best effort for
 * the reason the credentials are: a reader the directory's trail is refused to
 * keeps the rest of the audit, and is told what is missing.
 *
 * KEYED ON THE WINDOW, NOT ITS START. A REST read whose key changes is a new
 * question, which shows nothing until it answers — so keyed on `since`, which
 * moves with the clock, the trail's rows left the grid every time the window
 * moved, and a read slower than the window was aborted by the next one and
 * never answered at all. The start is read when each read is ASKED, the first
 * and every poll after it, so the window still advances.
 */
function useIdentityTrail(
  question: string,
  since: string,
): { page: IdentityAuditPage | null; withheld: string } {
  const read = useRest(
    `/iam/audit?window=${question}`,
    (signal) => {
      const params = new URLSearchParams({ at: since, limit: String(PAGE.identity) });
      return rest.get(`/iam/audit?${params}`, signal) as Promise<IdentityAuditPage | null>;
    },
    { pollMs: POLL_MS },
  );
  return { page: read.data, withheld: withheldSentence(IDENTITY_WITHHELD, read) };
}

/**
 * What one best-effort source is called in the sentence that says it fell
 * short: the gesture its refusal names a grant for, the source as a subject,
 * and its rows.
 */
interface Withheld {
  gesture: string;
  subject: string;
  rows: string;
}

const CREDENTIALS_WITHHELD: Withheld = {
  gesture: "Listing the credentials' writes",
  subject: "The credentials",
  rows: "their writes",
};

const IDENTITY_WITHHELD: Withheld = {
  gesture: "Reading the identity trail",
  subject: "The identity trail",
  rows: "its entries",
};

/**
 * Why one best-effort source's rows are not all in this audit, as one
 * sentence — or "" when they are.
 *
 * THREE CASES, because the reader does something different about each: a
 * refusal names the grant that would list them; a read that failed with
 * nothing held says none of them are here; and one that failed while an
 * earlier answer is still on screen says those rows may be behind.
 */
function withheldSentence(source: Withheld, read: RestResult<unknown>): string {
  if (read.error === null) return "";
  if (read.error.unauthorized) {
    return authorityWords(source.gesture, read.error instanceof RestError ? read.error : null);
  }
  return read.data === null
    ? `${source.subject} could not be read, so none of ${source.rows} are listed here.`
    : `${source.subject} could not be read again, so ${source.rows} are as they were last read.`;
}

/**
 * The loaded rows, as a file.
 *
 * WHAT IS ON SCREEN, never "the audit": an export that fetched more than the
 * grid shows would hand somebody a file they cannot reconcile with the page
 * they exported it from, and one that claimed to be complete would be a claim
 * about rows this screen never read. The footer says the same number.
 */
export function auditCsv(rows: AuditEntry[]): string {
  return toCsv(
    ["at", "where", "who", "who_kind", "through", "what", "to", "detail", "node", "failed"],
    rows.map((row) => [
      row.at,
      WHERE_LABEL[whereOf(row)],
      row.actor,
      row.actorKind,
      row.through,
      row.kind,
      row.subject,
      row.detail,
      row.node ?? "",
      row.failed ? "true" : "",
    ]),
  );
}

/** Where a row happened: its own place for a call, its trail otherwise. */
function whereOf(row: AuditEntry): Where {
  return row.where ?? row.source;
}

/**
 * Whether a trail's rows can be shown under a Where: its own, or for the
 * runtime audit every place a call is said to be made ([runtimeWhere]).
 */
/**
 * What a window that starts before the event log's floor costs: tool calls
 * are read from the event log, which keeps the span the engine reports
 * (`event_history_seconds`), so a wider window holds none older. Null while
 * the window fits, or before the engine said its span.
 */
export function pastEventHistory(
  since: string,
  now: number,
  historySeconds: number | null | undefined,
): string | null {
  if (historySeconds == null || !Number.isFinite(historySeconds) || historySeconds <= 0) {
    return null;
  }
  const from = Date.parse(since);
  if (!Number.isFinite(from) || from >= now - historySeconds * 1000) return null;
  return `Tool calls reach back only ${eventHistorySpan(historySeconds)}: the event log keeps none older, so this window shows none before that. The other sources are not affected.`;
}

function reaches(source: Source, where: string): boolean {
  if (source === where) return true;
  return source === "runtime" && RUNTIME_WHERES.has(where);
}

/** Every Where a call can be said to happen in. */
const RUNTIME_WHERES: ReadonlySet<string> = new Set<Where>([
  "worklet",
  "doclet",
  "chatlet",
  "gitlet",
  "atlas",
  "models",
  "mcp",
  "backups",
  "assistant",
  "runtime",
]);
