/**
 * "Needs your decision" — the first few things only this reader can settle,
 * each answerable where it stands.
 *
 * WHAT IT HOLDS: the open asks put to this person and the executors parked
 * on a question to them (the engine's `decisions`), and the seats the engine
 * stopped for a spent token budget that THIS reader can resolve, by raising
 * the ceiling or handing the item on (`seatDecisionsFor` decides which).
 * Newest first, three of them (as many as fit where the reader sized the card),
 * and the Inbox for the rest: the card's foot says how many more wait there,
 * under the last decision it shows, where a reader looks for the next.
 *
 * AND WHAT THEY MAY UNBLOCK, under it: the parked runs this reader may
 * answer, as the seat's lead or an administrator, that wait on somebody else
 * (a delegate, a colleague). The engine lists them on the reader's own
 * record and says which they are (`lib/decisions.ts`), so they are drawn as a
 * second group, "Waiting on others, you can answer", with the same review and
 * controls, and counted by neither the card's figure nor the badge: nobody has
 * asked the reader yet. One its delegates escalated, or left past their
 * deadline, is the reader's to decide and is in the first group.
 *
 * NEVER A ZERO FOR NOBODY: an anonymous reader has no record and no
 * decisions, and the card says what would give them some rather than drawing
 * an empty list that claims to have looked. An UNBOUND reader is somebody
 * (their record is their login) and is asked like anybody; but no decision is
 * put to a sign-in that holds no seat, so where nothing is listed the card
 * says that plainly, and how to sign in as somebody who is asked, rather
 * than "when an agent asks you something", which no agent ever will.
 */

import { useState } from "react";
import { Tag } from "@crewlethq/ui";
import { TriangleAlertGlyph } from "@crewlethq/icons/glyphs";
import { DecisionList } from "~/components/DecisionRow.tsx";
import { UnboundRemedy } from "~/components/UnboundRemedy.tsx";
import {
  decisionSubjects,
  splitDecisions,
  type DecisionSubject,
  type SeatCondition,
} from "~/lib/decisions.ts";
import type { ViewerState } from "~/lib/viewer.ts";
import type { QueryErrorCode } from "~/contract/errors.ts";
import type { DecisionsAnswer, LogRefusal, QueryRefusal } from "~/protocol/index.ts";
import { WidgetCard, WidgetQuery, gapsOf, useReportLeft, useWidgetSized } from "./board/kit.tsx";

/** What a reader signed in as nobody is told: a decision is a person's, so
 *  there is nothing to list until the browser is somebody. */
export const NOBODY_SENTENCE = "Sign in to see your decisions.";

/** How many decisions the card shows at its content's height. */
export const HOME_DECISIONS = 3;

/** The heading over what the reader may answer that waits on somebody else. */
export const OTHERS_HEADING = "Waiting on others, you can answer";

/** What a sign-in holding no seat is told where nothing is listed. */
export const NO_SEAT_SENTENCE = "No decision is put to this sign-in: it holds no seat.";

export function Decisions({
  viewer,
  answer,
  error,
  refusal,
  loading,
  seatConditions,
  now,
}: {
  viewer: ViewerState;
  answer: DecisionsAnswer | null;
  error: QueryErrorCode | null;
  /** Why the read was refused, beside `error`: what `QueryState` names. */
  refusal: QueryRefusal | LogRefusal | null;
  loading: boolean;
  seatConditions: readonly SeatCondition[];
  now: number;
}) {
  const { yours: subjects, others } = splitDecisions(decisionSubjects(answer, seatConditions));
  const total = typeof answer?.total === "number" ? answer.total + seatConditions.length : null;
  // THE INBOX IS WORKLET'S: an asked person without Worklet answers here and
  // on the task, and a link to a screen that would only say it is closed to
  // them is not a way in. Nothing listed, nothing to go on to.
  const foot = viewer.worklet && Boolean(viewer.owner) && subjects.length + others.length > 0;
  const sized = useWidgetSized();
  const [othersShown, setOthersShown] = useState<number | null>(null);

  return (
    <WidgetCard
      from="inbox"
      icon={<TriangleAlertGlyph size="sm" className="home-decisions-icon" />}
      title={
        <>
          Needs your decision
          {total !== null && total > 0 && (
            <Tag size="xs" variant="warning" className="home-card-count">
              {`${total.toLocaleString()}${answer?.capped ? "+" : ""}`}
            </Tag>
          )}
        </>
      }
      open={foot ? { label: "Open inbox", to: INBOX } : null}
    >
      {!viewer.owner && !viewer.loading ? (
        <p className="home-card-note">{NOBODY_SENTENCE}</p>
      ) : (
        <WidgetQuery
          error={error}
          refusal={refusal}
          loading={loading && !answer}
          gaps={gapsOf([answer])}
          // WHAT THE CARD IS FOR, not "nothing" a third time: the greeting
          // and the figure above already say none is waiting.
          empty={
            subjects.length === 0 && others.length === 0
              ? viewer.unbound
                ? {
                    headingLevel: "none",
                    title: NO_SEAT_SENTENCE,
                    hint: <UnboundRemedy to="be asked here" />,
                  }
                : {
                    headingLevel: "none",
                    title: "No decisions waiting",
                    hint: "When an agent asks you something, it appears here with the way to answer.",
                  }
              : undefined
          }
        >
          {subjects.length > 0 ? (
            <FittedDecisions
              subjects={subjects}
              total={total ?? subjects.length}
              capped={Boolean(answer?.capped)}
              decider={viewer.owner}
              now={now}
            />
          ) : (
            <p className="home-card-note home-card-note--lead">
              {viewer.unbound ? NO_SEAT_SENTENCE : "Nothing waits on you."}
            </p>
          )}
          {others.length > 0 && (
            <section
              aria-label={OTHERS_HEADING}
              className={
                sized ? "home-decisions-others home-decisions-others--fit" : "home-decisions-others"
              }
              // Sized, the group has what the reader's own leave; with no room for one, it is not drawn.
              style={sized && othersShown === 0 ? { visibility: "hidden" } : undefined}
            >
              <h4 className="home-decisions-others-head t-label">
                {OTHERS_HEADING}
                <Tag size="xs" variant="neutral" className="home-card-count">
                  {(answer?.answerable ?? others.length).toLocaleString()}
                </Tag>
              </h4>
              <FittedDecisions
                subjects={others}
                total={answer?.answerable ?? others.length}
                capped={false}
                decider={viewer.owner}
                now={now}
                onShown={setOthersShown}
              />
            </section>
          )}
        </WidgetQuery>
      )}
    </WidgetCard>
  );
}

const INBOX = ["inbox"];

/**
 * One group of decisions fitted to the card: the first few at its content's
 * height, as many as fit when the reader sized it, and the rest counted in
 * the card's foot.
 */
function FittedDecisions({
  subjects,
  total,
  capped,
  decider,
  now,
  onShown,
}: {
  subjects: readonly DecisionSubject[];
  /** How many there are in all, listed or not. */
  total: number;
  capped: boolean;
  decider: string;
  now: number;
  /** Hears how many waiting decisions show, where the card is sized. */
  onShown?: (shown: number) => void;
}) {
  const sized = useWidgetSized();
  const [fitted, setFitted] = useState<number | null>(null);
  const shown = sized ? (fitted ?? subjects.length) : Math.min(subjects.length, HOME_DECISIONS);
  useReportLeft({ count: Math.max(0, total - shown), capped });
  return (
    <DecisionList
      subjects={subjects}
      decider={{ handle: decider }}
      now={now}
      limit={sized ? undefined : HOME_DECISIONS}
      clampTitles
      onFit={
        sized
          ? (n) => {
              setFitted(n);
              onShown?.(n);
            }
          : undefined
      }
    />
  );
}
