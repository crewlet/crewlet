/**
 * A session's plans and task lists, beside its transcript, and the reset of
 * its conversation's plans.
 *
 * WHAT THE HARNESS KEPT, AS IT KEPT IT (`executor_session_plans`): the plan and
 * task files of a harness keeping them apart from its record, read from the
 * session's archive; the newest plan call of one keeping them in its record,
 * read-only; or why a harness keeps none. Every text is the harness's model's
 * words, redacted by the engine, and shown as text.
 *
 * THE RESET IS OFFERED ONLY WHERE IT CAN ACT: a harness keeping its plans in
 * files. One keeping them in its record, never rewritten, or nowhere, has no
 * control at all, and says why in the engine's sentence. Where it can act,
 * the control is drawn for every reader and held with the reason a reader may
 * not press it (`lib/useWriteAccess.ts`). It applies from the conversation's
 * next launch, which the panel says before and after the press.
 */
import { Callout, CodeBlock, Skeleton } from "@crewlethq/ui";
import { EmailsWithheld } from "~/components/EmailsWithheld.tsx";
import { emailWords } from "~/app/assistant/fields.ts";
import { QueryState } from "~/components/common.tsx";
import { WriteButton } from "~/components/WriteButton.tsx";
import type {
  ExecutorSessionPlansAnswer,
  PlanFile,
  PlansReset,
  SessionPlans as Plans,
} from "~/contract/sessions.ts";
import { TRANSCRIPT_QUERY_TIMEOUT_MS } from "~/contract/wire.ts";
import { fmtBytes, fmtDateTime } from "~/lib/format.ts";
import { useAct, type Act } from "~/lib/useAct.ts";
import { useQuery } from "~/lib/useQuery.ts";

/** What a reader is told before a reset is pressed. */
export const RESET_APPLIES = "Applies from the conversation's next launch.";

/** The session `turn` of the seat `handle`: its plans, read once. */
export function SessionPlans({ handle, turn }: { handle: string; turn: string }) {
  const asked = useQuery(
    "executor_session_plans",
    { handle, turn_id: turn },
    {
      enabled: handle !== "" && turn !== "",
      refetchOnReconnect: false,
      waitMs: TRANSCRIPT_QUERY_TIMEOUT_MS,
    },
  );
  const reset = useAct("reset_session_plans");
  return (
    <section className="col gap-2" aria-label="Plans and task lists">
      <h4 className="t-label">Plans and task lists</h4>
      {asked.loading && !asked.data && (
        <Skeleton variant="text" rows={2} label="Loading this session's plans" />
      )}
      <QueryState
        error={asked.error}
        refusal={asked.refusal}
        loading={asked.loading && !asked.data}
      >
        {asked.data && (
          <SessionPlansView answer={asked.data} handle={handle} turn={turn} reset={reset} />
        )}
      </QueryState>
    </section>
  );
}

/** What a read of a session's plans answered, and its reset, which `reset` makes. */
export function SessionPlansView({
  answer,
  handle,
  turn,
  reset,
}: {
  answer: ExecutorSessionPlansAnswer;
  handle: string;
  turn: string;
  reset: Act<"reset_session_plans">;
}) {
  const { plans } = answer;
  return (
    <div className="col gap-2">
      <EmailsWithheld said={[answer.emails_withheld]} />
      {answer.session.shed_note && (
        <Callout variant="info">
          <strong>Plan files left out of the session.</strong> {answer.session.shed_note}
        </Callout>
      )}
      {answer.state !== "read" ? (
        <Callout variant="warning">
          <strong>Its plans could not be read.</strong> {answer.why}
        </Callout>
      ) : (
        // WITHHELD, said above, is no session that kept none.
        !answer.emails_withheld && (
          <div {...emailWords(answer.session.emails)}>
            <PlanFiles plans={plans} />
          </div>
        )
      )}
      {answer.reset && <ResetRecorded reset={answer.reset} />}
      {plans.resettable ? (
        <ResetControl handle={handle} turn={turn} reset={reset} />
      ) : (
        <p className="t-caption">They cannot be reset: {plans.not_resettable}.</p>
      )}
    </div>
  );
}

/** The files read, or why there are none. */
function PlanFiles({ plans }: { plans: Plans }) {
  if (plans.kind === "none") return <p className="t-caption">{plans.why}.</p>;
  return (
    <div className="col gap-1">
      {plans.kind === "in_record" && (
        <p className="t-caption">Read-only, {plans.why}: its newest plan is shown.</p>
      )}
      {plans.files.length === 0 ? (
        <p className="t-caption">This session kept no plan or task list.</p>
      ) : (
        plans.files.map((file, i) => (
          <PlanFileView key={`${file.path ?? file.tool}#${i}`} file={file} />
        ))
      )}
      {plans.cut && <p className="t-caption">{PLANS_CUT[plans.cut]}</p>}
    </div>
  );
}

/** Why a read of plans ends before they do. */
const PLANS_CUT: Record<NonNullable<Plans["cut"]>, string> = {
  entries: "More plan files follow than one read shows.",
  bytes: "The plans are cut at what one read shows.",
  read: "The session's archive is past what one read takes: nothing after this was read.",
};

/** One plan file, or the plan call that wrote one. */
export function PlanFileView({ file }: { file: PlanFile }) {
  const label = file.path ?? `${file.tool ?? "plan"} call`;
  return (
    <div className="thread-entry">
      <div className="row gap-1 wrap">
        <span className="mono t-caption">{label}</span>
        {file.at && <span className="t-caption">{fmtDateTime(file.at)}</span>}
      </div>
      {file.text !== "" && <CodeBlock plain focusWhenScrollable label={label} code={file.text} />}
      {file.cut && (
        <p className="t-caption">
          Shown up to {fmtBytes(new TextEncoder().encode(file.text).length)} of its{" "}
          {fmtBytes(file.bytes)}.
        </p>
      )}
    </div>
  );
}

/** Who reset the conversation's plans, when, and what it does to this session. */
export function ResetRecorded({ reset }: { reset: PlansReset }) {
  const effect = reset.pending
    ? "This session's next launch starts without these plans."
    : "These plans were written since.";
  return (
    <p className="t-caption">
      Reset by {reset.by} on {fmtDateTime(reset.at)}. {effect} {reset.applies}
    </p>
  );
}

/** The reset, held with the reason this reader may not press it. */
function ResetControl({
  handle,
  turn,
  reset,
}: {
  handle: string;
  turn: string;
  reset: Act<"reset_session_plans">;
}) {
  return (
    <div className="row gap-2 wrap">
      <WriteButton
        write={reset}
        size="small"
        variant="secondary"
        onPress={() =>
          void reset.run({ handle, turn_id: turn }, { done: "Reset this conversation's plans" })
        }
      >
        Reset plans
      </WriteButton>
      <span className="t-caption">{RESET_APPLIES}</span>
    </div>
  );
}
