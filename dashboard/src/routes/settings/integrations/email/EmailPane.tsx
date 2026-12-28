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
import { useConfigReloadAccess, useConfigWriteAccess } from "~/lib/useWriteAccess.ts";
import { EmailAlarms } from "~/routes/settings/NodeAlarms.tsx";
import { andList } from "~/lib/words.ts";
import { LiftDialog, OffDialog, StopDialog } from "./dialogs.tsx";
import { EmailSheet } from "./EmailSheet.tsx";
import { Entries } from "./Entries.tsx";
import { EmailSettings, Systems } from "./Settings.tsx";
import { emailOf, lackingIn, placeProblems, switchPlan, type EmailForm } from "./settings.ts";
import { cameAndWent, sentenceOf, type Standing } from "./state.ts";
import { Missing, Passed } from "./Tests.tsx";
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
  StopWords,
} from "./words.tsx";

/** What the page asks or changes at the moment. */
type Asking =
  | { readonly kind: "form"; readonly form: EmailForm }
  | { readonly kind: "on" | "off" | "stop" }
  | { readonly kind: "lift"; readonly stop: EmailStop }
  | null;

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
  const begin = (next: Asking) => {
    write.reset();
    setAsking(next);
  };
  const close = () => setAsking(null);
  const saved = write.state.kind === "saved";
  // A SAVE CLOSES THE SHEET OR THE QUESTION: its toast says that it is applying.
  useEffect(() => {
    if (saved) setAsking((now) => (now?.kind === "on" ? now : null));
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
  const editable = access.can || access.block !== "managed";
  const held = access.can ? undefined : access.reason;
  const stopAccess = useConfigReloadAccess();
  const stopHeld = stopAccess.can ? undefined : stopAccess.reason;
  const on = status ? status.enabled : email?.enabled === true;

  const header = (
    <ObjectHeader
      kind="Built into Crewlet"
      icon="plug"
      mark={<EmailMark size={36} />}
      title={EMAIL_NAME}
      status={<EmailDot standing={standing} />}
      description={EMAIL_LINE}
      facts={
        status?.domain
          ? [{ label: "Addresses end with", value: `@${status.domain}`, token: true }]
          : undefined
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
    begin({ kind: "on" });
    write.submit(switchPlan(true));
  };
  const turningOn =
    asking?.kind === "on" &&
    (write.busy || (write.state.kind === "saved" && write.state.standing === "applying"));
  const named = (status?.nodes.length ?? 0) > 1;
  const setUp = standing !== null && standing.state !== "unset";
  return (
    <>
      {header}
      <HeadingLevelProvider level={3}>
        <div className="int-tab">
          {status && standing ? (
            <Stand
              status={status}
              standing={standing}
              lacking={email ? lackingIn(email) : []}
              editable={editable}
              held={held}
              stopHeld={stopHeld}
              turningOn={turningOn}
              onSetUp={() => begin({ kind: "form", form: "setup" })}
              onTurnOn={turnOn}
              onStop={() => begin({ kind: "stop" })}
              onLift={(stop) => begin({ kind: "lift", stop })}
              button={button}
            />
          ) : (
            <>
              <QueryState error={reading.error} refusal={reading.refusal} loading={false} />
              {(on || stop) && (
                <Unread
                  stop={stop}
                  held={stopHeld}
                  onStop={() => begin({ kind: "stop" })}
                  onLift={(stop) => begin({ kind: "lift", stop })}
                  button={button}
                />
              )}
            </>
          )}
          {asking?.kind === "on" && <SwitchRefused write={write} onReload={reread} />}
          {setUp && status && (
            <>
              <Alarms />
              <Missing standing={standing} wayIn={status.on ? status.way_in : null} named={named} />
              {status.on && <Passed things={standing.rest} named={named} />}
              {status.domain && <Entries entries={status.entries} />}
              {status.enabled && <Usage budgets={status.budgets} />}
              <Systems systems={status.systems} />
            </>
          )}
          <QueryState error={config.error} refusal={config.refusal} loading={false}>
            {setUp && email && (
              <EmailSettings
                email={email}
                editable={editable}
                held={held}
                onEdit={(form) => begin({ kind: "form", form })}
              />
            )}
          </QueryState>
          {on && editable && (
            <div className="int-google-disconnect">
              <Button
                size="small"
                variant="danger"
                disabledReason={held}
                onClick={() => begin({ kind: "off" })}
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
            setAsking(stop && { kind: "lift", stop });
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
      <Problems title="Email can’t be turned on yet" problems={placeProblems(problems).rest} />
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
          <p>Nothing is lost: what waits, waits.</p>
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
          {status.way_in?.last && (
            <p>
              The last one from outside came <AgoTime value={status.way_in.last} />.
            </p>
          )}
        </>
      );
      break;
    case "waiting":
      tone = "warning";
      act = stop;
      more = waitingWords(status, standing).map((line) => <p key={line}>{line}</p>);
      break;
    case "off":
      if (lacking.length > 0) {
        title = "Email isn’t set up completely";
        act = editable ? setUp("Finish the setup") : null;
        more = (
          <>
            <p>Still to choose: {andList(lacking)}.</p>
            {elsewhere}
          </>
        );
        break;
      }
      act = editable
        ? { label: "Turn on email", variant: "primary", held, onPress: onTurnOn, busy: turningOn }
        : null;
      more = (
        <>
          <p>
            Once it is on, each mail server tests itself, and opens its door as soon as every test
            says yes.
          </p>
          {editable ? <p>{fileNote(true)}</p> : elsewhere}
        </>
      );
      break;
    default:
      act = editable ? setUp("Set up email") : null;
      more = (
        <>
          <p>
            Two models read every email before it goes any further, and agents answer whoever writes
            to them.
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
  held,
  onStop,
  onLift,
  button,
}: {
  stop: EmailStop | null;
  held: string | undefined;
  onStop: () => void;
  onLift: (stop: EmailStop) => void;
  button: RefObject<HTMLButtonElement | null>;
}) {
  return stop ? (
    <State
      tone="danger"
      title={sentenceOf({ state: "stopped", open: [] })}
      act={liftAct(held, () => onLift(stop))}
      button={button}
    >
      <p>
        <StopWords stop={stop} />
      </p>
    </State>
  ) : (
    <State
      tone="neutral"
      title="Email is on in the settings"
      act={stopAct(held, onStop)}
      button={button}
    >
      <p>It can be stopped while how it stands can’t be read.</p>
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

/** What comes in and what leaves while something is missing. */
function waitingWords(status: EmailStatusAnswer, standing: Standing): string[] {
  const { open, receives, sendingHeld } = standing;
  if (open.length === 0)
    return [
      "Each mail server tests itself now, which takes a minute or two, and opens its door once " +
        "every test says yes.",
    ];
  if (!status.on) return ["Nothing comes in and nothing leaves until then."];
  return [
    receives
      ? "Emails come in all the same."
      : "No server takes email yet. Each opens its door by itself once every test says yes.",
    ...(sendingHeld ? ["What your agents write waits until this is mended."] : []),
  ];
}
