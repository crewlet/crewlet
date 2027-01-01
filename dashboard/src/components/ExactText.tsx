/**
 * A text that a program is given, as whoever approves it by reading it needs it: a text that says something else
 * looks different. It is a command and what it is sent, a call's arguments, a request.
 *
 * EVERY LINE HAS ITS NUMBER, so one that wraps isn't taken for two. Every blank has a mark and a tab another, or
 * none would be seen at the end of a row. A sign that nobody sees is its code, and what isn't ASCII is underlined,
 * since many a letter looks like one that is (`lib/unseen.ts`). A run of empty lines is one row that says how many,
 * so what follows stays in sight. Words written from right to left stand where the program reads them (`bdi`).
 *
 * THE MARKS ARE THE SHEET'S and no part of the text, so whoever selects it copies what the program is given.
 */

import type { CSSProperties, ReactNode } from "react";
import { CopyButton, Inline, Stack } from "@crewlethq/ui";
import { codeOf, piecesOf } from "~/lib/unseen.ts";
import "~/styles/exact.css";

/** How many empty lines in a row are drawn as they are: two part the sections of many a script. */
const EMPTY_ROWS = 2;

/** Words of a script that is written from right to left, in the blocks that Unicode keeps for those. */
const LETTERS = String.raw`[\u{590}-\u{8ff}\u{fb1d}-\u{fdff}\u{fe70}-\u{fefc}\u{10800}-\u{10fff}\u{1e800}-\u{1efff}]+`;
const RIGHT_TO_LEFT = new RegExp(`(${LETTERS}(?: +${LETTERS})*)`, "u");

export function ExactText({ text }: { text: string }) {
  const lines = text.split("\n");
  const rows: ReactNode[] = [];
  for (let at = 0; at < lines.length;) {
    let end = at + 1;
    if (lines[at] === "") while (lines[end] === "") end += 1;
    if (end - at <= EMPTY_ROWS) end = at + 1;
    const folded = end - at > 1;
    rows.push(
      <span
        key={at}
        className={folded ? "exact-text__row exact-text__row--folded" : "exact-text__row"}
        data-line={at + 1}
      >
        {folded && (
          <span
            className="exact-text__sign"
            data-says={`${(end - at).toLocaleString()} empty lines`}
          />
        )}
        {lines[at]!.split(RIGHT_TO_LEFT).map((part, i) =>
          i % 2 ? <bdi key={i}>{marked(part)}</bdi> : marked(part),
        )}
        {/* THE BREAK THAT ENDS EACH LINE is in its row, and the last line has none. */}
        {"\n".repeat(end < lines.length ? end - at : end - at - 1)}
      </span>,
    );
    at = end;
  }
  const digits = String(lines.length).length;
  return (
    <pre className="exact-text" style={{ "--exact-digits": digits } as CSSProperties}>
      <code>{rows}</code>
    </pre>
  );
}

/** A call's arguments, as JSON, with the control that copies them. */
export function ExactArguments({ args }: { args: unknown }) {
  const text = JSON.stringify(args, null, 2);
  return (
    <Stack gap={1}>
      <Inline justify="end">
        <CopyButton text={text} size="small" variant="ghost" />
      </Inline>
      <ExactText text={text} />
    </Stack>
  );
}

/** The `fence` of `renderMarkdown` for words whose fences are what somebody approves. */
export function exactFence(text: string, _lang: string, key: string): ReactNode {
  return <ExactText key={key} text={text} />;
}

function marked(part: string): ReactNode[] {
  return piecesOf(part).map(({ kind, text }, i) => {
    switch (kind) {
      case "ascii":
        return text;
      case "other":
        return (
          <span key={i} className="exact-text__other">
            {text}
          </span>
        );
      case "blanks":
        return (
          <span key={i} className="exact-text__blanks">
            {text}
          </span>
        );
      case "tab":
        return (
          <span key={i} className="exact-text__tab">
            {text}
          </span>
        );
      case "sign":
        return (
          <span key={i} className="exact-text__sign" data-says={codeOf(text)}>
            {text}
          </span>
        );
    }
  });
}
