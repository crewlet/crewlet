/**
 * What Home asks and derives, as one hook, so the reader's board can draw
 * Home's cards in any order and as often as they place them without asking
 * anything twice.
 *
 * # Three questions, and the rest is pushes
 *
 * `work_flow` (Worklet's history replayed backward from today's census,
 * asked only with Worklet), `token_series` (the spend over the window, by
 * team) and `decisions` (what waits on this person). Who is working, the
 * budget meter and the fleet are the pushes every screen already holds, so
 * nothing here polls for them. The feed asks its own question (`Feed`).
 *
 * ONE PER PAGE. `Home` calls it once and hands it down through
 * `HomeDataProvider`; a card reads it with `useSharedHomeData`.
 */

import { useServicesAsk } from "~/lib/services.ts";
import { createContext, useContext, useMemo } from "react";
import { href, useNavigator } from "~/app/router.tsx";
import { inboxItemPath } from "~/app/routes.ts";
import { useKeptRange } from "~/lib/keptRange.ts";
import { useAssistantContext } from "~/app/assistant/useAssistantContext.ts";
import { choiceKey, urlAction } from "~/app/assistant/urlAction.ts";
import { useQuery } from "~/lib/useQuery.ts";
import { useFrameSession } from "~/lib/frameSession.ts";
import { ownName, useViewer } from "~/lib/viewer.ts";
import { useNow } from "~/lib/clock.ts";
import { useAttention } from "~/lib/useAttention.ts";
import { useAgents, useConnection, useEngineHealth, useOrg } from "~/lib/store-hooks.ts";
import { useSeatDecisions } from "~/lib/decisions.ts";
import { conditionKey, conditionsToDecide } from "~/lib/attention.ts";
import {
  DEFAULT_RANGE,
  HOME_RANGE_SCREEN,
  HOME_RANGES,
  isHomeRange,
  crewOf,
  flowPoints,
  rangeOf,
  statusSentence,
  waitingOf,
} from "./model.ts";
import { gapsOf } from "./board/kit.tsx";

/** How often the decisions are asked again besides the push for the reader's
 *  record, which brings an ask put to them: the beat for what moves them with
 *  no notice to the reader, a parked executor's question among it
 *  (`lib/decisions.ts`). The frame's count asks on the same beat. */
const DECISIONS_POLL_MS = 30_000;

/** The series and the spend move on the scale of minutes. */
const SLOW_POLL_MS = 60_000;

export function useHomeData() {
  const now = useNow();
  const org = useOrg();
  const viewer = useViewer();
  // THE READER IS GREETED BY THEIR OWN NAME, which their directory row holds
  // and the frame's `GET /auth/session` answered (`ownName`), never the
  // seat's, which is the chart's name for a place and often a role: a person
  // with no name was greeted "Good afternoon, Founder". No name, no name.
  const own = ownName(useFrameSession().answer);
  const agents = useAgents();
  const engine = useEngineHealth();
  const { connected, authRejected } = useConnection();
  const attention = useAttention();
  // KEPT FOR THE READER, so Home opens on the range they last chose when the
  // address names none: see `lib/keptRange.ts`.
  const [rangeValue, setRange] = useKeptRange(
    "range",
    HOME_RANGE_SCREEN,
    DEFAULT_RANGE,
    isHomeRange,
    "filter",
  );
  const range = rangeOf(rangeValue);
  // --- assistant page actions (WP12) ---
  // THE PAGE'S ONE RANGE, which every widget with a time axis reads.
  const nav = useNavigator();
  useAssistantContext({
    actions: urlAction("home.range.set", {
      scope: "Home's window (view only)",
      // WRITTEN IN FULL (`kept`): an address with no range opens the reader's
      // own last choice, so "7 days" has to be said to be shown.
      keys: {
        range: { ...choiceKey("Window", HOME_RANGES, "filter", DEFAULT_RANGE), kept: true },
      },
      nav,
    }),
  });
  // --- end assistant page actions (WP12) ---

  const decisions = useQuery("decisions", undefined, {
    enabled: viewer.owner !== "",
    pollMs: DECISIONS_POLL_MS,
    refetchOnInboxOf: viewer.owner,
  });
  // WORKLET'S HISTORY, asked only of a reader holding Worklet: the
  // engine refuses it to anybody else, and the tiles and chart it feeds say
  // what would open them rather than drawing a refusal as a broken read.
  // AND OF A COMPANY RUNNING WORKLET, where the history is: elsewhere
  // the tiles and chart it feeds are not drawn (`Kpis.tsx`'s `KPI_SERVICES`).
  const ask = useServicesAsk();
  const flow = useQuery(
    "work_flow",
    { bucket: "day", points: flowPoints(range) },
    { pollMs: SLOW_POLL_MS, enabled: viewer.worklet && ask.tracker },
  );
  const spend = useQuery(
    "token_series",
    { days: range.days, group: "unit", bucket: "day" },
    { pollMs: SLOW_POLL_MS },
  );

  // NO CREW BEFORE THE FIRST STATE: the rows arrive with the org's snapshot,
  // and counted before it every tile and sentence said "0 of 0".
  const known = org !== null;
  const crew = useMemo(() => (known ? crewOf(agents) : null), [known, agents]);
  // THE STOPPED SEATS, SPLIT BY WHO CAN ACT: the ones this reader can raise
  // or hand on are decisions waiting on them; the rest are conditions they
  // can see and nothing more (`seatDecisionsFor`, which the frame's badge
  // reads through the same hook).
  const seats = useSeatDecisions();
  // WHAT WAITS ON THE READER: the engine's count of their asks and parked
  // runs, and the stopped seats they can act on. Unknown (nobody signed in,
  // or not answered yet) is null, never zero.
  const waiting = viewer.owner
    ? waitingOf(decisions.data, seats.mine, gapsOf([decisions.data]).length > 0)
    : null;
  // THE OTHER CONDITIONS: what the engine raised that a person decides and
  // that is not one of this reader's own decisions: a seat stopped for
  // another reason, a budget near its ceiling. Exactly the Inbox's condition
  // rows (`conditionsToDecide`): the engine's own rows are the sentence's
  // precedence and the engine row's, a stalled round and the parked runs are
  // Live's, and a budget-stopped seat is one of the decisions.
  const raised = conditionsToDecide(attention);
  // A stopped seat counts here exactly when it is not counted as one of the
  // reader's decisions: every one while nothing waits is known, else the ones
  // they cannot act on.
  const conditions =
    raised.length + (waiting ? seats.others.length : seats.mine.length + seats.others.length);
  // WHERE THEY ARE LISTED: the Inbox's "Needs you" group, opened on the
  // one condition when there is exactly one.
  const conditionsHref =
    conditions === 1 && raised.length === 1
      ? href(inboxItemPath(conditionKey(raised[0]!.id)))
      : href(["inbox"]);

  const sentence = statusSentence({
    company: org?.name ?? "",
    known,
    connected,
    authRejected,
    configured: engine?.configured,
    posture: engine?.posture,
    draining: engine?.shutting_down ?? false,
    nodes: engine?.nodes,
    waiting,
    conditions,
    conditionsHref,
    working: crew?.working ?? null,
  });

  return {
    now,
    own,
    agents,
    viewer,
    range,
    setRange,
    decisions,
    flow,
    spend,
    crew,
    seats,
    waiting,
    sentence,
  };
}

export type HomeData = ReturnType<typeof useHomeData>;

/**
 * The one HomeData a page holds, for the widgets drawn on it: Home's own cards
 * share one set of questions however many of them the reader places.
 */
const HomeDataContext = createContext<HomeData | null>(null);
export const HomeDataProvider = HomeDataContext.Provider;

export function useSharedHomeData(): HomeData {
  const data = useContext(HomeDataContext);
  if (!data) throw new Error("A Home widget was drawn outside HomeDataProvider.");
  return data;
}
