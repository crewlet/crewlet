/** A tool call an executor holds for the reader's approval. */

import { GrowthDecision, isGrowthAct } from "~/components/growth/GrowthDecisionReview.tsx";
import { useState } from "react";
import { Inline, ReadingPaneLead, ReadingPaneOutcome, ReadingPaneTitle } from "@crewlethq/ui";
import { HeldCallTitle, holdLine } from "~/components/DecisionRow.tsx";
import { HeldCallButtons } from "~/components/HeldCallButtons.tsx";
import { HeldCommand } from "~/components/HeldCommand.tsx";
import {
  EscalationNote,
  ReleaseAnswerNote,
  ReleaseRequestFacts,
} from "~/components/Delegation.tsx";
import { delegationEscalated, isReleaseAct, releaseRequestOf } from "~/lib/delegation.ts";
import { type HeldCallSubject, heldCallTitle, heldCommandOf, heldRunCall } from "~/lib/heldCall.ts";
import { runAskTexts } from "~/lib/runs.ts";
import { useFocusLanding } from "~/lib/focusLanding.ts";
import { RunQuestion } from "~/components/RunQuestion.tsx";
import { TokenScope } from "~/components/InlineToken.tsx";
import { CHECKED_WORDS, renderMarkdown } from "~/lib/markdown.ts";
import type { HeldRow, KindProps } from "./pane.ts";
import { RunLink, StandingLine } from "./RunLines.tsx";

/**
 * An executor parked on a call held for approval: the call as its question
 * describes it, with a command for a server beside it for whoever may approve
 * it (`HeldCommand`), then the call's own answers (`HeldCallButtons`, through
 * `POST /mcp-approvals/{id}`, which asks for a step-up when one is due). No
 * reply and no "Something else": the run's own answer is refused for a held
 * call, and the call is decided by the people its approval admits.
 */
export function HeldRunPane({ row, frame, index, now, onSettled }: KindProps<HeldRow>) {
  const { run } = row.subject;
  const held = run.held_call;
  const [said, setSaid] = useState<{ words: string; settled: boolean } | null>(null);
  const landing = useFocusLanding(said !== null);
  const question = (run.question ?? "").trim();
  const context = run.question_context.trim();
  // AN ESCALATION READS ITS DELEGATES BEFORE THE CALL (ADR-0125): who put it
  // to people, what each answered, and why it reached them.
  const escalated = delegationEscalated(held);
  // A MERGE OR A DEPLOY is drawn from its arguments where this reader is sent
  // them, each value as text, and else by the engine's words like any call.
  const release = isReleaseAct(held.act) ? held.act : null;
  const request = releaseRequestOf(held.act, run.held_arguments);
  const command = heldCommandOf(run);
  const call: HeldCallSubject = heldRunCall(run) ?? { tool: held.tool, server: held.server };
  const title = heldCallTitle(call);
  return (
    <TokenScope texts={runAskTexts(run)}>
      <>
        {frame.byline(
          <>
            <strong>{frame.name}</strong>
            {"’s executor asks to make a call"}
            {frame.task && <> on {frame.task}</>}
          </>,
        )}
        <StandingLine run={run} index={index} />
        {escalated && (
          <EscalationNote delegation={escalated} name={(h) => index.byHandle.get(h)?.name ?? h} />
        )}
        {/* ONE TITLE FOR A HELD CALL, the list's and Home's (`heldCallTitle`);
            the engine's own question keeps its marks and links. */}
        {title === question ? (
          <RunQuestion question={question} />
        ) : (
          <ReadingPaneTitle>
            <HeldCallTitle call={call} />
          </ReadingPaneTitle>
        )}
        {request ? (
          <ReleaseRequestFacts request={request} />
        ) : (
          context && (
            <ReadingPaneLead>
              {renderMarkdown(context, { ...CHECKED_WORDS, scoped: true })}
            </ReadingPaneLead>
          )
        )}
        {command && <HeldCommand held={command} />}
        {release && (
          <ReleaseAnswerNote
            act={release}
            agent={frame.name}
            rule={held.delegation?.rule ?? null}
            drawn={request !== null}
          />
        )}
        {said && (
          <ReadingPaneOutcome {...landing} tone={said.settled ? "done" : "pending"}>
            {said.words}
          </ReadingPaneOutcome>
        )}
        {said?.settled ? null : isGrowthAct(held.act) ? (
          // A GROWTH DECISION is read and decided on its card, here in the pane.
          <GrowthDecision
            id={held.id}
            onAnswered={(words, settled) => {
              setSaid({ words, settled });
              onSettled("Answered", undefined, !settled);
            }}
          />
        ) : (
          <Inline gap={2}>
            <HeldCallButtons
              id={held.id}
              seat={run.agent_handle}
              fixed={held.fixed}
              approvers={held.approvers}
              act={held.act}
              emails={run.emails}
              onAnswered={(words, settled) => {
                setSaid({ words, settled });
                onSettled("Answered", undefined, !settled);
              }}
            />
          </Inline>
        )}
        <RunLink turnId={run.turn_id} hold={holdLine(run, now)} />
      </>
    </TokenScope>
  );
}
