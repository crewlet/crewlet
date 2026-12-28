/** The sentences and small parts that more than one piece of email's page draws. */

import type { ReactNode } from "react";
import { ButtonLink, Callout, NoticeList, StatusDot } from "@crewlethq/ui";
import { AtSignGlyph } from "@crewlethq/icons/glyphs";
import { href } from "~/app/router.tsx";
import { MODELS_PATH, STRUCTURE_PATH } from "~/app/routes.ts";
import { AgoTime } from "~/components/AgoTime.tsx";
import type { EmailAnswer, EmailStop } from "~/contract/email.ts";
import { docsHref } from "~/lib/docsSite.ts";
import { marked } from "~/ui/Problems.tsx";
import type { OtherProblem } from "./settings.ts";
import { STATE_WORDS, stoppedBy } from "./state.ts";
import type { EmailReading } from "./use.ts";

/** The segment of email's page under Company › Integrations. */
export const EMAIL = "email";
export const EMAIL_NAME = "Email";
export const EMAIL_LINE = "An address of its own for every agent, on a mail server inside Crewlet.";

/** How a conflict with somebody else's change ends. */
export const REREAD = "Reload to see how email is set up now.";

/** Where the guide that goes with this page tells what a company needs for email. */
export const NEEDS_HREF = docsHref("docs/guides/email.md#what-you-need");
/** Where it tells how the two checking models are tried on invented emails. */
export const TRY_HREF = docsHref("docs/guides/email.md#2-try-the-two-models");

export function EmailMark({ size }: { size: number | "sm" | "md" }) {
  return <AtSignGlyph size={size} aria-hidden />;
}

/**
 * How email stands in a word and a tone, for its line in the list, its card and its header: null
 * until the engine has answered, and said where it can't.
 */
export function standingWords({ standing, unread }: EmailReading) {
  if (standing) return STATE_WORDS[standing.state];
  return unread ? UNREAD_WORDS : null;
}

const UNREAD_WORDS = { label: "Can’t be read", tone: "warning" } as const;

export function EmailDot({ reading }: { reading: EmailReading }) {
  const words = standingWords(reading);
  return words && <StatusDot tone={words.tone}>{words.label}</StatusDot>;
}

const ANSWER_WORDS = {
  yes: { label: "Yes", tone: "success" },
  no: { label: "No", tone: "danger" },
  cant_tell: { label: "Can’t tell", tone: "warning" },
} as const satisfies Record<EmailAnswer, { label: string; tone: string }>;

/**
 * An answer in a word and a tone, so that a no is never only a colour. One that a later engine
 * gives is no yes and no no here: its own sentence stands beside it.
 */
export function answerWords(answer: EmailAnswer) {
  return Object.hasOwn(ANSWER_WORDS, answer) ? ANSWER_WORDS[answer] : ANSWER_WORDS.cant_tell;
}

/** What a switch turned here needs besides, in a company that keeps its settings in a file. */
export function fileNote(on: boolean): ReactNode {
  return marked(
    `If you keep the settings in a file, write \`enabled: ${on}\` below \`email\` there too: ` +
      "the next `crewlet config import` takes what the file says.",
  );
}

/** What becomes of the emails while email is stopped, which has no end of its own. */
export const STOP_KEEPS =
  "What your agents wrote is kept. Emails to them wait at the other mail servers, which give up " +
  "after some days.";

/** Who stopped email, when and why, as a sentence. */
export function StopWords({ stop }: { stop: EmailStop }): ReactNode {
  const by = stoppedBy(stop);
  return stop.reason ? (
    <>
      {by} stopped it <AgoTime value={stop.at} />: “{stop.reason}”
    </>
  ) : (
    `${by} stopped it. This server can’t read why: ask one that runs a later Crewlet.`
  );
}

/** The page that sets what a refusal is about, null for what this page sets itself. */
function whereSet([first, second, third]: OtherProblem["at"]) {
  if (first === "providers" && second === "llm" && third)
    return { open: `Open the model ${third}`, to: [...MODELS_PATH, String(third)] };
  if (first === "roles" || first === "units")
    return { open: "Open the org chart", to: STRUCTURE_PATH };
  if (!first || (first === "email" && second !== "systems" && second !== "signups")) return null;
  return { open: "Open the configuration", to: ["settings", "config"] };
}

/** What the settings refuse that belongs to no field on screen, each with where it is set. */
export function Problems({
  title,
  problems,
}: {
  title: string;
  problems: readonly OtherProblem[];
}) {
  return (
    <Callout variant="danger" title={title} live="assertive">
      <NoticeList
        notices={problems.map(({ at, words }) => {
          const where = whereSet(at);
          return {
            key: JSON.stringify([at, words]),
            title: marked(words),
            ...(where
              ? {
                  action: (
                    <ButtonLink size="small" variant="secondary" href={href([...where.to])}>
                      {where.open}
                    </ButtonLink>
                  ),
                }
              : {}),
          };
        })}
      />
    </Callout>
  );
}
