/**
 * The pieces more than one screen draws.
 *
 * Each of these existed two or three times in the dashboard this replaces, and
 * the copies had drifted: two different seat-tone maps, two budget bars at
 * different heights with different colours (one of them winning globally
 * because its room stylesheet loaded last), and one activity row renderer with
 * zero callers beside another with all of them.
 */

import { Fragment, type ReactNode } from "react";
import {
  Button,
  Callout,
  CodeBlock,
  Disclosure,
  EmptyState,
  Section as UiSection,
  Tag,
  cx,
  InlineCode,
} from "@crewlethq/ui";
import { SeatAvatar } from "~/ui/SeatAvatar.tsx";
import {
  KeyGlyph,
  RefreshCwGlyph,
  ShieldUserGlyph,
  TriangleAlertGlyph,
} from "@crewlethq/icons/glyphs";
// STILL OURS: an attention row's mark is named by `lib/attention.ts` as a
// value, and uilet's glyphs are components. The name -> drawing lookup stays
// in `~/ui/Icon.tsx`, which is the one place a port of it moves every caller
// at once - the same call `app/frame/cells.tsx` makes for the same reason.
import { PhaseTag } from "~/ui/primitives.tsx";
import { emailWords } from "~/app/assistant/fields.ts";
import { href } from "~/app/router.tsx";
import { fmtDateTime, fmtTime, relTime } from "~/lib/format.ts";
import { useNow } from "~/lib/clock.ts";
import {
  confirmStepUp,
  DETAILED_QUERY_ERRORS,
  isLogRefusal,
  queryErrorCode,
} from "~/protocol/index.ts";
import { goSignIn, page } from "~/lib/session.ts";
import { retryFailedReads } from "~/lib/failedReads.ts";
import { authorityWords } from "~/lib/refusal.ts";
import { remedyFor, type AuthorityAction } from "~/lib/authorityRemedy.ts";
import {
  activityOf,
  shownStateOf,
  stateWord,
  handleLabel,
  statusOf,
  roundLabel,
  seatPath,
  stateLine,
  toneOf,
  type NameOf,
  type Seat,
  type SeatKind,
} from "~/lib/seats.ts";
import type { AgentAvatar } from "~/lib/avatar.ts";
import { callOf } from "~/lib/seatturn.ts";
import { InboxWaitingTags } from "~/components/InboxWaitingTags.tsx";
import { EngineLine } from "~/components/InlineToken.tsx";
import type {
  AgentRow,
  FeedRow,
  LogRefusal,
  QueryRefusal,
  WithheldRefusal,
} from "~/protocol/index.ts";
import { WithheldNotice } from "~/components/WithheldNotice.tsx";
import type { QueryErrorCode } from "~/contract/errors.ts";

/** A seat's name and handle, linked. The one way a person appears in a list. */
export function SeatChip({
  name,
  handle,
  kind,
  avatar,
  size = "sm",
}: {
  name: string;
  handle?: string;
  /**
   * The seat's kind, which decides the badge's one variant.
   *
   * THE SAME PROP [linkedSeat] TAKES, and it was a `human` boolean here: one
   * fact spelled two ways across two components drawing the same badge, so a
   * caller holding the chart's answer had to translate it at every site and
   * eighteen of the nineteen simply did not. Both take the pair [seatLookup]
   * returns now, which is one spread and cannot be half-applied.
   */
  kind?: SeatKind;
  /** How an agent is drawn, where the chart holds the seat: also off [seatLookup]. Required. */
  avatar: AgentAvatar | null | undefined;
  size?: "sm" | "md";
}) {
  const target = handle || name;
  return (
    <a
      // `seat-chip`, not a bare link: a seat's name is IDENTITY, and the
      // accent is reserved for saying where the reader is. A name rendered in
      // the accent everywhere it appears is identity-colouring by accident.
      // The affordance is the hover state and the cursor.
      className="row seat-chip"
      style={{ gap: "var(--spacing-2)", minWidth: 0 }}
      href={href(["company", "org", "seats", target])}
    >
      {/* THE KIND IS THE OUTLINE: the kit draws a person as a circle and an
          agent as a squircle, and that is the one cue telling them apart. A
          kind the chart does not hold takes the kit's default, the agent's
          squircle — the engine runs agents, and a person is always declared.
          `decorative` because the name is printed immediately beside it —
          without it the row reads "Ada Lovelace avatar, Ada Lovelace". */}
      <SeatAvatar
        name={name}
        size={size}
        kind={kind === "human" ? "human" : "agent"}
        avatar={avatar}
        decorative
      />
      <span className="truncate">{name}</span>
    </a>
  );
}

/**
 * A seat's state as a pill: the engine's word and its status badge's tone. An idle
 * seat is the neutral pill — a green one read as activity.
 */
export function StateBadge({ agent }: { agent: AgentRow | null | undefined }) {
  // A PAUSED SEAT READS "Paused", as its own page, the chart and the Inbox say.
  const state = shownStateOf(agent);
  return (
    // SENTENCE CASE, as the seat's own page and the chart write the state
    // (`stateWord`): the roster's "idle" beside the seat page's "Idle" was one
    // state in two spellings.
    <Tag variant={toneOf(state)} dot>
      {stateWord(state)}
    </Tag>
  );
}

/**
 * The engine's own words for a failure, folded behind the kit's disclosure.
 *
 * NEVER THE HEADLINE. A banner or a reading pane leads with the plain sentence
 * (`failureWords` in lib/seats.ts); the raw message ("llm chain exhausted
 * after 1 provider ...") is what an operator fixing it reads, so it stays one
 * press away, selectable, and is drawn nowhere else. The engine sends it to an
 * admin alone, since it names the company's model entries, so for every other
 * reader there is nothing to draw.
 */
export function TechnicalDetails({
  text,
  emails,
}: {
  text: string | null | undefined;
  /** What the turn it is of held of its agent's emails, which it can repeat ([emailWords]). */
  emails?: string | undefined;
}) {
  if (!text) return null;
  return (
    <Disclosure title="Technical details" size="compact" headingLevel="none" lazy>
      <div {...emailWords(emails)}>
        <CodeBlock plain selectable label="The engine's message" code={text} />
      </div>
    </Disclosure>
  );
}

export function SeatCard({
  seat,
  agent,
  nameOf,
  stateInHeading = false,
}: {
  seat: Seat;
  agent: AgentRow | undefined;
  /** A person's name by their handle, off the chart the caller holds — see `NameOf`. */
  nameOf: NameOf;
  /**
   * The list this card stands in is grouped by state, so its heading already
   * says the state: the pill is not drawn a second time on every card under
   * it. The badge's glyph and the line keep what the heading does not say.
   */
  stateInHeading?: boolean;
}) {
  const now = useNow();
  // THE STATUS, OR NONE: a person is not run by the engine, and an idle seat
  // draws none, for the reason `statusOf` gives.
  const status = seat.kind === "human" ? undefined : statusOf(activityOf(agent));
  const call = callOf(agent);
  // Decoded ONCE, by the helper the attention queue also reads: the number on
  // this card and the sentence in that row are the same reading of one field.
  const round = call ? roundLabel(call) : null;
  return (
    // `seatPath`, not a path spelled out again: a seat's address is one rule,
    // kept in one place.
    <a className="seat-card" href={href(seatPath(seat))}>
      <div className="row">
        {/* THE STATE IS THE GLYPH ON THE BADGE and the pill beside the name,
            never a line round the badge or down the card's edge: a card in
            a state's colour beside a plate in the agent's own put two hues
            on one seat. */}
        <SeatAvatar
          name={seat.name}
          size="lg"
          kind={seat.kind === "human" ? "human" : "agent"}
          avatar={seat.avatar}
          status={status}
          decorative
        />
        <div className="col" style={{ gap: 0, flex: 1, minWidth: 0 }}>
          <strong className="truncate t-body">{seat.name}</strong>
          <span className="truncate t-caption mono">{handleLabel(seat.handle)}</span>
        </div>
        {seat.kind === "human" ? (
          // THE CIRCLE SAYS IT. A tag reading "human" beside a person's
          // circle was the outline said twice; the word stays for a
          // screen reader, which does not see the outline.
          <span className="sr-only">human</span>
        ) : (
          <>
            {stateInHeading ? null : <StateBadge agent={agent} />}
            {/* WHAT WAITS IN THE SEAT'S INBOX, beside its state: a parked,
                paused or idle seat with a backlog behind it says so here,
                where Live, which lists only working seats, cannot. */}
            <InboxWaitingTags waiting={agent?.waiting} />
          </>
        )}
      </div>
      <div className="seat-line truncate">{stateLine(agent, { now, seat, nameOf })}</div>
      {call?.in_progress && (
        <div className="row gap-1">
          {/* THE PHASE IN THE PHASE'S OWN HUE, drawn by the one component that
              holds the table. Phase is the single categorical identity this
              product spends colour on outside a chart, and the whole reason it
              spends it is that a reader FOLLOWS a phase across screens — so one
              `info` pill for every phase cost twice: `execute` and `review` were
              the same fill side by side on the roster, and the same phase was a
              different colour one screen over from the phase card, the turn card
              and the Trace, Seat and Model screens. `PhaseTag` also lowercases
              (the value is a store column and nothing normalises its case on the
              way out) and names an absent phase, where this drew a coloured gap.
              The note it replaces called the miss deliberate because `PhaseTag`
              was somebody else's file during the uilet port; it is a `~/ui`
              primitive this module already imports, so there was never a
              second spelling to avoid — only a second colour. */}
          <PhaseTag phase={call.phase} />
          {/* NOT A BARE DASH. "round —" on a seat that is plainly working reads
              as a field the engine failed to report; the engine reported it
              exactly — `-1` is the opening frame a phase publishes before its
              first provider call, so round 1 is in flight, and the hint says it
              has not come back. `t-num` keeps the digits from jittering as the
              round advances. */}
          <span className="t-caption t-num" title={round?.hint}>
            {round?.text}
          </span>
          <span className="spacer" />
          <span className="t-caption">{relTime(call.updated_at, now)}</span>
        </div>
      )}
      {seat.unit && <div className="t-caption truncate">{seat.unit.name}</div>}
    </a>
  );
}

/**
 * One event as a card draws it, beside other cards (Live › Now, Home): the time
 * and one line that is the actor followed by what happened. The event log
 * itself is a table (`components/EventGrid.tsx`); this row's one line is what
 * a card at half a page's width has room for.
 *
 * THE ROW OPENS ITS EVENT AND EACH THING ITS LINE NAMES OPENS ITS OWN PAGE
 * ([EngineLine]): the event's link is the time's, stretched over the row, and a
 * reference stands above it, so neither link is inside the other.
 */
export function EventRow({ event, onOpen }: { event: FeedRow; onOpen?: () => void }) {
  const now = useNow();
  const actor = event.actor || "engine";
  const what = event.summary || event.type;
  // THE ENGINE'S OWN SENTENCES OFTEN OPEN WITH THEIR ACTOR ("Agent PM
  // finished reflecting"), so a line prefixed with the actor read "Agent PM
  // Agent PM finished...". Where the sentence names them first, the actor IS
  // its opening words, drawn in the actor's weight.
  const opens = what.startsWith(`${actor} `);
  const rest = opens ? what.slice(actor.length) : ` ${what}`;
  // THE HOVER TEXT IS THE DRAWN LINE, built from the same two pieces.
  const said = `${actor}${rest}`;
  // THE LINK SHOWS THE TIME, so its name starts with it (WCAG 2.5.3): a
  // reader who says what they see reaches the row, and hears what happened.
  const at = fmtTime(event.timestamp);
  return (
    <div className={cx("feed-row", event.failed && "failed")}>
      <a
        className="feed-row__open"
        href={href(["live", "events", event.id])}
        onClick={onOpen}
        aria-label={`${at} ${said}`}
        {...emailWords(event.emails)}
      >
        <time
          className="feed-time"
          dateTime={event.timestamp}
          title={`${fmtDateTime(event.timestamp)} · ${relTime(event.timestamp, now)}`}
        >
          {at}
        </time>
      </a>
      <span className="feed-what truncate" title={said}>
        {event.failed && (
          <TriangleAlertGlyph
            size="xs"
            aria-label="failed"
            style={{ display: "inline", color: "var(--color-feedback-danger-ink)", marginRight: 4 }}
          />
        )}
        <span className="feed-actor">{actor}</span>
        <EngineLine text={rest} refs={event.refs} cut emails={event.emails} />
      </span>
    </div>
  );
}

/**
 * A named band of a screen.
 *
 * uilet's `Section` is this, and it brings the half ours never had: the
 * heading is a REAL heading at the level the surrounding surface declares, so
 * a screen's outline has no gaps and nothing inside it counts levels by hand.
 * Ours rendered a `t-heading` span, which is a heading to a reader who can see
 * one and nothing at all to a reader navigating by them.
 *
 * The props keep our names so no caller changes: `hint` is its `description`.
 */
export function Section({
  title,
  hint,
  actions,
  children,
}: {
  title: ReactNode;
  hint?: ReactNode;
  actions?: ReactNode;
  children: ReactNode;
}) {
  return (
    <UiSection title={title} description={hint} actions={actions}>
      {children}
    </UiSection>
  );
}

/**
 * What each refusal MEANS, in the reader's terms.
 *
 * A TABLE OVER THE TYPE, not a chain of string comparisons, and the type is
 * the point: `QueryErrorCode` names the codes the engine can send and was
 * declared, documented and never used to type anything — so a branch comparing
 * against `"unavaliable"` compiled cleanly and quietly rendered the generic
 * failure for a projection that was merely catching up. Two of the nine had no
 * branch at all for the same reason: `closed` told the reader "the engine
 * refused this query", which it did not — the socket went away.
 *
 * `Record<QueryErrorCode, …>` is what makes that checkable: a code added to
 * the type without a sentence here is a compile error.
 */
const REFUSALS: Record<QueryErrorCode, ReactNode> = {
  unauthorized: (
    // `action` IS the spacer-then-control our markup spelled by hand: a
    // Callout puts its control at the trailing edge, so the `spacer` span
    // that used to push the button there has nothing left to do.
    <Callout
      variant="warning"

      action={
        // A BANNER THAT NAMES A REPAIR OFFERS IT. The sign-in comes back to
        // this screen, so somebody who holds the access lands where the
        // refusal was.
        <Button size="small" variant="secondary" leadingIcon={<KeyGlyph />} onClick={goSignIn}>
          Sign in
        </Button>
      }
    >
      {/* ABOUT ACCESS, NOT A TOKEN: what a signed-in reader refused here
          lacks is access — Admin or an app's — and an answer that names it
          is drawn by `RefusedOnAuthority` below instead. */}
      You don’t have access to this.
    </Callout>
  ),
  // NO `icon` ON THIS ONE, OR ON THE THREE BELOW IT. A Callout draws its
  // variant's own mark, and for neutral that is the info glyph and for danger
  // the error glyph — which is exactly what these passed by hand. An icon prop
  // repeating the variant is a second place for the two to disagree.
  unknown_query: <Callout variant="neutral">Not available on this node.</Callout>,
  // A FEATURE THE COMPANY'S PLAN WITHHOLDS (ADR-0209): drawn with its plan
  // page wherever the answer named one (see `QueryState`); this is what is
  // left where it did not.
  feature_withheld: <WithheldNotice feature="" />,
  bad_params: <Callout variant="warning">The engine refused this request.</Callout>,
  unavailable: (
    <Callout variant="neutral">Still catching up. This screen retries on its own.</Callout>
  ),
  not_found: <Callout variant="neutral">Not found. It may have been removed.</Callout>,
  artifact_trashed: (
    <Callout variant="neutral">This artifact is in the trash. Its owner can restore it.</Callout>
  ),
  // A REVISION THIS NODE CANNOT OPEN. The engine's own sentence, which names
  // the key or the document that brings it back, is drawn in its place
  // whenever the answer carries one (see `QueryState`); these are what is
  // left when it does not.
  unreadable_revision: (
    <Callout variant="warning">
      This node’s keyring doesn’t hold the key that revision is sealed under.
    </Callout>
  ),
  unsealed_revision: (
    <Callout variant="warning">That revision is stored without a seal, so it isn’t shown.</Callout>
  ),
  unreadable_fleet_revision: (
    <Callout variant="warning">
      This node doesn’t hold the key the fleet sealed this revision under.
    </Callout>
  ),
  unsealed_fleet_revision: (
    <Callout variant="warning">
      The fleet’s revision arrived without a seal, so this node won’t read it.
    </Callout>
  ),
  unknown_seal_revision: (
    <Callout variant="warning">
      That revision is sealed in a form this build doesn’t read, most likely by a newer build.
    </Callout>
  ),
  timeout: <FailedRead code="timeout" again />,
  // THE TWO THAT HAD NO SENTENCE. Both used to render "the engine refused
  // this query", which is wrong about each of them in a different way.
  // A FAILED READ SAYS WHAT DID NOT LOAD AND OFFERS THE ONE THING A READER
  // CAN DO, ask again: it told them to check logs a dashboard reader usually
  // cannot open, and left a reload as the only way on.
  query_failed: <FailedRead code="query_failed" again />,
  closed: (
    // A SOCKET, drawn as one. `plug` was ours; `Cable` is the nearest thing
    // uilet vendors and says the same thing about a connection that went away.
    <Callout variant="neutral">Connection lost. The screen reloads when it’s back.</Callout>
  ),
};

/**
 * A read that failed or timed out, said as what did not load, with the shared
 * Try again where `again` holds. A screen that draws its own Try again beside
 * the banner passes `again={false}` through [QueryState]'s `ownRetry`.
 */
function FailedRead({ code, again }: { code: "timeout" | "query_failed"; again: boolean }) {
  const action = again ? <TryAgain /> : undefined;
  return code === "timeout" ? (
    <Callout variant="warning" action={action}>
      This didn’t load: the engine didn’t answer in time.
    </Callout>
  ) : (
    <Callout variant="danger" action={action}>
      This didn’t load: the engine failed to answer.
    </Callout>
  );
}

/**
 * Ask again every read on screen that failed (`lib/useQuery.ts`'
 * retryFailedReads): one control for every failed read's banner.
 */
export function TryAgain() {
  return (
    <Button size="small" variant="secondary" onClick={retryFailedReads}>
      Try again
    </Button>
  );
}

/**
 * A refusal on authority that says WHY: the access any one of which would
 * have admitted the reader ("needs Worklet access"), or (where none was named,
 * or the rule is one no access changes) what the deciding rule asks, in its
 * own sentence ([REFUSAL_SENTENCES], keyed by the rule's reason).
 *
 * FROM THE ANSWER, NEVER WRITTEN HERE. The engine's error frame carries the
 * deciding rule's own reason and grants under the keys its REST envelope uses;
 * a sentence naming a permission typed into this file is a second statement
 * of the rule, and it is the one that goes stale the day the rule moves. One
 * sentence for every empty list was exactly that: it told a credential bound
 * to no seat, and a token on a gesture that needs the person, that what they
 * lacked was leading somebody. A reason this build has no sentence for says
 * only that no access would change it.
 *
 * AND IT OFFERS WHAT CLEARS THAT RULE ([remedyFor]), never one control for
 * all of them: Sign in for a reader short of access, which somebody holding it
 * clears; Confirm for a proof gone stale, which the reader clears in this tab;
 * Sign in as yourself for a credential acting as no seat; Try again once an
 * admin has activated an account; Reload for a request this engine's build has
 * no rule for — and nothing at all for a rule no reader can clear from here.
 * It offered Sign in to every one of them, so a reader whose account was not
 * active signed in again to the same refusal.
 */
function RefusedOnAuthority({ refusal }: { refusal: QueryRefusal }) {
  const remedy = remedyFor(refusal.reason, refusal.grants);
  return (
    <Callout
      variant="warning"

      action={remedy.action ? <AuthorityRemedy action={remedy.action} /> : undefined}
    >
      {authorityWords("This answer", refusal)}{" "}
      <span className="t-caption">
        Refused as <InlineCode close=".">{refusal.reason}</InlineCode>
      </span>
    </Callout>
  );
}

/**
 * The one control a refusal on authority offers, each the move that clears its
 * rule. Signing in comes back to this screen, so somebody who holds the access
 * lands where the refusal was; a confirmed step-up replaces the session, which
 * re-dials the socket, and every read on the screen asks again on the
 * reconnect; asking again and reloading reload this screen.
 */
function AuthorityRemedy({ action }: { action: AuthorityAction }) {
  const controls: Record<AuthorityAction, [string, ReactNode, () => void]> = {
    sign_in: ["Sign in", <KeyGlyph />, goSignIn],
    sign_in_yourself: ["Sign in as yourself", <KeyGlyph />, goSignIn],
    confirm: ["Confirm it’s you", <ShieldUserGlyph />, () => void confirmStepUp()],
    try_again: ["Try again", <RefreshCwGlyph />, () => page.reloadInto(location.hash)],
    reload: ["Reload", <RefreshCwGlyph />, () => page.reloadInto(location.hash)],
  };
  const [label, icon, act] = controls[action];
  return (
    <Button size="small" variant="secondary" leadingIcon={icon} onClick={act}>
      {label}
    </Button>
  );
}

/**
 * A condition of the node, told in the engine's own sentence for it: what
 * happened and what to do, which agrees with whether the answer carries a
 * `Retry-After`, so a screen draws it as it stands rather than a guess of its
 * own.
 *
 * `unavailable` covers a node catching up and a refusal no wait clears — a log
 * at its ceiling, a record a node cannot decode, a barrier the storage
 * refused — and the generic banner promises "this screen retries on its own",
 * which for the second would be a promise of a loop. It used to be one fixed
 * sentence sending the reader to another node, which contradicted the engine's
 * own words where every node is refused alike (a full log, maintenance). Drawn
 * for every answer with a sentence, and for one no wait clears without one,
 * which says only what it is.
 */
function RefusedByTheNode({ refusal }: { refusal: LogRefusal }) {
  if (refusal.retryAfter > 0) {
    return <Callout variant="neutral">{refusal.detail}</Callout>;
  }
  return (
    <Callout variant="warning">
      {refusal.detail ?? "Couldn’t load this here, and waiting won’t change that."}
    </Callout>
  );
}

/**
 * What an empty or failed answer means, said precisely.
 *
 * `unauthorized` and a company with no seats are the same empty list and
 * completely different problems; so are `unknown_query` and "nothing has
 * happened yet". Every screen routes its failure through here so the
 * distinction is made once.
 */
export function QueryState({
  error,
  refusal,
  detail,
  featureWithheld,
  loading,
  empty,
  ownRetry = false,
  held = false,
  placeholder = null,
  children,
}: {
  error: string | null;
  /**
   * Why the answer was refused — `useQuery`'s and `useRest`'s own `refusal`.
   * For an `unauthorized` answer the banner then says which grant would have
   * admitted the reader, or that none would; for an `unavailable` one it
   * says the engine's own sentence for the condition, which names what to do
   * and agrees with whether waiting changes it.
   */
  refusal?: QueryRefusal | LogRefusal | null;
  /**
   * The engine's own sentence on a `bad_params` refusal (`useQuery`'s
   * `detail`). Given, the refusal is the ENGINE'S words about what to change
   * rather than this component's guess that the screen asked wrong — a window
   * past the spend history is the reader's to change, not a bug.
   */
  detail?: string;
  /**
   * The feature a `feature_withheld` answer names, with its plan page
   * (`useQuery`'s `featureWithheld`): drawn as the notice that links there.
   */
  featureWithheld?: WithheldRefusal | undefined;
  loading: boolean;
  /**
   * `hint` IS REQUIRED, which is uilet's `EmptyState` rule and the reason this
   * component exists at all: "No model calls" on a window nothing ran in and
   * on a node whose store could not be read are the same headline and
   * completely different problems, and only the second sentence separates
   * them. It was optional while one caller in the tree had no second sentence
   * (`routes/spend/Spend.tsx`); that one now says what to do about it, so the
   * type says what the component always meant.
   */
  empty?: {
    title: ReactNode;
    hint: ReactNode;
    /** The one way on from an empty answer, where the reader has one. */
    action?: ReactNode;
    /**
     * `"none"` where the card the claim sits in already names it with a
     * title of its own, as the kit's `EmptyState` asks of such a claim.
     */
    headingLevel?: "none";
  };
  /**
   * THE SCREEN DRAWS ITS OWN TRY AGAIN beside this state (a Chatlet list's,
   * the slides starters'), so a failed or timed-out banner leaves the shared
   * one out: two "Try again" buttons side by side read as two different things
   * to do.
   */
  ownRetry?: boolean;
  /**
   * THE SCREEN HOLDS AN EARLIER ANSWER, so a read again that fails is said
   * above it and never in its place: somebody may be writing in it.
   */
  held?: boolean;
  /**
   * What stands in the answer's place while it loads, shaped like it (a kit
   * `Skeleton`, a chart's `loading`), so the page does not move when it lands.
   */
  placeholder?: ReactNode;
  children?: ReactNode;
}) {
  // KEYED, so an answer held through a refusal is the same one before it and
  // after: the field somebody is typing in keeps its text and its focus.
  const answer = <Fragment key="answer">{children}</Fragment>;
  if (error && held) {
    return (
      <>
        <QueryState
          error={error}
          refusal={refusal}
          detail={detail}
          featureWithheld={featureWithheld}
          loading={false}
          ownRetry={ownRetry}
        />
        {answer}
      </>
    );
  }
  if (error === "unauthorized" && refusal && !isLogRefusal(refusal)) {
    return <RefusedOnAuthority refusal={refusal} />;
  }
  if (
    error === "unavailable" &&
    refusal &&
    isLogRefusal(refusal) &&
    (refusal.detail || refusal.retryAfter === 0)
  ) {
    return <RefusedByTheNode refusal={refusal} />;
  }
  if (error === "bad_params" && detail) {
    return <Callout variant="warning">The engine refused this request: {detail}</Callout>;
  }
  if (error === "feature_withheld" && featureWithheld) {
    return (
      <WithheldNotice
        feature={featureWithheld.feature}
        planPage={featureWithheld.planPage ?? undefined}
      />
    );
  }
  const code = queryErrorCode(error);
  if (code !== null && code !== "bad_params" && DETAILED_QUERY_ERRORS.has(code) && detail) {
    return <Callout variant="warning">{detail}</Callout>;
  }
  if (ownRetry && (error === "timeout" || error === "query_failed")) {
    return <FailedRead code={error} again={false} />;
  }
  const banner = error ? REFUSALS[error as QueryErrorCode] : undefined;
  if (banner) return <>{banner}</>;
  // A CODE THIS BUILD DOES NOT KNOW. A newer node may send one — the wire
  // evolves additively — and naming it is more use than calling it a refusal.
  if (error) {
    return (
      <Callout variant="danger">
        The engine answered with a code this build does not know ({error}).
      </Callout>
    );
  }
  if (loading) return <>{placeholder}</>;
  if (empty) {
    return (
      // `size="compact"` IS our `inline`, and the default mark is the inbox
      // glyph ours passed by hand — so both props this used to spell are the
      // component's own defaults now.
      <EmptyState
        size="compact"
        headingLevel={empty.headingLevel}
        title={empty.title}
        description={empty.hint}
        action={empty.action}
      />
    );
  }
  return answer;
}

/**
 * A page a pager asked for and did not get, said BESIDE the control that asks
 * it again — never in its place. The pager keeps the cursor the page was
 * asked from (`lib/usePaged.ts`), so the same press reads it; a footer whose
 * banner took the button's place left a reader nothing to press, and nothing
 * to do but reload.
 *
 * A CAPTION, NOT [QueryState]'s BANNER, whose sentences promise what a polled
 * question does — "this screen retries on its own", "the screen reloads when
 * it's back" — where a page the reader asked for once is asked again by the
 * reader alone. Read as an alert, since it lands where the reader pressed.
 */
export function PageFailed({ error }: { error: string }) {
  return (
    <span className="t-caption" role="alert">
      {`Could not read the next page (${error}). Try again.`}
    </span>
  );
}
