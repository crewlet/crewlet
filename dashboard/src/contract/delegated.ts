/**
 * Delegated decisions (ADR-0125): a request that waits on a person, decided
 * by an agent seat the company names, within rules the engine enforces.
 *
 * The shapes here are the engine's: a held call's `delegation` on its run's
 * row (`queries.delegationOf`), and the `delegated_decisions` answer
 * (`queries.delegatedDecisions`), the rules, the limits and what delegates
 * decided. Every word a delegate wrote (a reason, a finding) is a model's text
 * and is drawn as plain text, never as Markdown.
 */

import type { LimitsAnswer } from "./limits.ts";

/**
 * What a request is for: its act, set by the engine from the structured data
 * that made it (`delegated.Kind`): a command on a server, a merge of one
 * change, a deploy of one commit, an integration's spend, public post
 * or account administration, which an administrator alone decides, or
 * `other`. The last four are never delegated.
 * CLOSED: the engine sends only the acts it declares and a gate holds this
 * list to `delegated.Kinds()`; a reader still says an act it does not know as
 * written.
 */
export type DelegatedAct =
  "ssh_operate" | "pr_merge" | "deploy" | "spend" | "public_post" | "account_admin" | "other";

/** A delegate's answer, or what a request's answers came to (`delegated.Verdict`). */
export type DelegatedVerdict = "allow" | "escalate" | "deny";

/** How sure a delegate is of its verdict (`delegated.Confidence`). */
export type DelegatedConfidence = "high" | "low";

/** One delegate's answer to a held call, in the order given (`sandbox.HeldVerdict`). */
interface HeldDelegateAnswer {
  /** The delegate seat, by handle. */
  by: string;
  verdict: DelegatedVerdict;
  confidence: DelegatedConfidence;
  /** The delegate's own words: a model's, drawn as plain text. */
  reason: string;
  /** What it found, most serious first, as the delegate gave them. */
  findings: string[];
  /**
   * The two above are left out for this reader: what a delegate wrote of a
   * command for a server is shown to whoever may answer the call.
   */
  words_withheld: boolean;
  at: string;
}

/** Why a delegated call went to people (`sandbox.HeldEscalation`). */
interface HeldEscalation {
  /** The engine's closed words for why it overruled or made the outcome. */
  overruled: string[];
  /** The engine's sentences for the people it is put to. */
  engine: string[];
  at: string;
}

/**
 * A held call's delegation: the rule that routed it, its delegates, their
 * answers so far, and, once it reached people, why. A call whose
 * `escalated` is null waits on its delegates and is put to nobody.
 */
export interface HeldDelegation {
  /** The rule's 1-based number, as it stood when the call was held. */
  rule: number;
  /** One delegate seat, or a panel of two that must both allow. */
  delegates: string[];
  given: HeldDelegateAnswer[];
  escalated: HeldEscalation | null;
}

/** One rule of the company document's `delegated_decisions` block, as the read numbers it. */
export interface DelegatedRule {
  rule: number;
  kinds: DelegatedAct[];
  delegates: string[];
  escalate_to: string[];
  /** One decision in this many is shown for a spot-check after the fact. */
  sample_one_in: number;
  /**
   * Repository path globs a merge or a deploy touching one goes to people
   * for, beside the engine's built-in list; empty for none.
   */
  always_escalate_paths: string[];
  /**
   * The checks the rule requires on a repository's branch, beside what its
   * branch protection requires; empty for none.
   */
  required_checks: DelegatedRequiredChecks[];
}

/**
 * The checks one rule requires on one repository's branch: each passes only
 * where it succeeded on the commit decided.
 */
export interface DelegatedRequiredChecks {
  /** The repository, as owner/name, with any groups between the two. */
  repo: string;
  branch: string;
  /** The checks' names, as the code host shows them. */
  checks: string[];
}

/** Who gave a verdict (`accessdomain.VerdictBy`). */
type DelegatedGiver = "agent" | "person" | "engine";

/** The path a verdict was given on (`accessdomain.VerdictThrough`). */
type DelegatedPath = "delegation" | "decision";

/** One verdict on a delegated request, as the access log records it. */
export interface DelegatedVerdictRow {
  request: string;
  kind: DelegatedAct;
  /** The rule that routed it, 0 for a person's approval through a decision. */
  rule: number;
  /** The seat whose request it is. */
  seat: string;
  /** The delegate's or the approving person's seat, "" for the engine. */
  by: string;
  by_kind: DelegatedGiver;
  through: DelegatedPath;
  /** What a delegate answered, "" for anybody else. */
  asked: DelegatedVerdict | "";
  /** How sure a delegate was, "" for anybody else. */
  confidence: DelegatedConfidence | "";
  /** What took effect. */
  verdict: DelegatedVerdict;
  /** The engine's closed words for why it changed or made the verdict. */
  overruled: string[];
  /** Chosen for a person's spot-check after the fact. */
  sampled: boolean;
  /** The server, for an `ssh_operate`; "" for a merge or a deploy. */
  host: string;
  /** The work item the request is on, "" where none. */
  item: string;
  at: string;
  /**
   * What was decided, in clear: a command, a merge or a deploy. Absent where
   * it did not open on this node, and a command for a server for a reader who
   * may not read the servers' audit.
   */
  subject?: string;
  /** The giver's words. Absent where `subject` is. */
  reason?: string;
  findings?: string[];
  /** Why what was decided is not shown, where it is not. */
  subject_unopened?: string;
}

/**
 * `GET /delegated-decisions?day=`: the rules, the limits, what delegates
 * decided on one company day (the digest), and the spot-checks and flagged
 * denials of the week before. Admitted for an administrator and the people a
 * rule names in `escalate_to`; refused for everybody else.
 */
export interface DelegatedDecisionsAnswer {
  enabled: boolean;
  rules: DelegatedRule[];
  /**
   * The limits the engine holds every delegate to, whatever a delegate
   * answers: the deadline and the two hourly caps, each a row of the
   * `limits` shape (group `delegated`), the document's value or the default,
   * with the range a change is held to.
   */
  limits: LimitsAnswer["limits"];
  /** The spot-check rate a rule may set (`sample_one_in`), and the engine's default. */
  sample: { default: number; min: number; max: number };
  /** The company day the digest covers, `2026-11-09`. */
  day: string;
  since: string;
  until: string;
  /**
   * False for the company day still running (`day=today`): `decided` is what
   * was decided on it so far, and grows until the day ends.
   */
  complete: boolean;
  decided: DelegatedVerdictRow[];
  /** The log holds more than the page for that day. */
  decided_more: boolean;
  spot_checks: DelegatedVerdictRow[];
  spot_checks_more: boolean;
  /** Denials a delegate gave with high confidence: what it judged harmful. */
  flagged: DelegatedVerdictRow[];
  flagged_more: boolean;
}

/**
 * `GET /delegated-decisions/repositories`: the company's repositories at its code hosts
 * an agent's app covers, which a rule's required checks name. An
 * administrator's.
 */
export interface DelegatedRepositoriesAnswer {
  /** False for a company that has none. */
  connected: boolean;
  repos: DelegatedRepository[];
  /** Why nothing could be listed, where it could not; a name can still be typed. */
  unread?: string;
}

/** One repository a rule can name. */
export interface DelegatedRepository {
  /** As owner/name, with any groups between the two. */
  repo: string;
  default_branch: string;
  archived: boolean;
}

/** `GET /delegated-decisions/branches?repo=`: one repository's branches. */
export interface DelegatedBranchesAnswer {
  repo: string;
  branches: string[];
  /** There are more branches than were read; one past them is typed. */
  more: boolean;
  unread?: string;
}

/**
 * `GET /delegated-decisions/checks?repo=&branch=`: the check names on the
 * branch's newest commit a rule can require, none an agent's own app reported.
 */
export interface DelegatedChecksAnswer {
  repo: string;
  branch: string;
  checks: string[];
  unread?: string;
}
