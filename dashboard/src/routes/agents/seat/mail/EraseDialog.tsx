/**
 * Erasing emails for good: one conversation, everything to and from an address, or everything
 * older than a day. An administrator's alone, which the engine holds to as well.
 *
 * IT SAYS WHAT WOULD GO BEFORE ANYTHING DOES: the engine counts it, and the number is what the
 * press confirms. Where an email came in between the engine refuses, and the reader looks again.
 * What an erase doesn't reach is the engine's to say, and is printed as it comes.
 */

import { useCallback, useEffect, useState } from "react";
import { Button, Callout, FormField, Input, SegmentedControl, Skeleton } from "@crewlethq/ui";
import { TrashGlyph } from "@crewlethq/icons/glyphs";
import { PRIVATE_ATTRIBUTE } from "~/app/assistant/fields.ts";
import { Modal } from "~/components/Modal.tsx";
import type { EmailEraseAnswer, EmailEraseCheck } from "~/contract/email.ts";
import { fmtDate, fromWall, listed, plural } from "~/lib/format.ts";
import { refusalText } from "~/lib/refusal.ts";
import { useWaiting } from "~/lib/waiting.ts";
import { rest, RestError } from "~/protocol/rest.ts";
import { isAddress } from "./words.ts";

/** What an erase names, as `POST /email/erase` takes it: one of these alone. */
export type EraseBody =
  { thread: string } | { id: string } | { address: string } | { older_than: string };

/** What is to go: one conversation, or what the reader says in the dialog. */
export type Erasure = { what: "ask" } | { what: "conversation"; body: EraseBody };

/**
 * How long one step may take: the engine counts for a second and erases for half a minute, and a
 * proxy on the way waits a minute.
 */
const ERASE_TIMEOUT_MS = 60_000;

const post = async (body: EraseBody, query: Record<string, string>): Promise<unknown> =>
  (await rest.request("POST", "/email/erase", { body, query, timeoutMs: ERASE_TIMEOUT_MS })).body;

/**
 * Whether an erase that failed can have taken emails all the same: only a refusal of the engine's own
 * says that nothing went. It answers a 503 where it broke off half-way.
 */
const mayHaveErased = (err: unknown): boolean =>
  !(err instanceof RestError) || err.unanswered || err.status >= 500;

/** Why a step was refused. The number that a press confirmed is this dialog's own to speak of. */
const refusedWords = (err: unknown): string =>
  err instanceof RestError && err.status === 422
    ? "An email came or went since you were asked, so nothing was erased."
    : refusalText(err);

export function EraseDialog({
  erasure,
  nameOf,
  onClose,
  onErased,
}: {
  erasure: Erasure;
  nameOf: (handle: string) => string;
  onClose: () => void;
  /** Emails went, or may have, so what is on screen may be of one that is gone. */
  onErased: () => void;
}) {
  const [by, setBy] = useState<"address" | "day">("address");
  const [address, setAddress] = useState("");
  const [day, setDay] = useState("");
  const [body, setBody] = useState<EraseBody | null>(erasure.what === "ask" ? null : erasure.body);
  const [found, setFound] = useState<EmailEraseCheck | null>(null);
  const [done, setDone] = useState<EmailEraseAnswer | null>(null);
  const [busy, setBusy] = useState(erasure.what === "conversation");
  const [refused, setRefused] = useState("");
  const waiting = useWaiting();
  const named = namedBy(by, address.trim(), day);

  const look = useCallback(async (what: EraseBody) => {
    setBusy(true);
    setRefused("");
    setDone(null);
    setFound(null);
    setBody(what);
    try {
      setFound((await post(what, { dry_run: "true" })) as EmailEraseCheck);
    } catch (err) {
      setRefused(refusedWords(err));
    } finally {
      setBusy(false);
    }
  }, []);

  async function erase(what: EraseBody, emails: number) {
    setBusy(true);
    setRefused("");
    try {
      setDone((await post(what, { confirm: String(emails) })) as EmailEraseAnswer);
      onErased();
    } catch (err) {
      setRefused(refusedWords(err));
      if (mayHaveErased(err)) onErased();
    } finally {
      // COUNTED AGAIN BEFORE THE NEXT PRESS, whatever became of this one: some may have gone.
      setFound(null);
      setBusy(false);
    }
  }

  // ONE CONVERSATION IS COUNTED AT ONCE: there is nothing to choose.
  useEffect(() => {
    if (erasure.what === "conversation") void look(erasure.body);
  }, [erasure, look]);

  const choosing = body === null;
  const nothing = found !== null && found.emails === 0;
  // BACK TO WHAT WAS NAMED, such as an address with a slip in it, until something went.
  const back =
    erasure.what === "ask" && !choosing && !busy && !done
      ? () => {
          setBody(null);
          setFound(null);
          setRefused("");
        }
      : undefined;
  const press = done
    ? done.more && { word: "See the rest", run: () => body && look(body) }
    : choosing
      ? { word: "See what goes", run: () => named && look(named) }
      : found
        ? !nothing && {
            word: `Erase ${found.more ? "all of them" : plural(found.emails, "email")}`,
            run: () => body && erase(body, found.emails),
          }
        : refused
          ? { word: "Look again", run: () => body && look(body) }
          : false;

  return (
    <Modal
      open
      // OUTSIDE THE TAB on the page, so it says of itself that Ask Crewlet is told nothing of it.
      {...{ [PRIVATE_ATTRIBUTE]: "" }}
      size="sm"
      role="alertdialog"
      icon={<TrashGlyph size="md" />}
      title={titleOf(erasure, done)}
      onBack={back}
      backLabel="Back to what to erase"
      onClose={onClose}
      dismissable={!busy}
      closeDisabledReason={waiting.reason}
      stackBody
      onSubmit={() => {
        if (press && !busy) void press.run();
      }}
      footer={
        <>
          <Button variant="ghost" onClick={onClose} disabled={busy}>
            {done || nothing ? "Close" : "Cancel"}
          </Button>
          {press && (
            <Button
              type="submit"
              variant={found && !nothing ? "danger" : "primary"}
              disabled={busy || (choosing && !named)}
            >
              {busy && waiting.asked ? "Waiting for you" : press.word}
            </Button>
          )}
        </>
      }
      outcome={
        refused && (
          <Callout variant="danger" role="alert">
            {refused}
          </Callout>
        )
      }
    >
      {choosing && (
        <>
          <SegmentedControl
            label="What to erase"
            semantics="radio"
            options={[
              { value: "address", label: "An address" },
              { value: "day", label: "Before a day" },
            ]}
            value={by}
            onValueChange={(value) => setBy(value as "address" | "day")}
          />
          {by === "address" ? (
            <FormField
              label="Address"
              helper="Every email to and from it, of every agent. One with a plus sign in it is another address."
            >
              {(field) => (
                <Input
                  id={field.id}
                  aria-describedby={field.describedBy}
                  value={address}
                  onChange={(event) => setAddress(event.target.value)}
                  placeholder="tom@example.com"
                  autoComplete="off"
                  spellCheck={false}
                />
              )}
            </FormField>
          ) : (
            <FormField
              label="Everything before"
              helper="Of every agent, but for what somebody still waits for."
            >
              {(field) => (
                <Input
                  id={field.id}
                  aria-describedby={field.describedBy}
                  type="date"
                  value={day}
                  onChange={(event) => setDay(event.target.value)}
                />
              )}
            </FormField>
          )}
        </>
      )}
      {!choosing && busy && !found && !done && (
        <Skeleton variant="text" rows={2} label="Counting the emails" />
      )}
      {found && body && <p className="mail-note">{goesWords(body, found, nameOf)}</p>}
      {done && <Outcome answer={done} />}
    </Modal>
  );
}

/** What the reader named, or null while it is no whole address and no day. */
function namedBy(by: "address" | "day", address: string, day: string): EraseBody | null {
  if (by === "address") return isAddress(address) ? { address } : null;
  // THE READER'S OWN DAY, from its start: what came on it stays.
  const start = fromWall(`${day}T00:00`);
  return start === null ? null : { older_than: new Date(start).toISOString() };
}

function titleOf(erasure: Erasure, done: EmailEraseAnswer | null): string {
  if (done) return done.more ? "Erased, and there is more" : "Erased";
  if (erasure.what === "ask") return "Erase emails for good";
  return `Erase this ${"id" in erasure.body ? "email" : "conversation"} for good?`;
}

/** What an erase would take, as the reader is asked for it. */
export function goesWords(
  what: EraseBody,
  found: EmailEraseCheck,
  nameOf: (handle: string) => string,
): string {
  const those =
    "address" in what
      ? ` to and from ${what.address}`
      : "older_than" in what
        ? ` from before ${fmtDate(what.older_than)}`
        : "thread" in what
          ? " of this conversation"
          : "";
  if (found.emails === 0) return `There is no email${those}, so nothing goes.`;
  const one = found.emails === 1 && !found.more;
  const count = `${found.more ? "More than " : ""}${plural(found.emails, "email")}`;
  const [first, last] = [fmtDate(found.oldest), fmtDate(found.newest)];
  const span = first === last ? `on ${first}` : `from ${first} to ${last}`;
  // NOBODY TELLS THEM: the sentence that no answer came goes with the email it would be about.
  const waits =
    found.unanswered === 0
      ? ""
      : ` Somebody still waits for an answer to ${one ? "it" : `${found.unanswered} of them`}, ` +
        "and gets none, and no word that there is none.";
  return (
    `${count}${those} ${one ? "goes" : "go"} for good, with ${one ? "its" : "their"} text and files: ` +
    `of ${listed(found.agents.map(nameOf))}, ${span}.${waits} Nothing brings ${one ? "it" : "them"} back.`
  );
}

/** What went, and what an erase doesn't reach. */
function Outcome({ answer }: { answer: EmailEraseAnswer }) {
  return (
    <div className="mail-note">
      <p role="status">
        {answer.erased === 0
          ? "None of them is left."
          : `${plural(answer.erased, "email")} ${answer.erased === 1 ? "is" : "are"} erased.`}
        {answer.more && " The time for one erase was over before all of them went."}
      </p>
      <p>What an erase doesn't reach:</p>
      <ul>
        {answer.stays.map((one) => (
          <li key={one}>{one}</li>
        ))}
      </ul>
    </div>
  );
}
