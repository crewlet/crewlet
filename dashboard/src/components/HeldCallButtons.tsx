/**
 * The three answers to a call a run holds for approval (ADR-0077): Allow
 * once, Always allow and Deny, each sent through `POST /mcp-approvals/{id}`.
 *
 * ONE SET OF BUTTONS for every place a parked run is answered (a decision
 * row, the live run's banner, a seat's page), because the run's own answer
 * (`answer_executor`) is refused for a held call: a surface that drew a
 * held call's run with the run's Answer offered a button the engine refuses.
 */

import { useEffect, useState } from "react";
import { Button, Text, useToast } from "@crewlethq/ui";
import { emailWords } from "~/app/assistant/fields.ts";
import { Modal } from "./Modal.tsx";
import type { DelegatedAct } from "~/contract/delegated.ts";
import type { McpHeldWhole } from "~/contract/mcp.ts";
import { releaseRequestOf } from "~/lib/delegation.ts";
import { answerHeldCall, heldAnswerWords, readHeldCall, type HeldAnswer } from "~/lib/heldCall.ts";
import { refusalText } from "~/lib/refusal.ts";
import { useAnswerHold } from "~/lib/useWriteAccess.ts";
import { readThroughWaits } from "~/protocol/rest.ts";
import { GrowthDecisionReview, isGrowthAct } from "./growth/GrowthDecisionReview.tsx";
import { HeldCallWhole } from "./HeldCallWhole.tsx";

/*
 * HELD FOR A READER THE ENGINE DOES NOT ADMIT, through the rule the run's own
 * Answer is held by (`useAnswerHold`): drawn, and disabled with who may answer.
 */
export function HeldCallButtons({
  id,
  seat,
  fixed = false,
  approvers = "",
  act,
  emails,
  onAnswered,
}: {
  /** The held call, as its row names it (`held_call.id`). */
  id: string;
  /** The seat whose run holds the call, by handle: who may answer is its rule. */
  seat: string;
  /**
   * A call its tool asks about every time (an SSH operate command, a merge, a
   * deploy): answered Allow once or Deny alone, Allow once after reading the
   * whole call.
   */
  fixed?: boolean;
  /**
   * Who answers it where not the seat's lead (`ssh`, `release`): the engine
   * decides, so nothing is held here.
   */
  approvers?: string;
  /** What approving it does: a merge's or a deploy's review reads its request, not its JSON. */
  act?: DelegatedAct | undefined;
  /** What the run holds of its agent's emails, which the call read whole can repeat (`emailWords`). */
  emails?: string | undefined;
  /**
   * What the answer did, said, and whether it is settled (false where the
   * engine could not confirm the delivery, and answering again is safe).
   * Left out, the words are said in a toast.
   */
  onAnswered?: (words: string, settled: boolean) => void;
}) {
  const toast = useToast();
  const leadsHold = useAnswerHold(seat);
  // A CALL WITH ITS OWN APPROVERS is decided by the engine, which names them.
  const held = approvers ? undefined : leadsHold;
  const [busy, setBusy] = useState<HeldAnswer | null>(null);
  const [reviewing, setReviewing] = useState(false);
  // A GROWTH DECISION is read and decided on its card: spend, publish or account admin.
  const growth = isGrowthAct(act);
  // ONLY A REVIEWED FIXED CALL NAMES THE DIGEST: any other answer is sent as
  // the id and the answer alone, as an MCP tool's held call always was.
  const answer = async (how: HeldAnswer, ...reviewed: [] | [argumentsSha256: string]) => {
    setBusy(how);
    try {
      const sent = await answerHeldCall(id, how, ...reviewed);
      const words = heldAnswerWords(how, sent);
      const settled = sent.outcome !== "unknown";
      if (onAnswered) onAnswered(words, settled);
      else toast.show({ variant: settled ? "success" : "warning", title: words });
    } catch (err) {
      toast.show({
        variant: "danger",
        title: "The answer was not taken",
        message: refusalText(err),
      });
    } finally {
      setBusy(null);
    }
  };
  return (
    <>
      <Button
        size="small"
        variant="primary"
        tooltip
        loading={busy === "once"}
        disabled={busy !== null}
        disabledReason={held}
        onClick={() => (fixed || growth ? setReviewing(true) : void answer("once"))}
      >
        {growth ? "Review and decide" : fixed ? "Review and allow once" : "Allow once"}
      </Button>
      {fixed || growth ? null : (
        <Button
          size="small"
          variant="secondary"
          tooltip
          loading={busy === "always"}
          disabled={busy !== null}
          disabledReason={held}
          onClick={() => void answer("always")}
        >
          Always allow
        </Button>
      )}
      {/* OUTLINED LIKE ALWAYS ALLOW: a ghost Deny beside two framed answers read as held. */}
      <Button
        size="small"
        variant="secondary"
        tooltip
        loading={busy === "deny"}
        disabled={busy !== null}
        disabledReason={held}
        onClick={() => void answer("deny")}
      >
        Deny
      </Button>
      {reviewing && growth ? (
        <GrowthDecisionReview
          id={id}
          emails={emails}
          onClose={() => setReviewing(false)}
          onAnswered={(words, settled) =>
            onAnswered
              ? onAnswered(words, settled)
              : toast.show({ variant: settled ? "success" : "warning", title: words })
          }
        />
      ) : reviewing ? (
        <HeldCallReview
          id={id}
          act={act}
          emails={emails}
          onClose={() => setReviewing(false)}
          onAllow={(digest) => {
            setReviewing(false);
            void answer("once", digest);
          }}
        />
      ) : null}
    </>
  );
}

/* THE WHOLE CALL, READ BEFORE ALLOW ONCE (`HeldCallWhole.tsx`). */
function HeldCallReview({
  id,
  act,
  emails,
  onClose,
  onAllow,
}: {
  id: string;
  act: DelegatedAct | undefined;
  emails: string | undefined;
  onClose: () => void;
  onAllow: (argumentsSha256: string) => void;
}) {
  const [whole, setWhole] = useState<McpHeldWhole | null>(null);
  const [failed, setFailed] = useState<string>("");
  // READ AGAIN AFTER A WAIT THE ENGINE NAMED for it ([readThroughWaits]), the
  // dialog still reading meanwhile; closed, it reads nothing more.
  useEffect(() => {
    const ctl = new AbortController();
    readThroughWaits((signal) => readHeldCall(id, signal), ctl.signal).then(
      (read) => !ctl.signal.aborted && setWhole(read),
      (err: unknown) => !ctl.signal.aborted && setFailed(refusalText(err)),
    );
    return () => ctl.abort();
  }, [id]);
  const request = whole ? releaseRequestOf(act, whole.arguments) : null;
  return (
    <Modal
      open
      title={
        request?.act === "pr_merge"
          ? "Review the merge"
          : request?.act === "deploy"
            ? "Review the deploy"
            : "Review the call"
      }
      size="lg"
      onClose={onClose}
      footer={
        <>
          <Button variant="ghost" onClick={onClose}>
            Cancel
          </Button>
          <Button
            variant="primary"
            disabled={!whole}
            onClick={() => whole && onAllow(whole.arguments_sha256)}
          >
            Allow once
          </Button>
        </>
      }
    >
      {failed ? (
        <Text as="p" variant="body">
          {failed}
        </Text>
      ) : whole ? (
        <div {...emailWords(emails)}>
          <HeldCallWhole whole={whole} act={act} />
        </div>
      ) : (
        <Text as="p" variant="body">
          Reading the call.
        </Text>
      )}
    </Modal>
  );
}
