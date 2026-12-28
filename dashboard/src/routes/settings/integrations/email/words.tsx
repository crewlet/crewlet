/** The sentences and small parts that more than one piece of email's page draws. */

import type { ReactNode } from "react";
import { Callout, Link, StatusDot } from "@crewlethq/ui";
import { AtSignGlyph } from "@crewlethq/icons/glyphs";
import { href } from "~/app/router.tsx";
import { MODELS_PATH, STRUCTURE_PATH } from "~/app/routes.ts";
import { AgoTime } from "~/components/AgoTime.tsx";
import type { EmailAnswer, EmailStop } from "~/contract/email.ts";
import { docsHref } from "~/lib/docsSite.ts";
import { marked } from "~/ui/Problems.tsx";
import type { OtherProblem } from "./settings.ts";
import { STATE_WORDS, stoppedBy, type Standing } from "./state.ts";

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

/** Email's state as its line in the list, its card and its header draw it. */
export function EmailDot({ standing }: { standing: Standing | null }) {
  if (!standing) return null;
  const { tone, label } = STATE_WORDS[standing.state];
  return <StatusDot tone={tone}>{label}</StatusDot>;
}

/** Each answer in a word and a tone, so that a no is never only a colour. */
export const ANSWER_WORDS = {
  yes: { label: "Yes", tone: "success" },
  no: { label: "No", tone: "danger" },
  cant_tell: { label: "Can’t tell", tone: "warning" },
} as const satisfies Record<EmailAnswer, { label: string; tone: string }>;

/** What a switch turned here needs besides, in a company that keeps its settings in a file. */
export function fileNote(on: boolean): ReactNode {
  return marked(
    `If you keep the settings in a file, write \`enabled: ${on}\` below \`email\` there too: ` +
      "the next `crewlet config import` takes what the file says.",
  );
}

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
function whereSet(path: string): { label: string; to: readonly string[] } | null {
  const model = /^providers\.llm\.([^.]+)/.exec(path)?.[1];
  if (model) return { label: `Settings › Models › ${model}`, to: [...MODELS_PATH, model] };
  if (/^(roles|units)\b/.test(path)) return { label: "the org chart", to: STRUCTURE_PATH };
  if (path === "" || /^email\.(?!systems|signups)/.test(path)) return null;
  return { label: "the company’s configuration", to: ["settings", "config"] };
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
      <ul className="int-email-problems">
        {problems.map(({ path, words }) => {
          const where = whereSet(path);
          return (
            <li key={`${path}:${words}`}>
              {marked(words)}
              {where && (
                <>
                  {" It is set in "}
                  <Link size="inherit" href={href([...where.to])}>
                    {where.label}
                  </Link>
                  .
                </>
              )}
            </li>
          );
        })}
      </ul>
    </Callout>
  );
}
