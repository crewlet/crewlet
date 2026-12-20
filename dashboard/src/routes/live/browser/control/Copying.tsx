/**
 * A copy of what is selected on a held browser's page, from the press that
 * asks for it to the person's clipboard.
 *
 * # Written at the press
 *
 * A web browser takes a clipboard write from a press alone, and the page's
 * words come a round trip after it, or later still where the copy waits behind
 * the person's word on their typing: the outbox answers it as it plays after
 * the word (`outbox.ts`). So the write is made at the press, of words still to
 * come (`lib/clipboard.ts`, `copyWhole`): one the box refused, or never
 * played, has none, and nothing is written.
 *
 * # What is said
 *
 * Of the newest copy alone: that it is copied, or only its start where the box
 * cut it. One the box refused as nothing was selected is said as that refusal,
 * since the outbox leaves it to the copy's answer (`outbox.ts`). One that came
 * to nothing otherwise is said here only where the outbox's notice does not
 * already say why, as it does where the box refused it, it was lost on the
 * way, or the person kept out what it waited behind. It is over once the
 * person acts on the page again.
 *
 * # A write the web browser refuses
 *
 * The words are shown then, selected, for the person to copy by hand
 * ([ByHand]): in a field they can read and not change, and nowhere else, no
 * sentence, title or label holding a word of them. The field takes focus only
 * from a person who has done nothing since their press. The words go as they
 * are copied or put away, at the next copy, and with the hold.
 */

import { useCallback, useLayoutEffect, useRef, useState } from "react";
import { Button, FormField, Textarea } from "@crewlethq/ui";

import { copyWhole } from "~/lib/clipboard.ts";
import type { CopyAnswer, Outbox } from "./outbox.ts";
import { BY_HAND, COPY_WORDS } from "./pageWords.ts";

/** Why a copy has no words to write: its answer, which carries none of the page's. */
class NothingCopied extends Error {
  constructor(readonly answer: Exclude<CopyAnswer, { kind: "copied" }>) {
    super(answer.kind);
  }
}

/** A copy's words the web browser would not write. */
export interface Unwritten {
  text: string;
  /** The box cut them to fit. */
  cut: boolean;
  /** The person has done nothing since the press that asked for them. */
  stayed: boolean;
}

/**
 * What the newest copy came to: a sentence, or the words left to copy by
 * hand. Each press clears the last, so a panel's live region hears the same
 * sentence of a later copy again.
 */
interface Came {
  /** What is said of it, and whether that is the box's refusal, drawn as its others are. */
  said: { words: string; refused: boolean } | null;
  unwritten: Unwritten | null;
}

const NOTHING: Came = { said: null, unwritten: null };

/** A held browser's copies, as its panel draws them. */
export interface Copying extends Came {
  /** Takes a copy's answer still to come, within the press that asked for it. */
  onCopy: (answer: Promise<CopyAnswer>) => void;
  /** The person acted on the page since: what the last copy said is over. */
  wentOn: () => void;
  /** The words left to copy by hand were copied. */
  onCopied: () => void;
  /** They are put away. */
  onDone: () => void;
}

/** How a copy whose words were cut, or not, is said to have gone. */
function copied(cut: boolean): Came {
  return {
    said: { words: cut ? COPY_WORDS.cut : COPY_WORDS.whole, refused: false },
    unwritten: null,
  };
}

/**
 * How a copy that came to nothing is said, why being what its write failed
 * with: one of nothing as the box's refusal, which no notice says, and any
 * other only where the outbox's notice did not say why (explained).
 */
function nothing(why: unknown, explained: boolean): Came {
  const answer = why instanceof NothingCopied ? why.answer : null;
  if (answer?.kind === "refused" && answer.reason === "no_selection") {
    return { said: { words: COPY_WORDS.unselected, refused: true }, unwritten: null };
  }
  return { said: explained ? null : { words: COPY_WORDS.none, refused: false }, unwritten: null };
}

/** The copies a person makes through outbox, the newest alone speaking. */
export function useCopying(outbox: Pick<Outbox, "state">): Copying {
  const [came, setCame] = useState<Came>(NOTHING);
  const newest = useRef({ went: false });
  const onCopy = useCallback(
    (answer: Promise<CopyAnswer>) => {
      const copy = { went: false };
      newest.current = copy;
      setCame(NOTHING);
      const at = document.activeElement;
      const { notice } = outbox.state();
      let read = { text: "", cut: false };
      const words = answer.then((a) => {
        if (a.kind !== "copied") throw new NothingCopied(a);
        read = { text: a.text, cut: a.cut };
        return a.text;
      });
      const say = (next: Came) => {
        if (newest.current === copy) setCame(next);
      };
      copyWhole(() => words).then(
        (written) => {
          const stayed = !copy.went && document.activeElement === at;
          say(written ? copied(read.cut) : { said: null, unwritten: { ...read, stayed } });
        },
        (why: unknown) => say(nothing(why, outbox.state().notice !== notice)),
      );
    },
    [outbox],
  );
  const wentOn = useCallback(() => {
    newest.current.went = true;
    setCame((was) => (was.said === null ? was : { ...was, said: null }));
  }, []);
  return {
    ...came,
    onCopy,
    wentOn,
    onCopied: () => setCame((was) => copied(was.unwritten?.cut === true)),
    onDone: () => setCame(NOTHING),
  };
}

/** The words of a copy to take by hand: read only, selected as their field takes focus. */
export function ByHand({
  unwritten: { text, cut, stayed },
  onCopied,
  onDone,
}: {
  unwritten: Unwritten;
  onCopied: () => void;
  onDone: () => void;
}) {
  const field = useRef<HTMLTextAreaElement>(null);
  useLayoutEffect(() => {
    if (stayed) field.current?.focus();
  }, [stayed]);
  return (
    <div className="browser-control-by-hand">
      <FormField
        label={BY_HAND.label}
        helper={cut ? `${BY_HAND.words} ${BY_HAND.cut}` : BY_HAND.words}
      >
        {({ id, describedBy }) => (
          <Textarea
            ref={field}
            id={id}
            aria-describedby={describedBy}
            readOnly
            rows={3}
            value={text}
            onFocus={(e) => e.currentTarget.select()}
            onCopy={(e) => {
              const { selectionStart, selectionEnd, value } = e.currentTarget;
              // A PART OF THEM is the web browser's own copy, and the rest stays.
              if (selectionStart !== 0 || selectionEnd !== value.length) return;
              // WRITTEN HERE: the field goes with this press, before the web
              // browser would read what is selected in it.
              e.preventDefault();
              e.clipboardData.setData("text/plain", text);
              onCopied();
            }}
          />
        )}
      </FormField>
      <div className="browser-control-answers">
        <Button variant="secondary" size="small" onClick={onDone}>
          {BY_HAND.done}
        </Button>
      </div>
    </div>
  );
}
