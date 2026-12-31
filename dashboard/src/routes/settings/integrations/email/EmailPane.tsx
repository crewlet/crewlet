/**
 * Company › Integrations › Email: whether agents have email and the one thing to do next, then
 * what that rests on: each mail server's tests, the entries for the DNS, the budgets, the
 * settings.
 *
 * EVERY YES AND NO IS THE ENGINE'S (`email_status`), in its words; `state.ts` works out which
 * sentence stands on top. The settings are the company document's and are written like every
 * other (`settings.ts`), so under a system that manages them they are only read here.
 *
 * THE STOP IS NO SETTING but a record of the fleet's, so it is offered while email is on to
 * whoever may change the settings, also where another system writes them, and also where how
 * email stands can't be read.
 */

import { useCallback, useEffect, useRef, useState, type ReactNode, type RefObject } from "react";
import {
  Button,
  Callout,
  HeadingLevelProvider,
  Link,
  Skeleton,
  type CalloutVariant,
} from "@crewlethq/ui";
import { ObjectHeader } from "~/app/frame/ObjectHeader.tsx";
import { AgoTime } from "~/components/AgoTime.tsx";
import { QueryState } from "~/components/common.tsx";
import { SettingWriteStatus } from "~/components/SettingWriteStatus.tsx";
import type { EmailStatusAnswer, EmailStop } from "~/contract/email.ts";
import { useQuery } from "~/lib/useQuery.ts";
import { useSettingWrite } from "~/lib/useSettingWrite.ts";
import {
  useConfigReloadAccess,
  useConfigWriteAccess,
  useManagedConfig,
} from "~/lib/useWriteAccess.ts";
import { andList } from "~/lib/words.ts";
import { EmailAlarms } from "~/routes/settings/NodeAlarms.tsx";
import { marked } from "~/ui/Problems.tsx";
import { LiftDialog, OffDialog, StopDialog } from "./dialogs.tsx";
import { EmailSheet } from "./EmailSheet.tsx";
import { Entries } from "./Entries.tsx";
import { EmailSettings, Systems } from "./Settings.tsx";
import { emailOf, lackingIn, placeProblems, switchPlan, type EmailForm } from "./settings.ts";
import {
  cameAndWent,
  canTurnOn,
  DOOR_OPENS,
  reasonsOf,
  sentenceOf,
  STOPPED,
  type Standing,
} from "./state.ts";
import { Missing, Passed, Servers } from "./Tests.tsx";
import { Usage } from "./Usage.tsx";
import type { EmailReading } from "./use.ts";
import {
  EMAIL_LINE,
  EMAIL_NAME,
  EmailDot,
  EmailMark,
  fileNote,
  NEEDS_HREF,
  Problems,
  REREAD,
  STOP_KEEPS,
  StopWords,
} from "./words.tsx";

/** What the page asks in a dialog: a change of the settings, or the stop, which is none. */
type Change = { readonly kind: "form"; readonly form: EmailForm } | { readonly kind: "off" };
type Asking =
  Change | { readonly kind: "stop" } | { readonly kind: "lift"; readonly stop: EmailStop } | null;

export function EmailPane({ reading }: { reading: EmailReading }) {
  const { status, standing, stop, reload, tell } = reading;
  const config = useQuery("config", undefined, { refetchOnFocus: true });
  const { refetch: rereadConfig } = config;
  const reread = useCallback(() => {
    rereadConfig();
    reload();
  }, [rereadConfig, reload]);
  const write = useSettingWrite({ reread: REREAD, onApplied: reread });
  const [asking, setAsking] = useState<Asking>(null);
  // WHOSE THE PAGE'S ONE WRITE IS: the button's that turns email on, or a dialog's.
  const [turning, setTurning] = useState(false);
  const change = (next: Change) => {
    write.reset();
    setTurning(false);
    setAsking(next);
  };
  const close = () => setAsking(null);
  const saved = write.state.kind === "saved";
  // A SAVE CLOSES THE DIALOG IT WAS MADE IN: its toast says that it is applying.
  useEffect(() => {
    if (saved) setAsking((now) => (now?.kind === "form" || now?.kind === "off" ? null : now));
  }, [saved]);
  // THE BUTTON THAT TURNS EMAIL OFF GOES WITH IT, so the focus moves to the one that stays.
  const button = useRef<HTMLButtonElement>(null);
  const turnedOff = saved && asking?.kind === "off";
  useEffect(() => {
    if (turnedOff) return () => button.current?.focus();
    return undefined;
  }, [turnedOff]);

  const email = config.data ? emailOf(config.data) : null;
  const access = useConfigWriteAccess();
  const editable = useManagedConfig() === null;
  // ANOTHER CHANGE WOULD CUT OFF THE ONE THAT IS OUT. The stop is none, and waits for nothing.
  const held = !access.can
    ? access.reason
    : write.busy
      ? "The last change is being saved."
      : undefined;
  const stopAccess = useConfigReloadAccess();
  const stopHeld = stopAccess.can ? undefined : stopAccess.reason;
  // NULL WHERE NOBODY CAN SAY IT, which is no reason to hide the way to the stop.
  const on = status ? status.enabled : email ? email.enabled === true : null;

  const header = (
    <ObjectHeader
      kind="Built into Crewlet"
      icon="plug"
      mark={<EmailMark size={36} />}
      title={EMAIL_NAME}
      status={<EmailDot reading={reading} />}
      description={EMAIL_LINE}
      facts={
        status?.domain ? [{ label: "Addresses at", value: status.domain, token: true }] : undefined
      }
    />
  );
  // THE STOP WAITS FOR NO SETTINGS: they are only waited for where the next step rests on them.
  const read = status
    ? status.enabled || status.stop || config.data || !config.loading
    : !reading.loading;
  if (!read)
    return (
      <>
        {header}
        <Skeleton variant="text" rows={6} label="Loading how email stands" />
      </>
    );

  const turnOn = () => {
    setTurning(true);
    write.submit(switchPlan(true));
  };
  const turningOn =
    turning &&
    (write.busy || (write.state.kind === "saved" && write.state.standing === "applying"));
  const named = (status?.nodes.length ?? 0) > 1;
  const setUp = standing !== null && standing.state !== "unset";
  const askStop = () => setAsking({ kind: "stop" });
  const askLift = (stop: EmailStop) => setAsking({ kind: "lift", stop });
  return (
    <>
      {header}
      <HeadingLevelProvider level={3}>
        <div className="int-tab">
          <QueryState error={reading.error} refusal={reading.refusal} loading={false} />
          {status && standing ? (
            <>
              {reading.error && (
                <p className="t-caption">
                  What stands here was read <AgoTime value={reading.readAt} />.
                </p>
              )}
              <Stand
                status={status}
                standing={standing}
                lacking={email ? lackingIn(email) : []}
                editable={editable}
                held={held}
                stopHeld={stopHeld}
                turningOn={turningOn}
                onSetUp={() => change({ kind: "form", form: "setup" })}
                onTurnOn={turnOn}
                onStop={askStop}
                onLift={askLift}
                button={button}
              />
            </>
          ) : (
            (stop || on !== false) && (
              <Unread
                stop={stop}
                on={on}
                held={stopHeld}
                onStop={askStop}
                onLift={askLift}
                button={button}
              />
            )
          )}
          {turning && <SwitchRefused write={write} onReload={reread} />}
          {setUp && status && (
            <>
              <Alarms />
              <Missing status={status} standing={standing} named={named} />
              {status.on && (
                <>
                  <Servers nodes={status.nodes} />
                  <Passed things={standing.passed} named={named} />
                </>
              )}
              {status.domain && <Entries entries={status.entries} />}
              {status.enabled && <Usage budgets={status.budgets} />}
              <Systems systems={status.systems} domain={status.domain} />
            </>
          )}
          <QueryState error={config.error} refusal={config.refusal} loading={false}>
            {setUp && email && (
              <EmailSettings
                email={email}
                editable={editable}
                held={held}
                onEdit={(form) => change({ kind: "form", form })}
              />
            )}
          </QueryState>
          {on && editable && (
            <div className="int-email-off">
              <Button
                size="small"
                variant="danger"
                disabledReason={held}
                onClick={() => change({ kind: "off" })}
              >
                Turn off email
              </Button>
              <p className="t-caption">
                In the settings, for a while or for good. To end it everywhere at once, stop it.
              </p>
            </div>
          )}
        </div>
      </HeadingLevelProvider>
      {asking?.kind === "form" && (
        <EmailSheet form={asking.form} write={write} onClose={close} onReload={reread} />
      )}
      {asking?.kind === "off" && <OffDialog write={write} onClose={close} onReload={reread} />}
      {asking?.kind === "stop" && (
        <StopDialog
          onClose={close}
          onFailed={reload}
          onStopped={(stop) => {
            tell(stop);
            close();
          }}
        />
      )}
      {asking?.kind === "lift" && (
        <LiftDialog
          stop={asking.stop}
          on={on}
          onClose={close}
          onFailed={reload}
          onStands={(stop) => {
            tell(stop);
            if (stop) askLift(stop);
            else close();
          }}
        />
      )}
    </>
  );
}

/** What the engine raises of email while something is wrong, with the server it is about. */
function Alarms() {
  const fleet = useQuery("fleet", undefined, { pollMs: 60_000 });
  return fleet.data ? <EmailAlarms answer={fleet.data} /> : null;
}

/** Why the switch wasn't turned: each rule of the settings in the way, or what the save says. */
function SwitchRefused({
  write,
  onReload,
}: {
  write: ReturnType<typeof useSettingWrite>;
  onReload: () => void;
}) {
  const problems = write.state.kind === "refused" ? write.state.problems : undefined;
  if (problems && problems.length > 0)
    return (
      <Callout variant="danger" title="Email can’t be turned on yet" live="assertive">
        <Problems problems={placeProblems(problems).rest} />
      </Callout>
    );
  return (
    <SettingWriteStatus
      write={write}
      unchanged="Email is on already in the company’s settings."
      onReload={onReload}
      answersWarning
    />
  );
}

/** What the one button does, where there is one. */
interface Act {
  label: string;
  /** Loud where it is the next thing to do. */
  variant: "primary" | "danger";
  held: string | undefined;
  onPress: () => void;
  busy?: boolean;
}

const stopAct = (held: string | undefined, onPress: () => void): Act => ({
  label: "Stop email",
  variant: "danger",
  held,
  onPress,
});

const liftAct = (held: string | undefined, onPress: () => void): Act => ({
  label: "Let email go on",
  variant: "primary",
  held,
  onPress,
});

/**
 * One sentence that says how email stands, what follows from it, and the one button to press.
 *
 * ONE BUTTON IN ONE PLACE, whatever it is for at the moment, so that the focus is still on it
 * when a dialog has changed the state under it.
 */
function Stand({
  status,
  standing,
  lacking,
  editable,
  held,
  stopHeld,
  turningOn,
  onSetUp,
  onTurnOn,
  onStop,
  onLift,
  button,
}: {
  status: EmailStatusAnswer;
  standing: Standing;
  /** What email can't be on without and the settings don't have. */
  lacking: readonly string[];
  editable: boolean;
  held: string | undefined;
  stopHeld: string | undefined;
  turningOn: boolean;
  onSetUp: () => void;
  onTurnOn: () => void;
  onStop: () => void;
  onLift: (stop: EmailStop) => void;
  button: RefObject<HTMLButtonElement | null>;
}) {
  const setUp = (label: string): Act => ({ label, variant: "primary", held, onPress: onSetUp });
  const stop = stopAct(stopHeld, onStop);
  const elsewhere = !editable && <p>It is set up and turned on where the company is described.</p>;
  // WHAT KEEPS EMAIL OFF BESIDE THE SWITCH, in the engine's words: no press here changes it.
  const besides = reasonsOf(status).map(({ key, title, said }) => (
    <p key={key}>{marked(`${title} ${said}`.trim())}</p>
  ));

  // WHEN ONE CAME, NEVER THAT THEY COME: what let it in may be gone since, as an MX entry can.
  const last = status.way_in?.last && (
    <p>
      The last one from outside came <AgoTime value={status.way_in.last} />.
    </p>
  );

  let tone: CalloutVariant = "neutral";
  let title = sentenceOf(standing);
  let act: Act | null;
  let more: ReactNode;
  switch (standing.state) {
    case "stopped": {
      const standingStop = status.stop!;
      tone = "danger";
      act = liftAct(stopHeld, () => onLift(standingStop));
      more = (
        <>
          <p>
            <StopWords stop={standingStop} />
          </p>
          <p>{STOP_KEEPS}</p>
          {!status.enabled && <p>Email is off in the settings as well.</p>}
        </>
      );
      break;
    }
    case "on":
      tone = "success";
      act = stop;
      more = (
        <>
          {status.budgets && <p>{cameAndWent(status.budgets)}</p>}
          {last}
        </>
      );
      break;
    case "waiting": {
      const [taken, ...left] = waitingWords(status, standing);
      tone = "warning";
      act = stop;
      more = (
        <>
          <p>{taken}</p>
          {standing.receives && last}
          {left.map((line) => (
            <p key={line}>{line}</p>
          ))}
        </>
      );
      break;
    }
    case "off":
      if (lacking.length > 0) {
        title = "Email isn’t set up completely";
        act = editable ? setUp("Finish the setup") : null;
        more = (
          <>
            {besides}
            <p>Still to choose: {andList(lacking)}.</p>
            {elsewhere}
          </>
        );
        break;
      }
      act =
        editable && canTurnOn(status)
          ? {
              label: "Turn on email",
              variant: "primary",
              held: turningOn ? undefined : held,
              onPress: onTurnOn,
              busy: turningOn,
            }
          : null;
      more = (
        <>
          {besides}
          <p>
            Once it is on, each mail server tests itself, and opens its door when its tests say yes.{" "}
            {DOOR_OPENS}
          </p>
          {act && <p>{fileNote(true)}</p>}
          {elsewhere}
        </>
      );
      break;
    default:
      act = editable ? setUp("Set up email") : null;
      more = (
        <>
          {besides}
          <p>
            Agents answer whoever writes to them, and in the company’s own work they also write
            first. One model reads every email that an agent is to read or has written, before it
            goes any further, and a second one has to agree before one that comes in is refused.
          </p>
          <p>
            It takes a domain for the agents, a server with a public address and two models.{" "}
            <Link external size="inherit" href={NEEDS_HREF}>
              What you need
            </Link>
          </p>
          {elsewhere}
        </>
      );
  }
  return (
    <State tone={tone} title={title} act={act} button={button}>
      {more}
    </State>
  );
}

/** What is left to say and to do while how email stands can't be read. */
function Unread({
  stop,
  on,
  held,
  onStop,
  onLift,
  button,
}: {
  stop: EmailStop | null;
  /** Whether the settings have email on, null where they can't be read either. */
  on: boolean | null;
  held: string | undefined;
  onStop: () => void;
  onLift: (stop: EmailStop) => void;
  button: RefObject<HTMLButtonElement | null>;
}) {
  return stop ? (
    <State tone="danger" title={STOPPED} act={liftAct(held, () => onLift(stop))} button={button}>
      <p>
        <StopWords stop={stop} />
      </p>
      <p>{STOP_KEEPS}</p>
    </State>
  ) : (
    <State
      tone="neutral"
      title={on ? "Email is on in the settings" : "Whether email is on can’t be read"}
      act={stopAct(held, onStop)}
      button={button}
    >
      <p>
        How it stands can’t be read now. The stop may go through all the same, and the page says
        whether it did.
      </p>
    </State>
  );
}

function State({
  tone,
  title,
  act,
  button,
  children,
}: {
  tone: CalloutVariant;
  title: string;
  act: Act | null;
  button: RefObject<HTMLButtonElement | null>;
  children: ReactNode;
}) {
  return (
    <Callout
      variant={tone}
      appearance="quiet"
      live="polite"
      title={title}
      action={
        act && (
          <Button
            ref={button}
            size="small"
            variant={act.variant}
            loading={act.busy}
            disabledReason={act.held}
            onClick={act.onPress}
          >
            {act.label}
          </Button>
        )
      }
    >
      <div className="int-email-stand">{children}</div>
    </Callout>
  );
}

/** While something is missing: first whether email is taken, then whether what agents write leaves. */
function waitingWords(status: EmailStatusAnswer, standing: Standing): string[] {
  const { open, opened, receives, sends } = standing;
  if (!status.on) return ["Nothing comes in and nothing leaves until then."];
  if (!opened && open.length === 0)
    return ["Each mail server tests itself now, which takes a minute or two."];
  if (!opened)
    return [
      `No server takes email now, and what your agents write ${sends ? "leaves all the same" : "waits"}. ` +
        "Each opens its door by itself when its tests say yes.",
      DOOR_OPENS,
    ];
  return [
    !receives
      ? "The door is open, but no email is taken until this is in order. It goes on by itself then."
      : status.way_in?.answer === "yes"
        ? "Email is taken all the same."
        : "Email is taken, but nobody can say yet whether others get in from outside. What to do " +
          "stands below.",
    ...(sends
      ? []
      : [
          open.length > 0
            ? "What your agents write waits, and leaves by itself once this is in order."
            : "What your agents write waits until the last tests have answered.",
        ]),
  ];
}
