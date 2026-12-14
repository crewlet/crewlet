/**
 * A person's control of a seat's browser, kept for one launch whatever panels
 * show it: the take, its renewals, letting go and the hand-back, each answer
 * read as the routes' reference has it (docs/reference/api-endpoints.md,
 * `PUT /executors/{turn_id}/browser/control` and the two routes after it).
 *
 * # One store a launch, at module level
 *
 * Three places draw a launch's panel, each with its own watch, and a release
 * must outlive the panel that asked for it, so [controlOf] keeps one store a
 * launch at module level, fed each view's `control` by whichever panel shows
 * it ([ControlStore.viewed]). A store nothing shows and nothing is left to
 * send for is forgotten, so a panel shown again starts afresh.
 *
 * # A take is one gesture
 *
 * Each confirm mints a take, which the engine answers for one hold: asked
 * again, the same take, after a wait its refusal named, or on the backoff
 * where its answer was lost, it is `202` at the same epoch while that hold
 * lasts. Its answer is waited a third of the hold ([TAKE_TIMEOUT_MS]), so a
 * take whose answer stalls is asked again inside the hold it may have
 * marked. Once the hold the engine marked answered for it has ended, its
 * `202` lost or its only answer a `503` after the mark, the take asked again
 * is `409 control_not_held`: spent, it is not asked again and ends `missed`,
 * worded as a hold this page never heard of, never as one the person had
 * (`words.ts`), and the next Take mints a new take. Any other refusal naming
 * no wait ends the take too: a `401` signed out, the rest shown beside Take,
 * a `403` and a `409 not_running` or `no_browser` among them, which the
 * engine answers before its store, so they end no hold this page heard of.
 *
 * # Held is the view's word
 *
 * A take's `202` begins a hold its box has yet to play. The store is `held`
 * once a view says `held` at the take's own epoch, never on `you`, which marks
 * the person in every tab. A held store whose view says anything else (no
 * control, `free`, `taking` or another epoch) is suspended: it renews at once,
 * so an end shows within a round trip, goes on renewing, and offers Let go.
 *
 * # The lease is counted on this page's clock
 *
 * Every figure is the `202`'s: only the wait for a take's answer, before
 * any, reads the contract's copy of the lease. A renewal goes every
 * `renew_every_ms`, visible or not, one at a time, and at once as the store
 * suspends and as the page comes into view, unless a wait a refusal named
 * still runs; each may take `renew_every_ms`, since the transport's default
 * equals the lease and a renewal stuck that long would outlive it. The lease
 * runs `ttl_ms` from the SEND of the last `PUT` answered, the safe side of the
 * store's clock: a failed renewal is asked again on the wait its refusal
 * named or [backoffMs], never past it, and past it the store ends `lapsed`
 * and lets go once, best-effort. A wait named past the lease's end is that
 * end, now: no renewal it allows lands in time, so the store ends `lapsed`
 * and lets go, once no hand-back still asked may end the hold first.
 *
 * # A 503 naming no wait is asked again, inside the lease
 *
 * A renewal or a release the engine refused `503` naming no wait is asked
 * again on the backoff, where the dashboard asks nothing else again
 * (docs/reference/dashboard-design.md, "A retry is the engine's to
 * schedule"): such a node cannot answer it, but another may, as a dial of the
 * socket may, the lease bounds the tries, and stopping would leave the hold to
 * lapse. A take and a hand-back so refused are shown, for the person to ask
 * again.
 *
 * # A 429 waits a second at least
 *
 * The take, the renewal, the hand-back, the release and the outbox's batches
 * (`outbox.ts`) read the wait a refusal names one way ([namedWaitMs]): a
 * `429`'s is never under a second ([THROTTLED_MIN_MS]), as the dashboard
 * waits every `429`, so one a proxy wrote naming zero is not asked again at
 * once, nor one naming no wait on a backoff, whose first steps are shorter.
 *
 * # Letting go is asked until it is answered
 *
 * Cancel, Let go and the last panel going end the hold at once, and its
 * `DELETE` is asked again after a wait its refusal names, or on the backoff,
 * until the engine answers it otherwise, names a wait past the lease, or the
 * lease has run out: a release dropped would hold the agent off for the rest
 * of the lease, and record `lapsed` where the person let go. The lease is the
 * last renewal answered, even after the let-go. A take cancelled before its
 * `202` is let go once its epoch is known; its answer lost, it is asked again
 * once, since a take that landed unanswered is let go by nobody else, and
 * answered that its hold has ended, nothing is left to let go. One the engine
 * refused is not asked again. Its `503` lets go of any hold the take wrote,
 * leaving one to lapse only where the coordination store can end nothing; and
 * a take refused before it wrote anything, as `Retry-After: 2` is, would take
 * the browser anew if asked again. A take confirmed while an earlier one is
 * still being let go waits for it, or the engine would refuse it as the
 * person's own hold.
 *
 * # The hand-back
 *
 * Renewals go on until the hand-back is answered. It is asked again with the
 * same body on the wait its refusal names or, its answer lost, on the
 * backoff, within one lease (`ttl_ms`) of the press: the seat's holder reads
 * the hold within a lease, so past one its refusal waits on its store or its
 * build, not on time, and the person decides again. Each try is given what is
 * left of that lease, and none starts with less than `renew_every_ms` left,
 * as long as a renewal is given, since the engine carries out a try cut
 * shorter all the same, leaving its answer lost. A refusal that ends the hold
 * says what became of the note; any other, and the lease running out, shows
 * the last refusal and returns to the hold. A last try whose answer was lost
 * may have landed, so its note's fate stays open: an end found later says it
 * is unknown.
 *
 * # What the person's input tells the store
 *
 * The outbox (`outbox.ts`) reads the hold and the newest view's boot, and
 * says what became of the person's input: each batch the box queued starts
 * the idle clock again ([ControlStore.queued]); a refusal only an end of the
 * hold makes ends it as a renewal's would ([ControlStore.inputRefused]); and
 * one only a renewal can judge renews at once, input waiting until a renewal
 * sent since is answered ([ControlStore.recheck]).
 *
 * # The last panel, and the page
 *
 * Panels count themselves in ([ControlStore.retain]); with none left, the
 * store lets go, judged again a microtask later so a panel moved within one
 * commit keeps control. Only a hand-back's try in flight is let finish, for
 * its note, and the store judges again as it settles: nothing is asked again
 * for a store nothing shows. As the page goes (`pagehide`), each hold is let
 * go by one request that outlives the page, or a hand-back asked again that
 * way, and each release still asking is asked once more so; a page restored
 * from the back-forward cache holds no take.
 */

import {
  BROWSER_CONTROL_ENDS,
  BROWSER_CONTROL_TTL_MS,
  BROWSER_NOTE_DELIVERIES,
  BROWSER_NOTE_MAX_CHARS,
  type BROWSER_HAND_BACK_RESULTS,
} from "~/contract/browser.ts";
import { layoutOpID } from "~/protocol/gate.ts";
import { pathSegment, rest, RestError, unreadAnswer } from "~/protocol/rest.ts";
import { retryAfterMs, throttledWaitMs } from "~/protocol/retry.ts";
import type {
  BrowserControl,
  BrowserControlTaken,
  BrowserHandBack,
  BrowserHandedBack,
} from "~/protocol/types.ts";
import { endedWords, type ControlEnd, type NoteFate } from "./words.ts";

/** What a person says of what they did as they hand the browser back. */
export type HandBackResult = (typeof BROWSER_HAND_BACK_RESULTS)[number];

/**
 * Where a person's control of one launch's browser stands, as its panel draws
 * it. A live hold names its `take`, which input under it names too.
 */
export type ControlState =
  /** Nothing taken: Take is offered, beside the last take's refusal, if any. */
  | { phase: "idle"; refusal: RestError | null }
  /** Take pressed: its warning shown, waiting for the person to confirm. */
  | { phase: "confirming" }
  /** The take asked: its `202` once answered, and whether the box is late to hold. */
  | { phase: "taking"; take: string; taken: BrowserControlTaken | null; overdue: boolean }
  /** A view says held at the take's epoch: whether it is unused past the warning,
   *  whether input waits on a renewal to say the hold lives ([ControlStore.recheck]),
   *  and the last hand-back's refusal, if any. */
  | {
      phase: "held";
      take: string;
      taken: BrowserControlTaken;
      idle: boolean;
      checking: boolean;
      refusal: RestError | null;
    }
  /** Held, the view no longer saying so: renewals go on, and Let go is offered. */
  | {
      phase: "suspended";
      take: string;
      taken: BrowserControlTaken;
      idle: boolean;
      checking: boolean;
      refusal: RestError | null;
    }
  /** Hand back asked, renewals going on until it is answered. */
  | { phase: "handing_back"; take: string; taken: BrowserControlTaken }
  /** Control ended: how, what became of a hand-back's note, and the words for both. */
  | { phase: "ended"; end: ControlEnd; note: NoteFate | null; words: string };

/**
 * How long a take's answer is waited, in ms: a third of the hold, as a
 * renewal is given, read off the contract since no `202` has said it yet.
 * The engine marks a take's hold just before its `202` and keeps it one lease
 * from that mark, so a take whose answer stalls is asked again inside that
 * hold, which the engine answers as the same take; waited the transport's
 * 30 s, the lease's whole length, it would be asked again past the hold and
 * end `missed`, the agent held off for nobody. A take the engine is slower to
 * answer is asked again the same way.
 */
const TAKE_TIMEOUT_MS = BROWSER_CONTROL_TTL_MS / 3;

/** The backoff's first step and its ceiling, in ms ([backoffMs]). */
const BACKOFF_FIRST_MS = 500;
const BACKOFF_MAX_MS = 4_000;

/**
 * The wait before asking again after `failed` tries in a row where the engine
 * named no wait: 500 ms doubling to 4 s, each drawn between half its step and
 * the step. The ceiling fits several tries into the 20 s a lease has left
 * once a renewal fails, and the jitter keeps the tabs one node's restart
 * failed together from asking again in step.
 */
function backoffMs(failed: number): number {
  const step = Math.min(BACKOFF_FIRST_MS * 2 ** failed, BACKOFF_MAX_MS);
  return step / 2 + (Math.random() * step) / 2;
}

/**
 * The least a request a `429` refused waits before it is asked again, in ms: a
 * second, the least the engine names (`httpjson.Throttled` names no less), as
 * the dashboard waits every `429` (docs/reference/dashboard-design.md, "A
 * retry is the engine's to schedule"). One naming zero or nothing is a
 * proxy's, whose budget a request sent sooner meets again.
 */
const THROTTLED_MIN_MS = 1_000;

/**
 * The wait err names before its request is asked again, read for every path
 * here and by the outbox: the engine's `Retry-After` on its `503`, and a
 * `429`'s, the engine's or a proxy's, at least [THROTTLED_MIN_MS], one naming
 * no wait included, since a backoff's first steps are shorter; else null.
 */
export function namedWaitMs(err: RestError): number | null {
  if (err.retryHint !== null) return retryAfterMs(err.retryHint);
  if (err.status !== 429) return null;
  return Math.max(throttledWaitMs(err.retryAfterSeconds) ?? 0, THROTTLED_MIN_MS);
}

/** Whether a later try may be answered otherwise: nothing answered, a gateway's or proxy's answer, or a 5xx. */
function passing(err: RestError): boolean {
  return err.unanswered || err.status === 429 || err.status >= 500;
}

/** A fresh take: a UUID from `crypto.getRandomValues`, which, unlike `randomUUID`, plain HTTP has. */
function newTake(): string {
  return layoutOpID(Date.now(), crypto.getRandomValues(new Uint8Array(10)), "");
}

/** Whether value is a whole number from 1. */
function positive(value: unknown): value is number {
  return Number.isSafeInteger(value) && (value as number) >= 1;
}

/** A take's `202` as read: its epoch and every figure whole, or null. */
function readTaken(body: unknown): BrowserControlTaken | null {
  if (typeof body !== "object" || body === null) return null;
  const t = body as Record<keyof BrowserControlTaken, unknown>;
  const figures = [t.epoch, t.ttl_ms, t.renew_every_ms, t.arm_limit_ms, t.idle_limit_ms];
  return figures.every(positive) && positive(t.idle_warn_ms) ? (body as BrowserControlTaken) : null;
}

/** What a hand-back's `200` says of its note; a fate this build does not know, as one it cannot tell. */
function fateOf(body: unknown): NoteFate {
  const note = (body as Partial<BrowserHandedBack> | null)?.note;
  return (BROWSER_NOTE_DELIVERIES as readonly unknown[]).includes(note)
    ? (note as NoteFate)
    : "unknown";
}

/** How a `control_not_held` says the hold ended: an end it names, `unheld` for none, `unknown` for one off the list. */
function endedBy(err: RestError): ControlEnd {
  const by = err.body.ended_by;
  if (by === "") return "unheld";
  return (BROWSER_CONTROL_ENDS as readonly unknown[]).includes(by) ? (by as ControlEnd) : "unknown";
}

/**
 * The end a refusal of a renewal or hand-back makes, and what it makes of a
 * hand-back's note, or null for a refusal that ends nothing: the hold over,
 * the run's record gone, the person signed out, or refused the browser.
 */
function ending(err: RestError): { end: ControlEnd; note: NoteFate } | null {
  if (err.unanswered) return null;
  if (err.status === 409 && err.code === "control_not_held") {
    const end = endedBy(err);
    return { end, note: end === "handed_back" ? "unknown" : "not_delivered" };
  }
  if (err.status === 409 && err.code === "not_running") {
    return { end: "job_ended", note: "not_delivered" };
  }
  if (err.needsSignIn) return { end: "signed_out", note: "not_delivered" };
  if (err.status === 403) return { end: "revoked", note: "shown_to_nobody" };
  return null;
}

/** Whether a try of lease's hand-back may start at `at`: a renewal period of its lease left. */
function triable(lease: Lease, at: number): boolean {
  return lease.handBackBy - at >= lease.taken.renew_every_ms;
}

/**
 * What became of the note of lease's open hand-back as the store gives up on
 * the hold: unknown where a try is in flight or the last one's answer was
 * lost, since either may have landed; else not delivered.
 */
function abandoned(lease: Lease): NoteFate {
  return lease.handingSent || lease.handingFailed > 0 ? "unknown" : "not_delivered";
}

/**
 * A person's note as a hand-back carries it, as `browser.NoteOf` reads it:
 * every C0 and C1 control character stripped but the line feed, and how many
 * characters it has left within the bound, below zero past it.
 */
export function noteOf(raw: string): { note: string; left: number } {
  const note = raw.replace(/[\u0000-\u0009\u000b-\u001f\u007f-\u009f]/g, "");
  return { note, left: BROWSER_NOTE_MAX_CHARS - [...note].length };
}

/** Sends a request whose answer nobody reads: the page is going, or a hold is over. */
function bestEffort(sent: Promise<unknown>): void {
  sent.catch(() => undefined);
}

/** Resolves after ms, on the page's timers. */
function pause(ms: number): Promise<void> {
  return new Promise((done) => setTimeout(done, ms));
}

/** A timer a hold keeps, one of each name at a time. */
type TimerName = "take" | "renew" | "lease" | "idle" | "arming" | "handBack";

/** Everything a hold keeps from its `202` on. */
interface Lease {
  readonly taken: BrowserControlTaken;
  phase: "taking" | "held" | "suspended" | "handing_back";
  /** `performance.now()` at the send of the last `PUT` answered `202` or `200`. */
  leasedAt: number;
  renewing: boolean;
  /** Renewals failed in a row, for the backoff. */
  failed: number;
  /** When the last wait the engine named for a renewal ends: none is sent before, at once or not. */
  renewAt: number;
  /** Whether a view has said held at the epoch: the idle clock's first anchor. */
  seenHeld: boolean;
  idle: boolean;
  overdue: boolean;
  /** Renewals sent, counted to tell one sent since input was refused ([checkAfter]). */
  renewals: number;
  /**
   * How many renewals had been sent when input was refused in a way only a
   * renewal sent since can judge; null with none ([ControlStore.recheck]).
   */
  checkAfter: number | null;
  /**
   * The last hand-back asked whose note's fate is open: the one asked while
   * `handing_back`, or one returned from whose last try's answer was lost.
   */
  handing: BrowserHandBack | null;
  /** A try of it in flight; tries in a row whose answer was lost; when its tries' lease ends. */
  handingSent: boolean;
  handingFailed: number;
  handBackBy: number;
  /** A renewal found the hold handed back while a try of the hand-back was in flight. */
  handedBack: boolean;
  refusal: RestError | null;
}

/** One take, from the person's confirm until it is over and let go. */
interface Hold {
  readonly take: string;
  lease: Lease | null;
  /** Ended or let go: nothing more is sent for it but its release. */
  over: boolean;
  /** Let go before its `202`: released once its epoch is known. */
  cancelled: boolean;
  /** A take of it in flight, and, until a `202`, whether the last one's answer was lost. */
  asking: boolean;
  lost: boolean;
  takesFailed: number;
  readonly timers: Map<TimerName, ReturnType<typeof setTimeout>>;
}

/** What the store is doing: a hold is `live` from the confirm until it ends. */
type Mode =
  | { kind: "idle"; refusal: RestError | null }
  | { kind: "confirming" }
  | { kind: "live"; hold: Hold }
  | { kind: "ended"; end: ControlEnd; note: NoteFate | null; words: string };

/** Whether two states say the same, member by member. */
function same(a: ControlState, b: ControlState): boolean {
  const left = a as Record<string, unknown>;
  const right = b as Record<string, unknown>;
  const keys = Object.keys(left);
  return keys.length === Object.keys(right).length && keys.every((k) => left[k] === right[k]);
}

/** A person's control of one launch's browser ([controlOf]); the module doc says how it is kept. */
export class ControlStore {
  private mode: Mode = { kind: "idle", refusal: null };
  private snapshot: ControlState = { phase: "idle", refusal: null };
  private readonly listeners = new Set<() => void>();
  private panels = 0;
  /** The newest view's word on control; undefined before any. */
  private control: BrowserControl | null | undefined;
  /** The boot the newest view was numbered under; "" before any. */
  private viewBoot = "";
  /** Holds over but still sending: a cancelled take finishing, or a release asking. */
  private readonly background = new Set<Hold>();
  private readonly releasing = new Set<Hold>();
  /** A take confirmed while [background] held one, first asked once it is empty. */
  private waitingTake: Hold | null = null;

  constructor(
    readonly turnId: string,
    readonly launchId: string,
  ) {}

  /** The state, the same object until it changes (`useSyncExternalStore`). */
  readonly state = (): ControlState => this.snapshot;

  /** Calls listener at every change of [state]; the function returned stops it. */
  readonly subscribe = (listener: () => void): (() => void) => {
    this.listeners.add(listener);
    return () => this.listeners.delete(listener);
  };

  /**
   * Counts a panel showing the launch in; the function returned counts it out.
   * With none left, a microtask later, the store lets go: the one rule of when
   * leaving the run's pages ends control.
   */
  retain(): () => void {
    this.panels++;
    let counted = true;
    return () => {
      if (!counted) return;
      counted = false;
      this.panels--;
      if (this.panels === 0) {
        queueMicrotask(() => {
          if (this.panels === 0) this.unshown();
        });
      }
    };
  }

  /**
   * What the newest view of the launch says of control, and the boot it was
   * numbered under, from whichever panel shows it. A change of boot alone is
   * told to every listener too: the outbox reads it ([outboxOf]).
   */
  viewed(control: BrowserControl | null, boot: string): void {
    this.control = control;
    const booted = boot !== this.viewBoot;
    this.viewBoot = boot;
    const before = this.snapshot;
    const hold = this.live();
    if (hold) this.judge(hold);
    if (booted && this.snapshot === before) this.publish(true);
  }

  /** The boot the newest view was numbered under; "" before any, or where the box had reported none. */
  readonly boot = (): string => this.viewBoot;

  /** Take pressed: its warning is shown, nothing sent. */
  ask(): void {
    if (this.mode.kind !== "idle" && this.mode.kind !== "ended") return;
    this.set({ kind: "confirming" });
  }

  /**
   * The take confirmed: a fresh take, asked until it is answered or cancelled,
   * once every earlier take of the store is let go.
   */
  confirm(): void {
    if (this.mode.kind !== "confirming") return;
    const hold: Hold = {
      take: newTake(),
      lease: null,
      over: false,
      cancelled: false,
      asking: false,
      lost: false,
      takesFailed: 0,
      timers: new Map(),
    };
    this.set({ kind: "live", hold });
    if (this.background.size === 0) void this.takeOnce(hold);
    else this.waitingTake = hold;
  }

  /** Cancel: before the take nothing was asked; while taking, it is let go. */
  cancel(): void {
    if (this.mode.kind === "confirming") {
      this.set({ kind: "idle", refusal: null });
      return;
    }
    const hold = this.live();
    if (hold && (hold.lease === null || hold.lease.phase === "taking")) this.letGoOf(hold);
  }

  /** Let go of a held or suspended browser. */
  letGo(): void {
    const hold = this.live();
    const phase = hold?.lease?.phase;
    if (hold && (phase === "held" || phase === "suspended")) this.letGoOf(hold);
  }

  /**
   * Hands a held or suspended browser back, saying whether the person did
   * what they took it for, with their note ([noteOf]); false, sending
   * nothing, for a note past its bound or a hold not held.
   */
  handBack(result: HandBackResult, raw: string): boolean {
    const hold = this.live();
    const lease = hold?.lease;
    if (!hold || !lease || (lease.phase !== "held" && lease.phase !== "suspended")) return false;
    const { note, left } = noteOf(raw);
    if (left < 0) return false;
    lease.handing = {
      launch_id: this.launchId,
      take: hold.take,
      epoch: lease.taken.epoch,
      result,
      note,
    };
    lease.handingFailed = 0;
    // Its tries end one lease from the press: the module doc's "The hand-back".
    lease.handBackBy = performance.now() + lease.taken.ttl_ms;
    lease.refusal = null;
    lease.phase = "handing_back";
    this.publish();
    void this.handBackOnce(hold, lease, lease.handing);
    return true;
  }

  /**
   * A batch of the person's input the holder queued: the idle clock starts
   * again. One before the first held changes nothing, which anchors it anew.
   */
  queued(): void {
    const hold = this.live();
    if (hold?.lease) this.anchorIdle(hold, hold.lease);
  }

  /**
   * The person's input refused in a way only the hold's renewal can judge:
   * the engine's `403`, which one kind of refusal answers ending nothing and
   * another having ended the hold `revoked`, or a box finding no hold held.
   * A renewal goes at once, and the state says `checking`, input waiting,
   * until one sent from now on is answered `200`; its refusal ends the hold
   * as any renewal's does. One in flight, sent before, is followed at once
   * by another.
   */
  recheck(): void {
    const hold = this.live();
    const lease = hold?.lease;
    if (!hold || !lease || hold.over) return;
    lease.checkAfter = lease.renewals;
    this.publish();
    this.renewNow(hold, lease);
  }

  /**
   * The person's input refused as only an end of the hold refuses it: the
   * hold over (`control_not_held`), the run's record gone (`not_running`),
   * or the person signed out (`401`). The hold ends as a renewal so refused
   * ends it ([ending]); a `403` is the renewal's to judge ([recheck]), and
   * any other refusal ends nothing.
   */
  inputRefused(err: RestError): void {
    const hold = this.live();
    const lease = hold?.lease;
    const ended = err.status === 403 ? null : ending(err);
    if (hold && lease && !hold.over && ended) this.ended(hold, lease, ended);
  }

  /** The page came into view: a live hold is renewed at once. */
  shown(): void {
    const hold = this.live();
    if (hold?.lease) this.renewNow(hold, hold.lease);
  }

  /**
   * The page is going: each hold let go by one request that outlives it, a
   * hand-back asked again that way, and each release still asking, once more.
   */
  hidden(): void {
    for (const hold of this.releasing) bestEffort(this.release(hold, true));
    if (this.mode.kind === "confirming") this.set({ kind: "idle", refusal: null });
    const hold = this.live();
    if (!hold) return;
    const lease = hold.lease;
    if (lease?.phase === "handing_back" && lease.handing) {
      bestEffort(this.post(lease.handing, true));
      this.endHold(hold, "handed_back", "unknown");
      return;
    }
    if (lease) bestEffort(this.release(hold, true));
    this.letGoOf(hold, false);
  }

  /** Whether nothing shows the store and nothing is left to send for it. */
  private get settled(): boolean {
    return this.panels === 0 && this.background.size === 0 && this.mode.kind !== "live";
  }

  private live(): Hold | null {
    return this.mode.kind === "live" ? this.mode.hold : null;
  }

  private set(mode: Mode): void {
    this.mode = mode;
    this.publish();
  }

  /**
   * The state as the mode and its hold say it, published where it changed;
   * every listener told even where it did not, if told, for the view's boot.
   */
  private publish(told = false): void {
    const next = this.stateOf();
    const changed = !same(next, this.snapshot);
    if (!changed && !told) return;
    if (changed) this.snapshot = next;
    for (const listener of [...this.listeners]) listener();
  }

  private stateOf(): ControlState {
    const mode = this.mode;
    if (mode.kind !== "live") {
      return mode.kind === "ended"
        ? { phase: "ended", end: mode.end, note: mode.note, words: mode.words }
        : mode.kind === "idle"
          ? { phase: "idle", refusal: mode.refusal }
          : { phase: "confirming" };
    }
    const { take, lease } = mode.hold;
    if (!lease) return { phase: "taking", take, taken: null, overdue: false };
    const taken = lease.taken;
    switch (lease.phase) {
      case "taking":
        return { phase: "taking", take, taken, overdue: lease.overdue };
      case "handing_back":
        return { phase: "handing_back", take, taken };
      default:
        return {
          phase: lease.phase,
          take,
          taken,
          idle: lease.idle,
          checking: lease.checkAfter !== null,
          refusal: lease.refusal,
        };
    }
  }

  private at(hold: Hold, name: TimerName, ms: number, fire: () => void): void {
    this.clear(hold, name);
    const timer = setTimeout(
      () => {
        hold.timers.delete(name);
        fire();
      },
      Math.max(0, ms),
    );
    hold.timers.set(name, timer);
  }

  private clear(hold: Hold, name: TimerName): void {
    clearTimeout(hold.timers.get(name));
    hold.timers.delete(name);
  }

  /**
   * Ends the live hold as end, and stops all but its finishing. note is what
   * became of the note of the hand-back whose fate is open, `none` where it
   * left none; null says nothing of it.
   */
  private endHold(hold: Hold, end: ControlEnd, note: NoteFate | null = null): void {
    hold.over = true;
    for (const name of [...hold.timers.keys()]) if (name !== "take") this.clear(hold, name);
    const handing = hold.lease?.handing;
    const fate = note === null || !handing ? null : handing.note === "" ? "none" : note;
    const words = endedWords(end, fate, hold.lease?.taken ?? null);
    if (this.live() === hold) this.set({ kind: "ended", end, note: fate, words });
    this.forgetIfSettled();
  }

  /**
   * Lets go of hold, shown as end (`released` unless said) at once: its
   * release asked until it is answered ([release]), or, before its `202`,
   * once its epoch is known. `asking` false where the page going has sent its
   * release already.
   */
  private letGoOf(hold: Hold, asking = true, end: ControlEnd = "released"): void {
    const lease = hold.lease;
    if (lease) {
      if (asking) void this.releaseUntilAnswered(hold, lease);
    } else {
      hold.cancelled = true;
      if (hold.asking || hold.lost) this.background.add(hold);
      else this.clear(hold, "take");
    }
    this.endHold(hold, end, lease ? abandoned(lease) : null);
  }

  /**
   * A store nothing shows lets go: only a hand-back's try in flight is let
   * finish, and its settling judges again ([handBackRefused]).
   */
  private unshown(): void {
    if (this.mode.kind === "confirming") this.set({ kind: "idle", refusal: null });
    const hold = this.live();
    if (hold && !hold.lease?.handingSent) this.letGoOf(hold);
    this.forgetIfSettled();
  }

  private forgetIfSettled(): void {
    if (this.settled && stores.get(this.launchId) === this) stores.delete(this.launchId);
  }

  /** Reads hold's place in the newest view: held at its epoch, or not. */
  private judge(hold: Hold): void {
    const lease = hold.lease;
    if (!lease || hold.over) return;
    const c = this.control;
    const heldHere = c?.phase === "held" && c.epoch === lease.taken.epoch;
    if (lease.phase === "taking" && heldHere) {
      lease.phase = "held";
      lease.overdue = false;
      this.clear(hold, "arming");
      if (!lease.seenHeld) {
        lease.seenHeld = true;
        this.anchorIdle(hold, lease);
      }
    } else if (lease.phase === "held" && !heldHere) {
      lease.phase = "suspended";
      this.renewNow(hold, lease);
    } else if (lease.phase === "suspended" && heldHere) {
      lease.phase = "held";
    }
    this.publish();
  }

  /** The idle clock, from the first held and each batch queued: warned at `idle_warn_ms`. */
  private anchorIdle(hold: Hold, lease: Lease): void {
    lease.idle = false;
    this.at(hold, "idle", lease.taken.idle_warn_ms, () => {
      lease.idle = true;
      this.publish();
    });
    this.publish();
  }

  /** One send of hold's take; the module doc says what each answer does. */
  private async takeOnce(hold: Hold): Promise<void> {
    const last = hold.cancelled;
    const sentAt = performance.now();
    hold.asking = true;
    let body: unknown;
    try {
      const answer = await rest.request(
        "PUT",
        `/executors/${pathSegment(this.turnId)}/browser/control`,
        { body: { launch_id: this.launchId, take: hold.take }, timeoutMs: TAKE_TIMEOUT_MS },
      );
      body = answer.body;
    } catch (err) {
      hold.asking = false;
      if (!(err instanceof RestError)) throw err;
      this.takeRefused(hold, err, last);
      return;
    }
    hold.asking = false;
    const taken = readTaken(body);
    if (taken === null) {
      const epoch = (body as { epoch?: unknown } | null)?.epoch;
      if (positive(epoch)) bestEffort(this.deleteOnce(hold.take, epoch, false));
      if (!hold.over) {
        hold.over = true;
        this.set({
          kind: "idle",
          refusal: unreadAnswer(202, "the take's answer is not one this page reads", null, true),
        });
      }
      this.finishTake(hold);
      return;
    }
    hold.lease = {
      taken,
      phase: "taking",
      leasedAt: sentAt,
      renewing: false,
      failed: 0,
      renewAt: 0,
      seenHeld: false,
      idle: false,
      overdue: false,
      renewals: 0,
      checkAfter: null,
      handing: null,
      handingSent: false,
      handingFailed: 0,
      handBackBy: 0,
      handedBack: false,
      refusal: null,
    };
    if (hold.cancelled) {
      void this.releaseUntilAnswered(hold, hold.lease);
      return;
    }
    this.leased(hold, hold.lease, sentAt);
    // Overdue one renewal period past the arm limit, both the 202's: past the
    // limit the box has stopped the agent's call, and what remains is fleet
    // round trips, well inside a period, which this tab hears its hold at.
    this.at(hold, "arming", taken.arm_limit_ms + taken.renew_every_ms, () => {
      if (hold.lease?.phase !== "taking") return;
      hold.lease.overdue = true;
      this.publish();
    });
    this.judge(hold);
  }

  /** A take refused or unanswered: asked again, ended, shown refused, or, cancelled, finished. */
  private takeRefused(hold: Hold, err: RestError, last: boolean): void {
    hold.lost = err.unanswered;
    if (hold.cancelled) {
      if (hold.lost && !last) {
        const wait = namedWaitMs(err) ?? backoffMs(hold.takesFailed++);
        this.at(hold, "take", wait, () => void this.takeOnce(hold));
      } else {
        this.finishTake(hold);
      }
      return;
    }
    if (hold.over) return;
    const wait = err.unanswered
      ? (namedWaitMs(err) ?? backoffMs(hold.takesFailed++))
      : namedWaitMs(err);
    if (wait !== null) {
      this.at(hold, "take", wait, () => void this.takeOnce(hold));
    } else if (err.needsSignIn) {
      this.endHold(hold, "signed_out");
    } else if (err.status === 409 && err.code === "control_not_held") {
      // Spent: the module doc's "A take is one gesture".
      this.endHold(hold, "missed");
    } else {
      hold.over = true;
      this.set({ kind: "idle", refusal: err });
      this.forgetIfSettled();
    }
  }

  /** A cancelled take with nothing more to send. */
  private finishTake(hold: Hold): void {
    this.clear(hold, "take");
    this.sentAll(hold);
  }

  /**
   * hold has nothing more to send: a take confirmed meanwhile is asked once
   * no earlier take of the store is left to let go ([confirm]).
   */
  private sentAll(hold: Hold): void {
    this.releasing.delete(hold);
    this.background.delete(hold);
    const next = this.waitingTake;
    if (next && this.background.size === 0) {
      this.waitingTake = null;
      if (!next.over) void this.takeOnce(next);
    }
    this.forgetIfSettled();
  }

  /** A `PUT` sent at sentAt answered: the lease runs from that send, and the next renewal is due. */
  private leased(hold: Hold, lease: Lease, sentAt: number): void {
    lease.leasedAt = sentAt;
    lease.failed = 0;
    const now = performance.now();
    this.at(hold, "lease", sentAt + lease.taken.ttl_ms - now, () => this.lapse(hold));
    this.at(hold, "renew", sentAt + lease.taken.renew_every_ms - now, () => {
      void this.renew(hold, lease);
    });
  }

  /**
   * A renewal now, unless one is in flight ([renew]), whose answer says as
   * much, or the next waits out a wait the engine named, which it holds to.
   */
  private renewNow(hold: Hold, lease: Lease): void {
    if (!hold.over && performance.now() >= lease.renewAt) void this.renew(hold, lease);
  }

  private async renew(hold: Hold, lease: Lease): Promise<void> {
    if (hold.over || lease.renewing) return;
    this.clear(hold, "renew");
    lease.renewing = true;
    const sentAt = performance.now();
    const sent = ++lease.renewals;
    try {
      // The renewal period, not the transport's 30 s, which equals the lease:
      // a renewal stuck that long would outlive it.
      await rest.request("PUT", `/executors/${pathSegment(this.turnId)}/browser/control`, {
        body: { launch_id: this.launchId, take: hold.take, epoch: lease.taken.epoch },
        timeoutMs: lease.taken.renew_every_ms,
      });
    } catch (err) {
      lease.renewing = false;
      if (!(err instanceof RestError)) throw err;
      if (!hold.over) this.renewRefused(hold, lease, err);
      return;
    }
    lease.renewing = false;
    // Let go meanwhile, the release still asking counts on the lease renewed.
    if (hold.over) {
      lease.leasedAt = Math.max(lease.leasedAt, sentAt);
      return;
    }
    this.leased(hold, lease, sentAt);
    if (lease.checkAfter === null) return;
    // Only a renewal sent since input was refused says the hold outlived it ([recheck]).
    if (sent > lease.checkAfter) {
      lease.checkAfter = null;
      this.publish();
    } else {
      this.renewNow(hold, lease);
    }
  }

  /** The hold found over by a refusal: ended as it says, or, handed back, left to a hand-back's try in flight. */
  private ended(hold: Hold, lease: Lease, ended: { end: ControlEnd; note: NoteFate }): void {
    if (ended.end === "handed_back" && lease.handingSent) {
      // The try in flight says the note's fate; nothing is left to renew.
      lease.handedBack = true;
      this.clear(hold, "lease");
    } else {
      // Any other end, or handed back with no try in flight: [ending] says the note's fate.
      this.endHold(hold, ended.end, ended.note);
    }
  }

  private renewRefused(hold: Hold, lease: Lease, err: RestError): void {
    const ended = ending(err);
    if (ended) {
      this.ended(hold, lease, ended);
      return;
    }
    if (!passing(err)) {
      this.endHold(hold, "unknown", abandoned(lease));
      bestEffort(this.deleteOnce(hold.take, lease.taken.epoch, false));
      return;
    }
    const named = namedWaitMs(err);
    if (named !== null) lease.renewAt = performance.now() + named;
    if (this.unrenewable(lease)) {
      // A hand-back still asked may end the hold first ([handBackDropped]).
      if (lease.phase !== "handing_back") this.letGoOf(hold, true, "lapsed");
      return;
    }
    // Past the lease, the lapse ends the hold and clears this timer.
    this.at(hold, "renew", named ?? backoffMs(lease.failed++), () => void this.renew(hold, lease));
  }

  /** Whether the engine named a wait for the next renewal past the lease's end. */
  private unrenewable(lease: Lease): boolean {
    return lease.renewAt >= lease.leasedAt + lease.taken.ttl_ms;
  }

  /** The lease ran out unrenewed: ended `lapsed`, let go once in case it still lives. */
  private lapse(hold: Hold): void {
    const lease = hold.lease;
    if (!lease || hold.over) return;
    this.endHold(hold, "lapsed", abandoned(lease));
    bestEffort(this.deleteOnce(hold.take, lease.taken.epoch, false));
  }

  /** One send of a hand-back: by a request that outlives the page where `keepalive`. */
  private post(body: BrowserHandBack, keepalive: boolean, timeoutMs?: number) {
    return rest.request(
      "POST",
      `/executors/${pathSegment(this.turnId)}/browser/control/hand-back`,
      { body, keepalive, ...(timeoutMs === undefined ? {} : { timeoutMs }) },
    );
  }

  /**
   * One try of the hand-back, given what is left of the lease from its press
   * (the module doc's "The hand-back"); the module doc says what each answer
   * does.
   */
  private async handBackOnce(hold: Hold, lease: Lease, body: BrowserHandBack): Promise<void> {
    lease.handingSent = true;
    let answer: unknown;
    try {
      answer = (await this.post(body, false, lease.handBackBy - performance.now())).body;
    } catch (err) {
      lease.handingSent = false;
      if (!(err instanceof RestError)) throw err;
      if (!hold.over && lease.handing === body) this.handBackRefused(hold, lease, err);
      return;
    }
    lease.handingSent = false;
    if (!hold.over && lease.handing === body) this.endHold(hold, "handed_back", fateOf(answer));
  }

  /**
   * A try of the hand-back refused or unanswered: the end it makes, the same
   * body again within the lease from the press, or back to the hold, the
   * refusal shown. Nothing is asked again for a store nothing shows.
   */
  private handBackRefused(hold: Hold, lease: Lease, err: RestError): void {
    const ended = ending(err);
    if (ended || lease.handedBack) {
      this.endHold(hold, ended?.end ?? "handed_back", ended?.note ?? "unknown");
      return;
    }
    lease.handingFailed = err.unanswered ? lease.handingFailed + 1 : 0;
    if (this.panels === 0) {
      this.unshown();
      return;
    }
    const body = lease.handing;
    const wait = err.unanswered
      ? (namedWaitMs(err) ?? backoffMs(lease.handingFailed - 1))
      : namedWaitMs(err);
    if (body && wait !== null && triable(lease, performance.now() + wait)) {
      this.at(hold, "handBack", wait, () => {
        // A timer the page held back past the bound asks nothing more.
        if (triable(lease, performance.now())) void this.handBackOnce(hold, lease, body);
        else this.handBackDropped(hold, lease, err);
      });
      return;
    }
    this.handBackDropped(hold, lease, err);
  }

  /**
   * The hand-back given up, its last refusal err: back to the hold, judged
   * against the view, or ended `lapsed` where a renewal was refused meanwhile
   * a wait past the lease ([renewRefused]).
   */
  private handBackDropped(hold: Hold, lease: Lease, err: RestError): void {
    if (this.unrenewable(lease)) {
      this.letGoOf(hold, true, "lapsed");
      return;
    }
    // Its fate stays open where the last try's answer was lost.
    if (lease.handingFailed === 0) lease.handing = null;
    lease.refusal = err;
    lease.phase = "held";
    this.judge(hold);
  }

  /** One `DELETE` of a take's epoch, `keepalive` where the page is going. */
  private deleteOnce(take: string, epoch: number, keepalive: boolean, timeoutMs?: number) {
    return rest.request("DELETE", `/executors/${pathSegment(this.turnId)}/browser/control`, {
      query: { launch_id: this.launchId, epoch, take },
      keepalive,
      ...(timeoutMs === undefined ? {} : { timeoutMs }),
    });
  }

  /** hold's release, once: by a request that outlives the page where `keepalive`. */
  private release(hold: Hold, keepalive: boolean) {
    const lease = hold.lease;
    if (!lease) return Promise.resolve();
    return this.deleteOnce(hold.take, lease.taken.epoch, keepalive, lease.taken.renew_every_ms);
  }

  /**
   * Asks hold's release until it is answered `204`, refused for good, or the
   * lease has run out, each try given `renew_every_ms` as a renewal is, so
   * one answered late leaves tries inside the lease.
   */
  private async releaseUntilAnswered(hold: Hold, lease: Lease): Promise<void> {
    this.background.add(hold);
    this.releasing.add(hold);
    try {
      for (let failed = 0; ; failed++) {
        try {
          await this.release(hold, false);
          return;
        } catch (err) {
          if (!(err instanceof RestError)) throw err;
          if (!passing(err)) return;
          const wait = namedWaitMs(err) ?? backoffMs(failed);
          if (wait >= lease.leasedAt + lease.taken.ttl_ms - performance.now()) return;
          await pause(wait);
        }
      }
    } finally {
      this.sentAll(hold);
    }
  }
}

/** Every launch's store this page keeps, by launch id. */
const stores = new Map<string, ControlStore>();

/** The page's lifecycle, heard once for every store. */
const listen = (() => {
  let heard = false;
  return () => {
    if (heard) return;
    heard = true;
    window.addEventListener("pagehide", () => {
      for (const store of [...stores.values()]) store.hidden();
    });
    document.addEventListener("visibilitychange", () => {
      if (document.visibilityState !== "visible") return;
      for (const store of [...stores.values()]) store.shown();
    });
  };
})();

/** The store of launchId, a job of turnId's run, made the first time it is asked for. */
export function controlOf(turnId: string, launchId: string): ControlStore {
  let store = stores.get(launchId);
  if (!store) {
    store = new ControlStore(turnId, launchId);
    stores.set(launchId, store);
    listen();
  }
  return store;
}
