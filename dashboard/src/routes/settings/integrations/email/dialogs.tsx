/**
 * Stopping agents' email on every server, letting it go on, and turning it off in the settings:
 * each asks once.
 *
 * THE STOP IS A RECORD OF THE FLEET'S and no setting (`PUT` and `DELETE /email/stop`): it holds
 * a moment later on every server, whoever writes the settings. A lift names the stop that was on
 * screen, so that one which somebody set since is never lifted unread.
 */

import { useState } from "react";
import { FormField, Text, Textarea, useToast } from "@crewlethq/ui";
import { FormRefused, useMarkedFields } from "~/components/FormRefused.tsx";
import { ConfirmModal } from "~/components/Modal.tsx";
import { Refused } from "~/components/Refused.tsx";
import { SettingWriteStatus } from "~/components/SettingWriteStatus.tsx";
import { EMAIL_STOP_REASON_MAX_RUNES, type EmailStop } from "~/contract/email.ts";
import { textLength } from "~/lib/instructions.ts";
import { refusalText } from "~/lib/refusal.ts";
import type { SettingWrite } from "~/lib/useSettingWrite.ts";
import { rest, RestError } from "~/protocol/rest.ts";
import { switchPlan } from "./settings.ts";
import { fileNote, STOP_KEEPS, StopWords } from "./words.tsx";

const STOP_PATH = "/email/stop";

export function StopDialog({
  onClose,
  onStopped,
  onFailed,
}: {
  onClose: () => void;
  /** The stop that stands now: this one, or the one of whoever was faster. */
  onStopped: (stop: EmailStop) => void;
  /** The stop may stand or not: what is on screen is asked for again. */
  onFailed: () => void;
}) {
  const toast = useToast();
  const [reason, setReason] = useState("");
  const [asked, setAsked] = useState(false);
  const [busy, setBusy] = useState(false);
  const [refused, setRefused] = useState("");
  const why = reason.trim();
  const length = textLength(why);
  const wrong =
    why === ""
      ? "Write why, for whoever finds email stopped."
      : length > EMAIL_STOP_REASON_MAX_RUNES
        ? `Shorten it to ${EMAIL_STOP_REASON_MAX_RUNES} characters.`
        : undefined;
  const { id, goToMarked } = useMarkedFields();

  async function stop() {
    setAsked(true);
    if (wrong) goToMarked();
    if (wrong || busy) return;
    setBusy(true);
    setRefused("");
    try {
      const answer = (await rest.put(STOP_PATH, { reason: why })) as {
        stop: EmailStop;
        already: boolean;
      };
      toast.show({
        variant: answer.already ? "info" : "success",
        title: answer.already
          ? "Email is stopped already, and that stop stays as it is"
          : "Email is stopped on every server",
      });
      onStopped(answer.stop);
    } catch (err) {
      setRefused(refusalText(err));
      setBusy(false);
      onFailed();
    }
  }

  return (
    <ConfirmModal
      open
      shape="framed"
      size="sm"
      destructive
      title="Stop email on every server?"
      confirmLabel="Stop email"
      submitting={busy}
      onClose={onClose}
      onConfirm={stop}
      outcome={
        asked && wrong ? (
          <FormRefused title="Email wasn’t stopped" />
        ) : (
          <Refused>{refused}</Refused>
        )
      }
    >
      <Text as="p">
        Nothing comes in and nothing leaves until an administrator lets email go on. {STOP_KEEPS}
      </Text>
      <div id={id}>
        <FormField
          label="Why"
          helper="For whoever finds email stopped."
          error={asked ? wrong : undefined}
          limit={{ length, max: EMAIL_STOP_REASON_MAX_RUNES }}
        >
          {(field) => (
            <Textarea
              id={field.id}
              aria-describedby={field.describedBy}
              aria-invalid={field.invalid || undefined}
              error={field.invalid}
              autoResize
              rows={2}
              value={reason}
              readOnly={busy}
              onChange={(e) => setReason(e.target.value)}
            />
          )}
        </FormField>
      </div>
    </ConfirmModal>
  );
}

export function LiftDialog({
  stop,
  on,
  onClose,
  onStands,
  onFailed,
}: {
  stop: EmailStop;
  /** Whether the settings have email on, which lifting a stop doesn't change: null for unread. */
  on: boolean | null;
  onClose: () => void;
  /** What stands now: nothing once it is lifted, else the stop that somebody set since. */
  onStands: (stop: EmailStop | null) => void;
  onFailed: () => void;
}) {
  const toast = useToast();
  const [busy, setBusy] = useState(false);
  const [refused, setRefused] = useState("");

  async function lift() {
    if (busy) return;
    setBusy(true);
    setRefused("");
    try {
      await rest.del(STOP_PATH, undefined, { "If-Match": `"${stop.version}"` });
      toast.show({ variant: "success", title: "The stop is lifted" });
      onStands(null);
    } catch (err) {
      setBusy(false);
      const engine = err instanceof RestError && !err.unanswered ? err : null;
      // SOMEBODY LIFTED IT ALREADY, which is what was asked for.
      if (engine?.code === "not_found") return onStands(null);
      setRefused(refusalText(err));
      if (engine?.code === "version_moved" && engine.body.stop)
        onStands(engine.body.stop as EmailStop);
      else onFailed();
    }
  }

  return (
    <ConfirmModal
      open
      title="Let email go on?"
      confirmLabel="Let email go on"
      submitting={busy}
      onClose={onClose}
      onConfirm={lift}
      outcome={<Refused>{refused}</Refused>}
    >
      <Text as="p">
        <StopWords stop={stop} />
      </Text>
      <Text as="p">
        {on === null
          ? "Whether there is email then is what the company’s settings say."
          : on
            ? "Each mail server tests itself again, which takes a minute or two. Then emails come in, and what waited leaves."
            : "Email is off in the settings as well, so it stays off until it is turned on there."}
      </Text>
    </ConfirmModal>
  );
}

export function OffDialog({
  write,
  onClose,
  onReload,
}: {
  /** The page's one write of the settings, which this one's confirm drives. */
  write: SettingWrite;
  onClose: () => void;
  onReload: () => void;
}) {
  return (
    <ConfirmModal
      open
      destructive
      title="Turn off email?"
      confirmLabel={write.state.kind === "warned" ? "Turn off anyway" : "Turn off email"}
      submitting={write.busy}
      onClose={onClose}
      onConfirm={() =>
        write.state.kind === "warned" ? write.confirm() : write.submit(switchPlan(false))
      }
      outcome={<SettingWriteStatus write={write} onReload={onReload} />}
    >
      <Text as="p">
        Each server stops taking and sending email as soon as it has the settings. What your agents
        wrote is kept, and leaves once email is on again.
      </Text>
      <Text as="p">{fileNote(false)}</Text>
    </ConfirmModal>
  );
}
