/**
 * What Company › Integrations knows about the company's integrations, derived once.
 *
 * NOTHING HERE IS NEW STATE. Each value is read off the two answers the page
 * reads (the `integrations` question and `/setup/integrations`) through the
 * helpers in `entries.ts` (each tool and its state, which the Home widget reads
 * too) and `catalogue.tsx` (which the peek reads too), so no surface claims
 * something about a tool another does not. The one judgement made here is
 * the bucket a tool falls in (`Tool.bucket`), which is the engine's roll-up
 * state renamed for a person, and the issues a tool raises (`Tool.issues`),
 * which are the reconcile loop's own findings, each paired with the one
 * control that answers it.
 */

import { useCallback, useEffect, useMemo, useState, type ComponentProps } from "react";
import type { QueryState } from "~/components/common.tsx";
import type { Tone } from "@crewlethq/ui";
import { useQuery } from "~/lib/useQuery.ts";
import { useOrg } from "~/lib/store-hooks.ts";
import { indexOrg } from "~/lib/seats.ts";
import { useManagedConfig } from "~/lib/useWriteAccess.ts";
import { useViewer, type ViewerState } from "~/lib/viewer.ts";
import {
  SERVICE_NAMES,
  chatVendorName,
  knowledgeVendorName,
  trackerVendorName,
  useBackends,
  type OrgServices,
} from "~/lib/services.ts";
import { useStableValue } from "~/lib/useStableValue.ts";
import { SYNC_POLL_MS } from "~/lib/seatAccess/api.ts";
import { asSentence } from "~/lib/format.ts";
import type { AgentAvatar } from "~/lib/avatar.ts";
import { pathSegment, rest, RestError } from "~/protocol/index.ts";
import type { IntegrationRow, IntegrationTool, ReconcileFinding } from "~/contract/integrations.ts";
import type { VendorTextPart } from "~/contract/vendortext.ts";
import type { SetupCheckAsked } from "~/contract/setup.ts";
import type { SetupRequirement, SetupSeatState, SetupToolState } from "~/protocol/types.ts";
import {
  IN_FLIGHT,
  ROTATE_FINDINGS,
  actionFor,
  advisory,
  credentialFindings,
  credentialFix,
  disconnectOrder,
  formBlocked,
  rosterOf,
  sectionsFor,
  stuckDisconnecting,
  stuckOn,
  total,
  useSetup,
  type CredentialFix,
  type TileAction,
} from "./catalogue.tsx";
import {
  CATALOG,
  entryState,
  moduleEntries,
  presentSurfaces,
  type Entry,
  type EntryState,
  type Present,
} from "./entries.ts";
import { useLooked } from "./looks.ts";
import { useInstalled } from "./store/modules.ts";
import type { ModulesAnswer } from "~/contract/modules.ts";
import type { RestResult } from "~/lib/useRest.ts";
import { useRecheck } from "~/routes/settings/recheck.ts";
import { workspaceRow, type Workspace } from "~/app/nav.ts";
import { splitFields } from "../SetupForm.tsx";
import type { EmailReading } from "./email/use.ts";
import { refusalText } from "~/lib/refusal.ts";

/**
 * What an agent can do once a tool is connected, and how it gets in.
 *
 * Every line is something the engine's own package for that tool does
 * (its summary on the setup listing, its prompt and its reconcile pass), said
 * for a person choosing whether to connect it.
 */
export interface ToolStory {
  /** Three short lines on what agents do there. */
  does: string[];
  /** How each agent gets its own identity there. */
  identity: string;
  /** What a person does by hand, beyond typing values in, its vendor UI names marked. */
  byHand?: VendorTextPart[];
}

export const STORIES: Record<string, ToolStory> = {
  ssh: {
    does: [
      "Run each server's allowlisted read commands, such as service status, disk and logs",
      "Run any command a person approves, once, exactly as approved, where you allow operate",
      "Reach only the servers you grant each agent, each one pinned by its host key",
    ],
    identity:
      "Crewlet signs a certificate for each agent's session that names the agent and its turn, so each server's log says which agent ran each command.",
    byHand: [
      {
        text: "Save to create Crewlet's certificate authority, or to keep the one it has, then add each server, compare its host key with the server's console, and run the server setup Crewlet gives you as root.",
      },
    ],
  },
};

/** Where a tool stands, in the few words a person sorts by. */
export type Bucket =
  "available" | "attention" | "working" | "retrying" | "leaving" | "away" | "unused" | "ready";

export const BUCKET_WORDS: Record<Bucket, { label: string; tone: Tone }> = {
  available: { label: "Not connected", tone: "neutral" },
  attention: { label: "Needs attention", tone: "warning" },
  working: { label: "Setting up", tone: "info" },
  retrying: { label: "Trying again", tone: "info" },
  leaving: { label: "Disconnecting", tone: "info" },
  away: { label: "Can't be reached", tone: "info" },
  unused: { label: "No agent on it", tone: "neutral" },
  ready: { label: "Connected", tone: "success" },
};

/** One agent on one tool, as a person reads it. */
export type SeatStatus = "ready" | "pending" | "action" | "missing";

export interface SeatRow {
  handle: string;
  name: string;
  avatar: AgentAvatar | null;
  status: SeatStatus;
  /** Who this agent is at the tool, or what is missing, in the engine's words. */
  detail: string;
  /** The engine's step for an app the agent needs a person to make. */
  seat?: SetupSeatState;
  /** The surface key the agent's step is taken on (what the app route is keyed on). */
  toolKey?: string;
  finding?: ReconcileFinding;
}

/** What opening the connect flow is for. */
export type Intent = "connect" | "continue" | "rotate" | "signin" | "settings" | "agents";

/** Who the next move belongs to. */
export type Owner = "you" | "crewlet";

/** What a finding is about, as the page names it: an issue's and a note's alike. */
export interface About {
  /** As the engine names each: an agent's handle, an address, a project. */
  subjects: string[];
  /** The agents among [subjects] the chart has, each by its name. */
  agents: IssueAgent[];
}

/** An advisory on a working tool, with what it is about. */
export type Note = Omit<ReconcileFinding, keyof About> & About;

/** One thing wrong with a tool, and the one control that answers it. */
export interface Issue extends About {
  /** Its surface, kind and subject, which an app's module may find two things under. */
  key: string;
  /** The engine's finding kind, where the issue is one of the loop's findings. */
  kind?: string;
  tone: "danger" | "warning";
  /** What is wrong, as a sentence. */
  problem: string;
  /** What to do about it, as a sentence, when the engine says. */
  remedy?: string;
  owner: Owner;
  /** The control that fixes it here. */
  fix?: { label: string; intent: Intent };
  /** Where the settings hold the key it is about, for the form that replaces it. */
  keyAt?: string;
  /** What the app or its module said, word for word, where `problem` says it in a person's. */
  said?: string;
  /** The connection it is put right at, for what is wrong with the one that this rests on. */
  at?: { key: string; name: string };
  /** Where it is fixed at the vendor, when nothing here can. */
  external?: string;
  surface: string;
  /**
   * An agent's own wait or refusal, which its row on the Agents tab draws
   * with the step's own control; the app's page leaves it there, and the
   * home lists it as something waiting on you.
   */
  seat?: boolean;
}

/** An agent an issue is about, as the chart names it. */
export interface IssueAgent {
  handle: string;
  name: string;
  kind: "agent" | "human";
  avatar: AgentAvatar | null | undefined;
}

/** A seat on the chart, by its handle: its name and kind, or nothing for a handle it does not have. */
export type SeatOf = (handle: string) => Omit<IssueAgent, "handle"> | undefined;

/**
 * What a finding is about.
 *
 * ITS SUBJECT IS AN AGENT ONLY WHEN THE CHART HAS IT. The engine puts a seat's
 * handle there, and also a config path or a phrase ("agents without an app"),
 * so what a finding names is its `subjects` where it lists them, and its
 * subject where that is a seat on the chart.
 */
function aboutOf(f: ReconcileFinding, seatOf: SeatOf): About {
  const subjects = f.subjects ?? (f.subject && seatOf(f.subject) ? [f.subject] : []);
  const agents = subjects.flatMap((handle) => {
    const seat = seatOf(handle);
    return seat ? [{ handle, ...seat }] : [];
  });
  return { subjects, agents };
}

/**
 * Whether the company's own connection to the tool is set but not finished:
 * a block written with something it requires still unanswered (a step at the
 * vendor, a value to paste). Its agents cannot be given access through it yet.
 */
export function connectionUnfinished(tool: Tool): boolean {
  return isUnfinished(tool.sections);
}

const isUnfinished = (sections: Tool["sections"]): boolean =>
  sections.some((s) => s.tool.configured && !s.tool.satisfied);

/** An agent with a step of its own left before it can act on a tool. */
export interface WaitingAgent {
  handle: string;
  name: string;
}

/** The agents the engine says are waiting (`agents_waiting`), once each across the tool's surfaces. */
export function agentsWaiting(tool: Tool): WaitingAgent[] {
  const out = new Map<string, WaitingAgent>();
  for (const { tool: t } of tool.sections) {
    for (const handle of t.agents_waiting) {
      out.set(handle, { handle, name: t.seats?.find((s) => s.handle === handle)?.name || handle });
    }
  }
  return [...out.values()];
}

export interface Tool {
  entry: Entry;
  story: ToolStory;
  configured: boolean;
  state: EntryState;
  action: TileAction;
  bucket: Bucket;
  /** The settings form's sections, for the connect flow. */
  sections: { name: string; tool: SetupToolState }[];
  roster?: SetupToolState | undefined;
  seats: SeatRow[];
  issues: Issue[];
  /** Advisory notes on a working tool (permissions wider than asked, and the like). */
  notes: Note[];
  /** Why the connect flow cannot open, or undefined. */
  blocked?: string | undefined;
  /** Deliveries that reached a seat, counted only where the node read its event log. */
  delivered: number | null;
  /** What to have ready to connect, when the setup listing says: see [haveReadyOf]. */
  haveReady: string[];
}

/** What does a built-in service's work instead. */
export interface ReplacedBy {
  /** How a sentence names it: "Slack", or "a vendor's chat" where nobody named it. */
  name: string;
  /** The connection it is, whose name is its line in the directory. Absent where nobody named it. */
  connection?: string;
}

export interface BuiltInService {
  key: "worklet" | "doclet" | "chat" | "gitlet";
  name: string;
  /**
   * Who makes it, as the directory says beside its name: Crewlet, for Worklet,
   * Doclet, Chatlet and Gitlet.
   */
  vendor?: string;
  /** Whether the engine has said what the company runs: false on a node running no company. */
  known: boolean;
  /** In use here, or run elsewhere (or not at all). */
  on: boolean;
  /**
   * What the service is, whether or not the company uses it: what runs in
   * its place is said once, by the page beneath the header.
   */
  sentence: string;
  /** The app the company runs in this service's place, where it runs one. */
  replacedBy?: ReplacedBy;
  open?: { label: string; path: string[] };
}

/** Everything the page draws, and the gestures it can make. */
export interface Model {
  loading: boolean;
  error: string | null;
  refusal: ComponentProps<typeof QueryState>["refusal"];
  tools: Tool[];
  byKey: Map<string, Tool>;
  /** The modules installed, connected or not. */
  modules: RestResult<ModulesAnswer>;
  /** The `integrations` rows by surface key, for the facts each surface counts. */
  rows: Map<string, IntegrationRow>;
  /** The address vendors deliver to, and whether it is one only this machine reaches. */
  base: { value: string; loopback: boolean } | null;
  /** True when the setup listing was refused: a reader with no Admin. */
  guarded: boolean;
  /** The refusal, when [guarded] — said through `lib/refusal.ts`'s `authorityWords`. */
  refused: RestError | null;
  managed: string | null;
  admin: boolean;
  trafficKnown: boolean;
  trafficSince: string | null;
  avatarOf: (handle: string) => AgentAvatar | null;
  /**
   * Asks for a look at the app now, and ends once its rows hold what that found, or
   * with why there is nothing to wait for.
   */
  check: (tool: Tool) => Promise<CheckRefusal | null>;
  /** The apps being checked, by their own key. */
  checking: ReadonlySet<string>;
  /** What the disconnect dialog needs for one tool. */
  dropFor: (tool: Tool) => DropPlan;
  watch: () => void;
  /** How agents' email stands, which the directory reads beside this: an agent's page doesn't. */
  email?: EmailReading;
}

export interface CheckRefusal {
  words: string;
  /** The app may still be looked at, so the words are over once it has been. */
  running: boolean;
}

export interface DropPlan {
  name: string;
  kinds: string[];
  stuck: string;
  /** What holds it ([stuckOn]), "" where nothing does. */
  stuckOn: "vendor" | "settings" | "";
  /** The disconnect that runs also removes the accounts Crewlet made. */
  removing: boolean;
  /** A person entered a key or a token, which stays under Secrets. */
  keys: boolean;
  /** Set for a connection to an installed module (`DisconnectDialog`'s `module`). */
  module?: { address: boolean; events: boolean; agents?: "gave" | "made" | undefined } | undefined;
}

/**
 * Whose the accounts are that agents have at a module's app: a form that asks
 * for an agent's own secret, or for its sign-in, is a person giving it an
 * account of theirs, and with none the module's program makes it.
 */
function accountsOf(seats: readonly SetupSeatState[]): "gave" | "made" | undefined {
  if (seats.length === 0) return undefined;
  const asks = seats.some((a) =>
    a.requirements.some((r) => r.kind === "secret" || r.kind === "consent"),
  );
  return asks ? "gave" : "made";
}

/** A finding about one agent, read off its subject. */
function seatFindingsOf(issuesSource: ReconcileFinding[]): Map<string, ReconcileFinding> {
  const out = new Map<string, ReconcileFinding>();
  for (const f of issuesSource) {
    if (f.subject && !advisory(f) && !out.has(f.subject)) out.set(f.subject, f);
    for (const s of f.subjects ?? []) if (!advisory(f) && !out.has(s)) out.set(s, f);
  }
  return out;
}

function ownerOf(actor: string | undefined): Owner {
  return actor === "engine" ? "crewlet" : "you";
}

/** What a finding kind is called in a sentence, when the engine sends no detail. */
const KIND_WORDS: Record<string, string> = {
  credential_rejected: "The key Crewlet holds was refused",
  credential_expiring: "The key Crewlet holds expires soon",
  credential_missing: "A key is missing",
  approval_required: "Something is waiting on a person",
  ingress_blocked: "Deliveries cannot reach this engine",
  ingress_pending: "Deliveries are being set up",
  identity_failed: "An agent's account could not be made",
  identity_pending: "An agent's account is not in line yet",
  grant_short: "An agent has less access than it needs",
};

/** The same of what somebody signed in for. */
const SIGN_IN_WORDS: Record<string, string> = {
  credential_rejected: "The company's sign-in was refused",
  credential_expiring: "The company's sign-in ends soon",
  credential_missing: "Nobody is signed in for the company",
  grant_short: "The company's sign-in allows too little",
};

/** The control a finding of `key` has on its own page, or undefined where none there answers it. */
function fixOf(
  key: string,
  f: ReconcileFinding,
  answer: CredentialFix | null,
  asked: readonly SetupRequirement[],
): Issue["fix"] {
  if (answer?.by === "key") return { label: "Replace key", intent: "rotate" };
  // WHAT COMES BEFORE A SIGN-IN IS SAID BESIDE ITS BUTTON, which is where this leads.
  if (answer)
    return {
      label: f.kind === "credential_missing" ? "Sign in" : "Sign in again",
      intent: "signin",
    };
  if (f.kind === "credential_missing" && !f.subject)
    return { label: "Add the key", intent: "continue" };
  // A NO TO WHAT THE FORM HOLDS where no key is what was refused, and the vendor has no page for it.
  const about = f.subject === `integrations.${key}` && ROTATE_FINDINGS.has(f.kind);
  return about && asked.length > 0 && !f.action_url
    ? { label: "Open settings", intent: "settings" }
    : undefined;
}

/**
 * Whether a finding is one for a person to act on, and so an issue; what is not is a note.
 *
 * A CREDENTIAL ABOUT TO END IS ONE though it works today and its phase is `ready`: it has a
 * date, and the engine says of the tool that it needs a person (`integration.Rollup`).
 */
const isIssue = (f: ReconcileFinding): boolean => !advisory(f) || f.kind === "credential_expiring";

/**
 * The issues a tool raises, each with its fix: the reconcile loop's own
 * findings in the engine's own words ([isIssue]), each paired with the
 * one control that answers it.
 *
 * A FIX IS OFFERED ONLY WHERE ONE CONTROL HERE ANSWERS THE FINDING: a key to
 * replace or add, or a sign-in. A wait on a person has its control on the
 * agent's own row (the engine marks it `seat`), and one at the vendor its link;
 * "Create app" was offered for every wait at a code host, a permission to
 * accept included, and opened the settings form.
 */
function issuesOf(
  entry: Entry,
  present: ReturnType<typeof presentSurfaces>,
  state: EntryState,
  seatOf: SeatOf,
  asked: readonly SetupRequirement[],
  unfinished: boolean,
  base: Issue["at"],
): Issue[] {
  const out: Issue[] = [];
  for (const p of present) {
    out.push(...surfaceIssues(p));
    for (const f of p.row.reconcile?.findings ?? []) {
      if (!isIssue(f)) continue;
      const owner = ownerOf(f.actor ?? p.row.reconcile?.actor);
      const at = base && f.subject === `integrations.${base.key}` ? base : undefined;
      const answer = credentialFix(p.surface.key, f, asked);
      out.push({
        key: `${p.surface.key}:${f.kind}:${f.subject ?? ""}`,
        kind: f.kind,
        tone: f.phase === "unconfigured" || f.kind === "credential_rejected" ? "danger" : "warning",
        problem: asSentence(
          f.detail ||
            (f.kind === "credential_rejected" ? (p.row.reconcile?.detail ?? "") : "") ||
            (answer?.by === "signin" ? SIGN_IN_WORDS : KIND_WORDS)[f.kind] ||
            f.kind.replace(/_/g, " "),
        ),
        remedy:
          (f.remedy ? asSentence(f.remedy) : undefined) ??
          (f.kind === "credential_rejected" && answer?.by === "key"
            ? `Make a new key at ${entry.name}, then paste it here. Nothing else changes.`
            : undefined),
        owner,
        fix: at ? undefined : fixOf(p.surface.key, f, answer, asked),
        // A FINDING ABOUT ONE KEY AMONG SEVERAL names the setting that holds it.
        ...(answer?.by === "key" && answer.row ? { keyAt: answer.row.config_path } : {}),
        ...(at ? { at } : {}),
        external: f.action_url || undefined,
        ...aboutOf(f, seatOf),
        surface: p.surface.name,
        ...(f.seat ? { seat: true } : {}),
      });
    }
  }
  // THE ROLL-UP'S OWN REASON, where it owes something no finding states: with no way on
  // where the setup is finished, since nothing here says what is owed.
  if (out.length === 0 && state.reason && !state.busy && state.tone === "warning") {
    out.push({
      key: `${entry.key}:rollup`,
      tone: "warning",
      problem: asSentence(state.reason),
      owner: "you",
      fix: unfinished ? { label: "Finish setup", intent: "continue" } : undefined,
      subjects: [],
      agents: [],
      surface: entry.name,
    });
  }
  return out;
}

/**
 * What one surface reports beside the loop's findings: the facts its row
 * states about its own edge, each a FALSE and never a missing value, since
 * every one of these fields is three-valued and `null` is "nothing here can
 * say". A finding the loop raised about the same edge says it in the loop's
 * own words, so the row's fact is not said twice.
 */
function surfaceIssues(p: ReturnType<typeof presentSurfaces>[number]): Issue[] {
  const { row, surface } = p;
  const kinds = new Set((row.reconcile?.findings ?? []).map((f) => f.kind));
  const ingress = [...kinds].some((k) => k.startsWith("ingress_"));
  const out: Issue[] = [];
  const add = (kind: string, issue: Omit<Issue, "key" | "subjects" | "agents" | "surface">) =>
    out.push({
      key: `${surface.key}:${kind}`,
      subjects: [],
      agents: [],
      surface: surface.name,
      ...issue,
    });
  if (row.secret_usable === false && !kinds.has("credential_missing")) {
    add("secret", {
      tone: "danger",
      problem: `A secret ${surface.name} needs is not set, so its deliveries are refused.`,
      owner: "you",
      fix: { label: "Finish setup", intent: "continue" },
    });
  }
  if (row.endpoint_current === false && !ingress) {
    add("endpoint", {
      tone: "warning",
      problem: `${surface.name} delivers to an old address, so its deliveries are lost.`,
      remedy: `Set the address at ${surface.name} to the engine's, at the foot of the list.`,
      owner: "you",
    });
  }
  // ROUTED IS A FACT ABOUT THE RUNNING ENGINE, not a setting: whether
  // anything here turns this app's deliveries into work for a seat. So it is
  // said with no remedy and no control, since no field in the form moves it.
  if (row.routes === false) {
    add("routes", {
      tone: "warning",
      problem: `${surface.name} deliveries arrive but reach no agent.`,
      owner: "you",
    });
  }
  // A DISCONNECT THE COMPANY'S SETTINGS HOLD is the person's to move, and is
  // said in words: the engine's fault is a list of setting paths, which drawn
  // whole was a wall of them on the card, and "the last check failed" blamed a
  // check. Disconnect opens with the settings it names.
  const heldBySettings =
    row.reconcile?.disconnecting && row.reconcile.teardown_held_by === "settings";
  if (heldBySettings) {
    add("teardown", {
      tone: "warning",
      problem: `Disconnecting ${surface.name} is held: the company's settings refused the change that removes it.`,
      remedy: "Open Disconnect to see the settings it names, change them, and disconnect again.",
      owner: "you",
    });
  }
  // A PASS THAT FAILED WITH NOTHING TO SHOW FOR IT is still a failed pass: the
  // loop tries again on its own, so the next move is Crewlet's. Where the engine
  // knows what the fault comes to, that is the problem and the fault its detail,
  // as it is of a disconnect in any case: no check failed there.
  const { last_error: fault, last_problem: plain } = row.reconcile ?? {};
  if (fault && kinds.size === 0 && !heldBySettings) {
    const told =
      plain ||
      (row.reconcile?.disconnecting ? `Disconnecting ${surface.name} hasn’t finished yet` : "");
    add("pass", {
      tone: "warning",
      problem: asSentence(told || `The last check of ${surface.name} failed: ${fault}`),
      ...(told ? { remedy: "Crewlet tries again by itself.", said: fault } : {}),
      owner: "crewlet",
    });
  }
  return out;
}

function bucketOf(present: Present[], state: EntryState, issues: Issue[]): Bucket {
  if (present.length === 0) return "available";
  // BEING TAKEN AWAY IS NOT BEING SET UP: a key is given back only once this word
  // is gone. One the settings hold waits for a person instead.
  const leaving = present.some(
    ({ row }) => row.reconcile?.disconnecting && row.reconcile.teardown_held_by !== "settings",
  );
  if (leaving) return "leaving";
  if (issues.some((i) => i.owner === "you")) return "attention";
  // NOTHING IS BEING SET UP while the app gives no answer: Crewlet asks again.
  if (present.some(({ row }) => row.reconcile?.unreached)) return "away";
  if (state.unused) return "unused";
  if (!state.busy && state.tone !== "warning") return "ready";
  // WITH NO ISSUE this is the engine saying that a person has to act and not for what: it
  // still asks for one, and the sidebar counts it.
  if (issues.length === 0 && !state.busy) return "attention";
  // SET UP ONCE, what Crewlet is at now is no setup.
  return present.some(({ row }) => row.reconcile?.settled_at) ? "retrying" : "working";
}

function seatRowsOf(
  roster: SetupToolState | undefined,
  findings: Map<string, ReconcileFinding>,
  avatarOf: (h: string) => AgentAvatar | null,
): SeatRow[] {
  return (roster?.seats ?? []).map((seat) => {
    const finding = findings.get(seat.handle);
    let status: SeatStatus = seat.satisfied ? "ready" : "missing";
    if (finding) status = finding.actor === "engine" ? "pending" : "action";
    return {
      handle: seat.handle,
      name: seat.name || seat.handle,
      avatar: avatarOf(seat.handle),
      status,
      // A FINDING IS A CLAUSE, made a sentence; THE SEAT'S DETAIL IS A VALUE
      // (the repositories an app reaches, an account's address), printed as
      // the engine sent it, since capitalised it would name another repository.
      detail: finding?.detail
        ? asSentence(finding.detail)
        : seat.detail || (status === "ready" ? "Set up" : "Nothing set up for this agent yet"),
      seat,
      toolKey: roster?.key,
      finding,
    };
  });
}

/**
 * The built-in services, from the engine's projection (everybody's), with the
 * vendor's app in one's place named by the `viewer` answer, which tells it to a
 * reader holding that service.
 */
export function useBuiltIns(): BuiltInService[] {
  const backends = useBackends();
  const { chatVendor, trackerVendor, knowledgeVendor } = useViewer();
  return useMemo(
    () => builtIns(backends, { chatVendor, trackerVendor, knowledgeVendor }),
    [backends, chatVendor, trackerVendor, knowledgeVendor],
  );
}

/** A node running no company has nothing to say about any service. */
const NO_COMPANY = "This node runs no company yet.";

/**
 * Crewlet's own services, from what the engine said the company runs. Until it
 * has said (a node running no company), each says so rather than guessing
 * either way.
 */
export function builtIns(
  backends: OrgServices | null,
  {
    chatVendor,
    trackerVendor,
    knowledgeVendor,
  }: Pick<ViewerState, "chatVendor" | "trackerVendor" | "knowledgeVendor">,
): BuiltInService[] {
  const tracker = backends?.tracker;
  const knowledge = backends?.knowledge;
  const chat = backends?.chat;
  const code = backends?.code;
  return [
    {
      key: "worklet",
      name: SERVICE_NAMES.tracker,
      vendor: "Crewlet",
      known: tracker !== undefined,
      on: tracker === "worklet",
      sentence: tracker === undefined ? NO_COMPANY : "Projects, tasks, your inbox and My work.",
      ...(tracker === "vendor"
        ? {
            replacedBy: {
              name: trackerVendorName(trackerVendor),
              ...(trackerVendor && { connection: trackerVendor.name }),
            },
          }
        : {}),
      ...(tracker === "worklet" ? { open: openService("worklet", "Open Worklet") } : {}),
    },
    {
      key: "doclet",
      name: SERVICE_NAMES.knowledge,
      vendor: "Crewlet",
      known: knowledge !== undefined,
      on: knowledge === "doclet",
      sentence: knowledge === undefined ? NO_COMPANY : "Spaces and pages and agent skills.",
      ...(knowledge === "vendor"
        ? {
            replacedBy: {
              name: knowledgeVendorName(knowledgeVendor),
              ...(knowledgeVendor && { connection: knowledgeVendor.name }),
            },
          }
        : {}),
      ...(knowledge === "doclet" ? { open: openService("doclet", "Open Doclet") } : {}),
    },
    {
      key: "chat",
      name: "Chatlet",
      vendor: "Crewlet",
      known: chat !== undefined,
      on: chat === "chatlet",
      sentence:
        chat === undefined ? NO_COMPANY : "Rooms, threads and direct messages with your agents.",
      ...(chat === "vendor"
        ? // A vendor nobody named is still a vendor's chat, with no line to open.
          {
            replacedBy: {
              name: chatVendorName(chatVendor),
              ...(chatVendor && { connection: chatVendor.name }),
            },
          }
        : {}),
      ...(chat === "chatlet" ? { open: openService("chatlet", "Open Chatlet") } : {}),
    },
    {
      // NOTHING IS EVER IN GITLET'S PLACE: a company's repositories on GitHub
      // or GitLab are integrations its seats call, never a host the engine
      // runs instead (`contract/services.ts`), so Gitlet off names no
      // replacement, whatever else the company connects.
      key: "gitlet",
      name: SERVICE_NAMES.code,
      vendor: "Crewlet",
      known: code !== undefined,
      on: code === "gitlet",
      sentence:
        code === undefined
          ? NO_COMPANY
          : "Git repositories, their changes and checks, hosted here.",
      ...(code === "gitlet" ? { open: openService("gitlet", "Open Gitlet") } : {}),
    },
  ];
}

/**
 * The way into a service built into Crewlet: its workspace's own landing, as
 * the sidebar's row opens it (`app/nav.ts`), so Open Chatlet lands on Activity
 * as the row does.
 */
function openService(key: Workspace, label: string): { label: string; path: string[] } {
  return { label, path: workspaceRow(key)?.path ?? [key] };
}

/** What a tool's derivation reads: the two answers, and the chart. */
export interface ToolInputs {
  /** The `integrations` rows by surface key. */
  rows: Map<string, IntegrationRow>;
  /** The engine's roll-up of every tool. */
  rollups: IntegrationTool[] | undefined;
  /** The setup listing's tools by surface key. */
  setup: Map<string, SetupToolState>;
  /** The setup listing was refused. */
  guarded: boolean;
  trafficKnown: boolean;
  /** A handle's seat on the chart, or nothing for one it does not have. */
  seatOf: SeatOf;
  avatarOf: (handle: string) => AgentAvatar | null;
}

/**
 * What a connect asks for, each field by its label, and no label said twice:
 * several connections ask the same question once each.
 */
export function haveReadyOf(reqs: SetupRequirement[]): string[] {
  return [...new Set(reqs.map((r) => r.label))];
}

/** One tool, as a person reads it, from what the engine said about it. */
export function deriveTool(entry: Entry, what: ToolInputs): Tool {
  const present = presentSurfaces(entry, what.rows);
  const configured = present.length > 0;
  const sections = sectionsFor(entry, what.setup);
  const setupTools = sections.map((s) => s.tool);
  const state = entryState(entry, what.rows, what.rollups);
  const credentials = credentialFindings(
    present,
    setupTools.flatMap((t) => t.requirements),
  );
  const action = actionFor(state, setupTools, configured, credentials, what.guarded);
  const restsOn = entry.module?.base;
  const issues = configured
    ? issuesOf(
        entry,
        present,
        state,
        what.seatOf,
        setupTools.flatMap((t) => t.requirements),
        isUnfinished(sections),
        restsOn ? { key: restsOn, name: what.rows.get(restsOn)?.title ?? restsOn } : undefined,
      )
    : [];
  const roster = rosterOf(setupTools);
  const findings = seatFindingsOf(present.flatMap((p) => p.row.reconcile?.findings ?? []));
  const haveReady = haveReadyOf(
    sections.flatMap((s) => splitFields(s.tool.requirements, () => "").connect),
  );
  return {
    entry,
    story: STORIES[entry.key] ?? { does: [], identity: "" },
    configured,
    state,
    action,
    bucket: bucketOf(present, state, issues),
    sections,
    roster,
    seats: seatRowsOf(roster, findings, what.avatarOf),
    issues,
    notes: present.flatMap((p) =>
      (p.row.reconcile?.findings ?? [])
        .filter((f) => !isIssue(f))
        .map((f) => ({ ...f, ...aboutOf(f, what.seatOf) })),
    ),
    blocked: formBlocked(sections, what.guarded),
    delivered: what.trafficKnown ? total(present, (r) => r.inbound) : null,
    haveReady,
  };
}

export function useIntegrations(): Model {
  const viewer = useViewer();
  const managed = useManagedConfig();
  const org = useOrg();
  const index = useMemo(() => indexOrg(org), [org]);
  const avatarOf = useCallback(
    (handle: string) => index.byHandle.get(handle)?.avatar ?? null,
    [index],
  );
  const seatOf = useCallback<SeatOf>(
    (handle) => {
      const seat = index.byHandle.get(handle);
      return seat ? { name: seat.name, kind: seat.kind, avatar: seat.avatar } : undefined;
    },
    [index],
  );
  const [settling, setSettling] = useState(false);
  const [checking, setChecking] = useState<ReadonlySet<string>>(new Set<string>());
  const read = useQuery("integrations", undefined, {
    // A CHECK IS FOLLOWED AS A SYNC IS, for as long as it takes.
    pollMs: checking.size > 0 ? SYNC_POLL_MS : settling ? 4_000 : 60_000,
    refetchOnFocus: true,
  });
  const { loading, error, refusal, refetch } = read;
  // AN UNCHANGED RE-READ IS THE SAME READING, so no tool is derived again for it.
  const data = useStableValue(read.data);
  const setup = useSetup();
  const modules = useInstalled(viewer.admin);
  const reloadModules = modules.reload;
  const installed = useStableValue(modules.data);
  const { watching, watch } = useRecheck(
    useCallback(() => {
      refetch();
      setup.reload();
      void reloadModules({ quiet: true });
    }, [refetch, setup, reloadModules]),
  );
  const rows = useMemo(
    () => new Map((data?.integrations ?? []).map((r) => [r.key, r] as [string, IntegrationRow])),
    [data],
  );
  const moving = [...rows.values()].some((r) => IN_FLIGHT.has(r.reconcile?.phase ?? ""));
  useEffect(() => setSettling(moving || watching), [moving, watching]);
  const trafficKnown = data?.traffic_known ?? false;

  const tools = useMemo<Tool[]>(
    () =>
      [...CATALOG, ...moduleEntries(rows, setup.byKey, installed?.modules)].map((entry) =>
        deriveTool(entry, {
          rows,
          rollups: data?.tools,
          setup: setup.byKey,
          guarded: setup.guarded,
          trafficKnown,
          seatOf,
          avatarOf,
        }),
      ),
    [rows, data, installed, setup.byKey, setup.guarded, trafficKnown, avatarOf, seatOf],
  );
  const byKey = useMemo(() => new Map(tools.map((t) => [t.entry.key, t])), [tools]);

  const looked = useLooked(rows);
  const check = useCallback(
    async (tool: Tool): Promise<CheckRefusal | null> => {
      // ONLY A SURFACE THAT RUNS A PASS: the route answers 409 for one that
      // does not, which is no answer to "look".
      const kinds = tool.entry.surfaces
        .filter((s) => setup.byKey.get(s.key)?.can_provision)
        .map((s) => s.key);
      setChecking((now) => new Set(now).add(tool.entry.key));
      const looks: Promise<boolean>[] = [];
      let refused: CheckRefusal | null = null;
      try {
        for (const kind of kinds) {
          const asked = (await rest.post(
            `/setup/integrations/${pathSegment(kind)}/check`,
          )) as SetupCheckAsked;
          looks.push(looked(kind, asked.since));
        }
      } catch (err) {
        refused = {
          // WHO ANSWERED, where the engine did not ([RestError.unanswered]).
          words:
            err instanceof RestError && !err.unanswered
              ? err.detail || err.sentence || "Refused."
              : refusalText(err),
          running: err instanceof RestError && err.unanswered,
        };
      }
      try {
        const ends = await Promise.all(looks);
        if (refused || ends.every(Boolean)) return refused;
        return {
          words: `This check didn’t finish. Crewlet looks at ${tool.entry.name} again by itself.`,
          running: true,
        };
      } finally {
        setChecking((now) => new Set([...now].filter((key) => key !== tool.entry.key)));
        // THE FORM'S HALF AND THE MODULES ARE READ AGAIN TOO, which the look may have
        // moved, and the rows of a check that was refused.
        watch();
      }
    },
    [setup.byKey, looked, watch],
  );

  const dropFor = useCallback(
    (tool: Tool): DropPlan => ({
      name: tool.entry.name,
      kinds: disconnectOrder(tool.entry, rows, tool.sections),
      stuck: stuckDisconnecting(tool.entry, rows),
      stuckOn: stuckOn(tool.entry, rows),
      removing: tool.entry.surfaces.some((s) => rows.get(s.key)?.reconcile?.remove_seats === true),
      keys: tool.sections.some((s) =>
        s.tool.requirements.some((r) => r.kind === "secret" && r.present),
      ),
      module: tool.entry.module && {
        address: tool.sections.some(
          (s) => !!s.tool.public_url || s.tool.seats?.some((a) => a.enrolled && !!a.public_url),
        ),
        // ONLY WHERE THE ENGINE NAMES A PATH, never where this node can't say.
        events: tool.entry.surfaces.some((s) => !!rows.get(s.key)?.inbound_path),
        agents: accountsOf(tool.sections.flatMap((s) => s.tool.seats ?? [])),
      },
    }),
    [rows],
  );

  return {
    // LOADING IS THE FIRST ANSWER ONLY. A re-read after a write sets the
    // setup half loading again, and a page that blanked to a skeleton then
    // unmounted the connect flow somebody was in the middle of.
    loading: (loading && !data) || (setup.loading && setup.byKey.size === 0 && !setup.guarded),
    error,
    refusal,
    tools,
    byKey,
    modules,
    rows,
    base: setup.base ? { value: setup.base.value, loopback: setup.base.loopback === true } : null,
    guarded: setup.guarded,
    refused: setup.refused,
    managed,
    admin: viewer.admin,
    trafficKnown,
    trafficSince: data?.traffic_since ?? null,
    avatarOf,
    check,
    checking,
    dropFor,
    watch,
  };
}

/** The tool a route segment names: its own key, or any surface it covers. */
export function toolFor(model: Model, kind: string | undefined): Tool | undefined {
  if (!kind) return undefined;
  return model.tools.find(
    (t) => t.entry.key === kind || t.entry.surfaces.some((s) => s.key === kind),
  );
}
