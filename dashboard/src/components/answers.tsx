/**
 * The answers a decision row offers in place, each as one control: an ask on
 * a task answered (`AnswerAsk`), an executor parked on a question answered
 * by its turn (`AnswerRunButton`), and a task handed to somebody, the item a
 * stopped seat was on among them (`AssignButton`). Every one is a
 * [WriteButton] over `useAct`, as every control in `writes.tsx` is, and
 * `app/writeGate.test.tsx` renders each for every reader.
 *
 * APART FROM `writes.tsx`, whose other controls only the screens draw: Home
 * draws decision rows, and a module Home fetches comes with every part the
 * app reaches of it (`routes/home/board/registry.test.ts`).
 */

import { emailWords } from "~/app/assistant/fields.ts";
import { usePresentedDialog } from "./dialogPresenter.tsx";
import { useMemo, useState, type ReactNode } from "react";
import {
  Button,
  ChoiceList,
  Composer,
  FormField,
  Input,
  Prose,
  ReadingPaneReasoning,
  Select,
  Stack,
  type SelectOption,
} from "@crewlethq/ui";
import { Modal } from "./Modal.tsx";
import { CornerDownLeftGlyph, UserPlusGlyph } from "@crewlethq/icons/glyphs";
import { RefusalNote, WriteButton, pressable } from "./WriteButton.tsx";
import { useAct } from "~/lib/useAct.ts";
import { isAccessOption, requestOption } from "~/lib/grants.ts";
import { RequestGrantDialog } from "./requestGrant.tsx";
import { AccessGrantDialog } from "~/components/advisorFix.tsx";
import { AskReview } from "./AskReview.tsx";
import { AnswerChoices } from "./AnswerChoices.tsx";
import { AnswerQuestions, useQuestionsDraft } from "./AnswerQuestions.tsx";
import { NotYet, type Later } from "./AskLater.tsx";
import { Recommendation } from "./Recommendation.tsx";
import { useAnswerHold } from "~/lib/useWriteAccess.ts";
import { useQuery } from "~/lib/useQuery.ts";
import { useOrg } from "~/lib/store-hooks.ts";
import { handleLabel, indexOrg } from "~/lib/seats.ts";
import { fmtCivilDay, possessive } from "~/lib/format.ts";
import { CHECKED_WORDS, renderMarkdown, renderTokens } from "~/lib/markdown.ts";
import { runAskTexts, unanswerable, useRunsBoard } from "~/lib/runs.ts";
import { RunQuestion } from "./RunQuestion.tsx";
import { HeldCallButtons } from "./HeldCallButtons.tsx";
import { TokenScope } from "./InlineToken.tsx";
import { ChoiceFace } from "~/ui/SeatAvatar.tsx";
import type {
  ExecutorRow,
  RunAskedQuestion,
  RunQuestionAnswer,
  WorkAskAct,
} from "~/protocol/index.ts";
import { DICTATION_OPEN, useDictation, useDictationBox } from "~/lib/dictation/source.ts";

/**
 * Hand a task to somebody — or to nobody — with a line saying why.
 *
 * CONDITIONAL ON THE VERSION THE PAGE SHOWS (`if_match`): the person chose an
 * assignee looking at this task as it is on screen, and if somebody else moved
 * it in between, the engine refuses rather than overwriting their change —
 * "Changed by somebody else since you opened it". That refusal asks the
 * task's questions again (`protocol/act.ts`), so the page redraws at the
 * version that won and the next press is made against it. The sentence says
 * "somebody else" rather than naming them: the refusal carries the version it
 * lost to, not who wrote it.
 */
export function AssignButton({
  item,
  label,
  version,
  assignee,
}: {
  /**
   * The task's address ([itemAddress]): its key (ENG-42), or its id where
   * another task claimed that key first and the key would hand off the
   * claimant.
   */
  item: string;
  /** What the dialog's words call the task — its key — where `item` is its id. */
  label?: string;
  /** The `task.version` the page is drawn from. */
  version: number;
  /** Who holds it now, or "". */
  assignee: string;
}) {
  const write = useAct("update_work_item");
  const [open, setOpen] = useState(false);
  return (
    <>
      <WriteButton
        write={write}
        size="small"
        variant="secondary"
        leadingIcon={<UserPlusGlyph />}
        showRefusal={false}
        onPress={() => setOpen(true)}
      >
        {assignee ? "Reassign" : "Assign"}
      </WriteButton>
      {open && (
        <AssignDialog
          item={item}
          named={label || item}
          version={version}
          assignee={assignee}
          write={write}
          onClose={() => {
            write.dismiss();
            setOpen(false);
          }}
        />
      )}
    </>
  );
}

/** The value the "nobody" option carries: an empty handle is an unassignment. */
const NOBODY = "";

function AssignDialog({
  item,
  named,
  version,
  assignee,
  write,
  onClose,
}: {
  item: string;
  /** What the dialog's words call the task. */
  named: string;
  version: number;
  assignee: string;
  write: ReturnType<typeof useAct<"update_work_item">>;
  onClose: () => void;
}) {
  const org = useOrg();
  const index = useMemo(() => indexOrg(org), [org]);
  const [who, setWho] = useState(assignee);
  const [reason, setReason] = useState("");
  const options = useMemo<SelectOption[]>(
    () => [
      {
        value: NOBODY,
        label: "Nobody",
        description: "Take it off everybody's queue",
        leading: <ChoiceFace seat={null} />,
      },
      ...index.seats.map((seat) => ({
        value: seat.handle,
        label: seat.name,
        leading: <ChoiceFace seat={seat} />,
        description: handleLabel(seat.handle),
        text: `${seat.name} ${seat.handle}`,
        group: seat.kind === "human" ? "People" : "Agents",
      })),
    ],
    [index],
  );
  const name = index.byHandle.get(who)?.name ?? who;
  // NOBODY HOLDS IT YET: the dialog opens on "Nobody", which is no change, so it
  // says what the press needs rather than naming a holder there is not.
  const blocked =
    who !== assignee
      ? undefined
      : assignee
        ? "Choose somebody other than who holds it now."
        : "Choose who to assign it to.";
  const submit = async () => {
    // THE BUTTON'S OWN GATE, because the dialog is a form Enter submits.
    if (!pressable(write, blocked)) return;
    const result = await write.run(
      {
        item,
        assignee: who,
        if_match: version,
        // A REASON ONLY WITH AN ASSIGNEE, which is the tool's own rule: it
        // is what the new holder is woken with, and nobody is woken by an
        // unassignment.
        ...(who !== NOBODY && reason.trim() ? { reason: reason.trim() } : {}),
      },
      { done: who === NOBODY ? `Unassigned ${named}` : `Assigned ${named} to ${name}` },
    );
    if (result && (result.kind === "applied" || result.kind === "pending")) onClose();
  };
  return (
    <Modal
      open
      size="sm"
      title={`Assign ${named}`}
      icon={<UserPlusGlyph />}
      onClose={onClose}
      onSubmit={() => void submit()}
      footer={
        <>
          <Button variant="secondary" onClick={onClose} disabled={write.busy}>
            Cancel
          </Button>
          <WriteButton
            write={write}
            variant="primary"
            onPress={() => void submit()}
            blocked={blocked}
          >
            {who === NOBODY && assignee !== NOBODY ? "Unassign" : "Assign"}
          </WriteButton>
        </>
      }
    >
      <div className="col gap-3">
        <FormField label="Assignee" htmlFor="assign-who">
          <Select
            id="assign-who"
            ariaLabel="Assignee"
            searchable
            searchPlaceholder="Find a seat"
            value={who}
            options={options}
            onChange={(next) => setWho(String(next))}
          />
        </FormField>
        {who !== NOBODY && (
          <FormField
            label="Why it is theirs now"
            optional
            htmlFor="assign-reason"
            helper="Sent to the new assignee and kept in history."
          >
            <Input
              id="assign-reason"
              value={reason}
              onChange={(event) => setReason(event.target.value)}
            />
          </FormField>
        )}
      </div>
    </Modal>
  );
}

/**
 * How an ask was answered, for the line that replaces its controls.
 *
 * `recommended` is set on a choice that was the asker's own recommendation,
 * which the line says beside it, and `id` names the option, which the options
 * drawn under an answer mark as chosen.
 */
export type AskAnswer =
  | { kind: "choice"; id: string; label: string; recommended: boolean }
  | { kind: "reply"; text: string }
  | { kind: "later"; until: string; reason: string };

/**
 * How an executor's question was answered: as an ask is, or, where it asked
 * several at once, with what each of them was given.
 */
export type RunAnswer =
  | AskAnswer
  | {
      kind: "answers";
      questions: readonly RunAskedQuestion[];
      answers: readonly RunQuestionAnswer[];
    };

/** The value the "Something else" choice carries in the list of options. */
const OTHER = "\u0000other";

/**
 * The longest reply a decision's "Something else" takes. A reply here is one
 * direction for the asker, read into its next turn; the engine's comment
 * ceiling (32 KiB) is the bound on a whole comment and far past what a reader
 * types into a card, so the field counts down from here instead.
 */
const DECISION_REPLY_MAX = 2000;

type AskOption = { id: string; label: string; detail?: string };

/** What a grant option's button says before the engine's words arrive. */
const GRANT_LABEL = "Review the access change";

/**
 * A grant option drawn in the engine's words (ADR-0118), never the asker's:
 * the label and note of the change `advisor_access` builds for the asker.
 */
function useGrantWords(options: readonly AskOption[], seat: string): readonly AskOption[] {
  const grant = options.find((o) => isAccessOption(o.id))?.id;
  const { data } = useQuery("advisor_access", { seat, access: grant }, { enabled: !!grant });
  const words = data?.fix.options[0];
  return useMemo(
    () =>
      options.map((o) =>
        isAccessOption(o.id)
          ? {
              id: o.id,
              label: o.id === grant && words ? words.label : GRANT_LABEL,
              detail: o.id === grant && data ? data.fix.unchanged : undefined,
            }
          : o,
      ),
    [options, grant, words, data],
  );
}

/** What an ask is answered from; see [AnswerAsk]. */
type AnswerAskProps = {
  /**
   * The task's address ([itemAddress]): its key, or its id where another
   * task claimed that key first and the key would answer on the claimant.
   */
  item: string;
  /** What the answer's toast calls the task (its key) where `item` is its id. */
  label?: string;
  /** The ask's comment id, which the answer names. */
  comment: string;
  /** Who asked, by name, for the reply field's placeholder. */
  asker: string;
  /** The ask's options; empty for an ask answered in words. */
  options: readonly { id: string; label: string; detail?: string }[];
  /** The option the asker recommends, if any. */
  recommended?: string;
  open: boolean;
  onOpenChange: (open: boolean) => void;
  /** Called once the engine has the answer. */
  onAnswered: (answer: AskAnswer) => void;
  /** How the answer is laid out; see above. */
  layout?: "line" | "row" | "buttons";
  /** The asker's handle: whose access a grant option would change. */
  askedBy: string;
  /** The question asked, in a sentence: what a dialog that shows a choice first is titled. */
  question?: string;
  /**
   * What one option approves, or undefined where none approves anything. Said
   * by every caller, since leaving it out would send that choice unread.
   */
  act: WorkAskAct | undefined;
  /** All that the question says; empty where the row was sent without it. */
  body: string;
  /** Whether the caller draws `body` whole above the answer. */
  shown?: boolean;
};

/**
 * Answer an ask in place: accept its recommendation, choose another option,
 * or reply in your own words.
 *
 * AT REST, ONE LINE: "Recommended: Greedy only" with Accept and Change.
 * Accept sends the recommended option; Change opens every option with its
 * detail line, plus "Something else", whose field sends a reply instead of a
 * choice. An ask with no recommendation offers Answer in their place, and an
 * ask with no options at all offers Answer, which opens the field alone. While
 * the options are open the recommendation line is hidden: the list says it
 * on the option itself.
 *
 * THE CHOICE IS AN ANSWER TO THE ASK IT BELONGS TO (`answers` names the ask's
 * comment), so the engine checks the option is one the ask offered, closes the
 * ask, and wakes the asker with what was chosen. A reply is the same answer
 * with a body instead of a choice. ONE WRITE FOR THE WHOLE ASK: an ask takes
 * one answer, so every way of sending one goes through the one `useAct`, and
 * nothing else is pressable while it is in flight.
 *
 * A CHOICE THAT APPROVES ONE EXACT THING IS SENT FROM UNDER THE WHOLE QUESTION
 * (`act`, ADR-0125). Where the caller draws the question whole (`shown`: the
 * Inbox's pane) one press sends it as any other; where it draws a headline or a
 * folded comment, the press opens the question and the choice is sent there
 * (`AskReview`), which the button says. Every other answer approves nothing and
 * goes at once: the other options, a reply in words, "Not yet".
 *
 * THE OPEN STATE IS THE CALLER'S, so a card that lists several asks keeps one
 * open at a time: opening one closes whichever was.
 *
 * THREE LAYOUTS OF ONE ANSWER. `line` is the one above, for a thread where
 * an ask is one entry among others. `row` is for a list of decisions, where
 * the row already says the recommendation beside the ask's key
 * ([Recommendation]): at rest it draws only Accept and Change, a filled
 * answer beside an outlined one as every decision row draws its two, and open
 * it is `line`'s open state. `buttons` is for a screen where the question is the
 * whole of what is open (the Inbox's pane): every option is a button that
 * sends it with one press (`AnswerChoices`, which an executor's options are
 * drawn with too), the recommended one first and filled, and
 * "Something else" opens the field in their place. An ask with no options is
 * answered in that field from the start. Whichever the layout, the answer
 * goes through this one write, so the rules above hold for all three.
 */
export function AnswerAsk(props: AnswerAskProps) {
  // A GRANT IS DRAWN IN THE ENGINE'S WORDS, read only where an option is one.
  return props.options.some((o) => isAccessOption(o.id)) ? (
    <GrantAnswer {...props} />
  ) : (
    <AskAnswer {...props} />
  );
}

function GrantAnswer(props: AnswerAskProps) {
  return <AskAnswer {...props} options={useGrantWords(props.options, props.askedBy)} />;
}

function AskAnswer({
  item,
  comment,
  asker,
  options,
  recommended,
  open,
  onOpenChange,
  onAnswered,
  layout = "line",
  label,
  askedBy,
  question,
  act,
  body: asked,
  shown = false,
}: AnswerAskProps) {
  const write = useAct("comment_on_work_item");
  const named = label || item;
  const rec = options.find((o) => o.id === recommended);
  const dictation = useDictation();
  const words = options.length === 0;
  const [chosen, setChosen] = useState<string>(rec?.id ?? (words ? OTHER : ""));
  const [text, setText] = useState("");

  const close = () => {
    write.dismiss();
    setChosen(rec?.id ?? (words ? OTHER : ""));
    onOpenChange(false);
  };

  // SHOWN IN A DIALOG BEFORE IT IS SENT: a grant (ADR-0118), an access key's
  // applied first, a request's answered alone, which the engine saves first; and
  // what approves one exact thing, where the question is not drawn whole here.
  const [showing, setShowing] = useState<string | null>(null);
  const reviewed = (choice: string) => act?.approve === choice && !shown;
  const send = async (choice: string) => {
    const first = isAccessOption(choice) || requestOption(choice) || reviewed(choice);
    if (first && options.some((o) => o.id === choice)) {
      setShowing(choice);
      return;
    }
    await answer(choice);
  };

  const answer = async (choice: string): Promise<boolean> => {
    const option = options.find((o) => o.id === choice);
    const body = text.trim();
    const result = option
      ? await write.run(
          { item, answers: comment, choice: option.id },
          { done: `Answered ${named}: ${option.label}` },
        )
      : await write.run(
          { item, answers: comment, body },
          { done: `Replied to ${asker} on ${named}` },
        );
    if (!result || (result.kind !== "applied" && result.kind !== "pending")) return false;
    onAnswered(
      option
        ? {
            kind: "choice",
            id: option.id,
            label: option.label,
            recommended: option.id === recommended,
          }
        : { kind: "reply", text: body },
    );
    return true;
  };

  // "NOT YET" IS AN ANSWER OF ITS OWN, through the same write (ADR-0122).
  const putOff = async (later: Later): Promise<boolean> => {
    const result = await write.run(
      { item, answers: comment, later },
      { done: `Put off ${named} until ${fmtCivilDay(later.until)}` },
    );
    if (!result || (result.kind !== "applied" && result.kind !== "pending")) return false;
    onAnswered({ kind: "later", until: later.until, reason: later.reason });
    return true;
  };
  const notYet = <NotYet asker={asker} write={write} onSend={putOff} />;

  const other = chosen === OTHER;
  const blocked = other
    ? text.trim()
      ? undefined
      : "Write the reply first."
    : chosen
      ? undefined
      : "Choose an answer first.";
  const submit = () => {
    if (pressable(write, blocked)) void send(chosen);
  };
  // ONE FIELD'S WORDS FOR EVERY LAYOUT: "instead" only beside options it
  // replaces, and one verb for sending an answer.
  // AN ANSWER, WORDED AS ONE: "Tell CTO what you want" read as giving an
  // instruction to the person who asked a question.
  const placeholder = words ? `Answer ${asker}` : `Answer ${asker} in your own words`;
  const actions = (
    <>
      <Button size="small" variant="ghost" onClick={close} disabled={write.busy}>
        Cancel
      </Button>
      <WriteButton
        write={write}
        size="small"
        variant="primary"
        blocked={blocked}
        showRefusal={false}
        onPress={submit}
      >
        {reviewed(chosen) ? "Review and send" : "Send"}
      </WriteButton>
    </>
  );
  const composer = (
    <Composer
      label={words ? `Answer ${asker}` : "Something else"}
      value={text}
      onChange={setText}
      onSubmit={submit}
      maxLength={DECISION_REPLY_MAX}
      placeholder={placeholder}
      disabled={!write.access.can || write.busy}
      actions={actions}
      dictation={dictation}
      autoFocus
    />
  );

  const view = (): ReactNode => {
    if (layout === "buttons") {
      // THE FIELD IN THE OPTIONS' PLACE, once "Something else" opened it, and
      // from the start for an ask that offers none. It takes the focus only
      // when a press opened it: stepping onto an ask with j or k must not drop
      // the reader into a field.
      if (words || open) {
        return (
          <Stack gap={2}>
            <Composer
              label={`Answer ${asker}`}
              value={text}
              onChange={setText}
              onSubmit={submit}
              maxLength={DECISION_REPLY_MAX}
              placeholder={placeholder}
              disabled={!write.access.can || write.busy}
              autoFocus={!words}
              dictation={dictation}
              actions={
                <>
                  {words && notYet}
                  {!words && (
                    <Button size="small" variant="ghost" onClick={close} disabled={write.busy}>
                      Cancel
                    </Button>
                  )}
                  <WriteButton
                    write={write}
                    size="small"
                    variant="primary"
                    blocked={text.trim() ? undefined : "Write the reply first."}
                    showRefusal={false}
                    onPress={submit}
                  >
                    Send
                  </WriteButton>
                </>
              }
            />
            <RefusalNote write={write} />
          </Stack>
        );
      }
      return (
        <AnswerChoices
          write={write}
          options={options}
          recommended={recommended}
          pending={write.busy ? chosen : null}
          onChoose={(choice) => {
            setChosen(choice);
            void send(choice);
          }}
          onSomethingElse={() => {
            setChosen(OTHER);
            onOpenChange(true);
          }}
          beside={notYet}
        />
      );
    }

    if (!open) {
      const row = layout === "row";
      return (
        <div className={row ? "decision-answer decision-answer--row" : "decision-answer"}>
          {!row && <Recommendation options={options} recommended={recommended} />}
          <span className="decision-answer-actions">
            {rec && (
              <WriteButton
                write={write}
                size="small"
                variant="primary"
                showRefusal={false}
                onPress={() => void send(rec.id)}
              >
                {reviewed(rec.id) ? "Review and accept" : "Accept"}
              </WriteButton>
            )}
            <WriteButton
              write={write}
              size="small"
              variant={rec ? "secondary" : "primary"}
              showRefusal={false}
              pressing={false}
              blocked={write.busy ? "Your answer to this ask is being sent" : undefined}
              onPress={() => onOpenChange(true)}
            >
              {/* ANSWER, NOT REPLY: the comment the ask sits on offers Reply,
                  which says something WITHOUT answering, and two Replies on
                  one card did two different things. */}
              {rec ? "Change" : "Answer"}
            </WriteButton>
            {notYet}
          </span>
          <RefusalNote write={write} />
        </div>
      );
    }

    return (
      <div className="decision-answer is-open">
        {words ? (
          composer
        ) : (
          <ChoiceList
            label="Answers"
            value={chosen}
            onChange={setChosen}
            disabled={!write.access.can || write.busy}
            options={[
              ...options.map((o) => ({
                value: o.id,
                label: o.label,
                detail: o.detail,
                tag: o.id === recommended ? "Recommended" : undefined,
              })),
              {
                value: OTHER,
                label: "Something else",
                detail: "Reply in your own words instead.",
                separated: true,
                panel: composer,
              },
            ]}
            footer={other ? undefined : actions}
          />
        )}
        <RefusalNote write={write} />
      </div>
    );
  };

  const requested = showing ? requestOption(showing) : null;
  const applied = () => {
    if (!showing) return;
    setShowing(null);
    void answer(showing);
  };
  // One write, the answer; the dialog stays open on a refusal.
  const sendShown = async () => {
    if (showing && (await answer(showing))) setShowing(null);
  };
  const unsent = () => {
    write.dismiss();
    setShowing(null);
  };
  const approving = options.find((o) => o.id === showing && reviewed(o.id));
  const dialog =
    showing &&
    (approving ? (
      <AskReview
        comment={comment}
        question={question ?? approving.label}
        body={asked}
        option={approving}
        write={write}
        onClose={unsent}
        onSend={() => void sendShown()}
      />
    ) : requested ? (
      <RequestGrantDialog
        option={requested}
        question={question ?? "Grant this permission?"}
        onClose={unsent}
        onGrant={() => void sendShown()}
        granting={write.busy}
        outcome={<RefusalNote write={write} />}
      />
    ) : (
      <AccessGrantDialog
        seat={askedBy}
        access={showing}
        question={question ?? "Allow this access?"}
        onClose={() => setShowing(null)}
        onApplied={applied}
      />
    ));
  return (
    <>
      {view()}
      {dialog}
    </>
  );
}

/**
 * Answer an executor that stopped to ask a person something, by its turn,
 * which reaches it whatever woke the turn that launched it, chat thread or
 * none.
 *
 * `pending` IS THE ORDINARY ANSWER: the answer is on the seat's inbox and the
 * node holding the seat launches the executor again with it, which the
 * executor's own record says once it has.
 */
export function AnswerRunButton({
  run,
  seat,
  variant = "secondary",
}: {
  /** The parked executor: its turn and the question it asks, which the answer names. */
  run: AnsweredRun;
  /** Whose executor it is, by name, for the dialog's title. */
  seat: string;
  /** Filled where Answer is the row's one answer (a decision row), outlined beside other controls. */
  variant?: "primary" | "secondary";
}) {
  // WHO MAY ANSWER IS THE SEAT'S RULE, for the question and a held call alike
  // (`useAnswerHold`): held with who may, on hover and on keyboard focus.
  const held = useAnswerHold(run.agent_handle);
  // DRAWN WHERE THE SCREEN PRESENTS IT, outside a table's layer host (`dialogPresenter.tsx`).
  const [dialog, show] = usePresentedDialog();
  // A RUN HOLDING A CALL FOR APPROVAL is answered through the approvals
  // route: its own answer is refused for a held call.
  if (run.held_call)
    return (
      <HeldCallButtons
        id={run.held_call.id}
        seat={run.agent_handle}
        fixed={run.held_call.fixed}
        approvers={run.held_call.approvers}
        act={run.held_call.act}
        emails={run.emails}
      />
    );
  return (
    <>
      <Button
        tooltip
        size="small"
        variant={variant}
        leadingIcon={<CornerDownLeftGlyph />}
        disabledReason={held}
        onClick={(event) => {
          // A ROW OR A CARD IS OFTEN AN ANCHOR: the press is this button's.
          event.preventDefault();
          event.stopPropagation();
          show(<AnswerRunDialog run={run} seat={seat} onClose={() => show(null)} />);
        }}
      >
        Answer
      </Button>
      {dialog}
    </>
  );
}

/**
 * What the answer dialog is handed of a parked executor: a durable row, or a
 * live entry, which does not name the question.
 */
type AnsweredRun = Pick<
  ExecutorRow,
  | "agent_handle"
  | "turn_id"
  | "asked_in"
  | "question"
  | "question_context"
  | "decision"
  | "questions"
  | "held_call"
  | "emails"
>;

/**
 * The executor's question as the Inbox reads it: its title (`RunQuestion`),
 * its context as Markdown, the executor's recommendation, and, for a question
 * that asked to choose, its options as the buttons an ask's are
 * (`AnswerChoices`), each answering with one press. "Something else", and an
 * open question from the start, answers in words. Several questions at once are
 * fields of one form (`AnswerQuestions`), sent together.
 *
 * READ OFF THE EXECUTOR'S DURABLE ROW where the dialog has it, because THE
 * ANSWER NAMES THE QUESTION DRAWN (`asked_in`), and the live projection a
 * seat's page draws from does not: until the row is read, nothing is
 * sent ([unanswerable]). An executor that has moved on to another question
 * refuses the answer `conflict`, in the engine's words, and the refusal asks
 * the durable row again, so the dialog then draws the question it asks now
 * over that sentence.
 */
function AnswerRunDialog({
  run,
  seat,
  onClose: close,
}: {
  run: AnsweredRun;
  seat: string;
  onClose: () => void;
}) {
  // ITS OWN WRITE: a presented dialog is drawn away from the button that opened it.
  const write = useAct("answer_executor");
  const { dictation, refusal: dictating } = useDictationBox();
  const onClose = () => {
    write.dismiss();
    close();
  };
  const board = useRunsBoard();
  const shown = board.data?.runs.find((r) => r.turn_id === run.turn_id) ?? run;
  const question = (shown.question ?? "").trim();
  const context = shown.question_context.trim();
  const decision = shown.decision;
  const options = decision?.options ?? [];
  const recommended = options.find((o) => o.id === decision?.recommended);
  // "SOMETHING ELSE" OPENED THE FIELD in the options' place; a question with
  // no options is answered in it from the start.
  const [open, setOpen] = useState(false);
  const questions = shown.questions ?? [];
  const several = useQuestionsDraft(questions);
  const asForm = questions.length > 0;
  const inWords = !asForm && (options.length === 0 || open);
  const [chosen, setChosen] = useState<string | null>(null);
  const [answer, setAnswer] = useState("");
  const notYet = unanswerable(shown);
  const unwritten = answer.trim() ? undefined : "Write the answer first.";
  // THE SEND IS IN THE FOOTER, apart from the field, so it waits for words the
  // field is still taking down.
  const blocked =
    notYet ?? (asForm ? several.held : dictating === null ? unwritten : DICTATION_OPEN);
  const send = async (
    args: { choice: string } | { answer: string } | { answers: RunQuestionAnswer[] },
  ) => {
    const result = await write.run(
      { turn_id: run.turn_id, launch_id: shown.asked_in, ...args },
      { done: `Sent your answer to ${possessive(seat)} executor` },
    );
    if (result && (result.kind === "applied" || result.kind === "pending")) onClose();
  };
  const submit = () => {
    // THE BUTTON'S OWN GATE, for the dialog's submit.
    if (!pressable(write, blocked)) return;
    void send(asForm ? { answers: several.answers } : { answer: answer.trim() });
  };
  return (
    <Modal
      open
      size="md"
      title={`Answer ${possessive(seat)} executor`}
      icon={<CornerDownLeftGlyph />}
      onClose={onClose}
      // SEVERAL ANSWERS GO BY THEIR BUTTON ALONE: Enter on one choice would send
      // a form filled in halfway.
      onSubmit={inWords ? submit : undefined}
      footer={
        <>
          <Button variant="secondary" onClick={onClose} disabled={write.busy}>
            Cancel
          </Button>
          {(inWords || asForm) && (
            <WriteButton
              write={write}
              variant="primary"
              showRefusal={false}
              onPress={submit}
              blocked={blocked}
            >
              {questions.length > 1 ? "Send answers" : "Send answer"}
            </WriteButton>
          )}
        </>
      }
      // ONE PLACE for all three ways to answer: a choice is pressed in the body.
      outcome={<RefusalNote write={write} />}
    >
      <TokenScope texts={runAskTexts(shown)}>
        {/* THE WHOLE FORM where the question can repeat an email: its options are
            the run's words too. */}
        <div className="col gap-3" {...emailWords(shown.emails)}>
          {question && <RunQuestion question={question} as="dialog" />}
          {context && (
            <Prose as="div" measure="none" className="prose md">
              {renderMarkdown(context, { ...CHECKED_WORDS, scoped: true })}
            </Prose>
          )}
          {recommended && decision?.rationale && (
            <ReadingPaneReasoning
              title={
                <>
                  {`${seat} recommends `}
                  <strong>{renderTokens(recommended.label, "recommended", "text", true)}</strong>
                </>
              }
            >
              <p>{renderTokens(decision.rationale, "reasoning", "checked", true)}</p>
            </ReadingPaneReasoning>
          )}
          {asForm ? (
            <AnswerQuestions
              questions={questions}
              draft={several}
              disabled={!write.access.can || write.busy}
            />
          ) : inWords ? (
            <FormField
              label="Your answer"
              htmlFor="answer-run-text"
              helper="The executor carries on with your answer."
            >
              {(field) => (
                <Composer
                  id={field.id}
                  aria-describedby={field.describedBy}
                  label="Your answer"
                  rows={5}
                  value={answer}
                  autoFocus={open}
                  onChange={setAnswer}
                  dictation={dictation}
                />
              )}
            </FormField>
          ) : (
            <AnswerChoices
              write={write}
              showRefusal={false}
              options={options}
              recommended={decision?.recommended}
              pending={write.busy ? chosen : null}
              blocked={notYet}
              onChoose={(choice) => {
                setChosen(choice);
                void send({ choice });
              }}
              onSomethingElse={() => setOpen(true)}
            />
          )}
        </div>
      </TokenScope>
    </Modal>
  );
}
