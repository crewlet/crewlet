/**
 * WHY A PRESS CAME TO NOTHING: what a dialog hands over as its `outcome`
 * (`components/Modal.tsx`), in one look and under one name, which the check over the source
 * knows (`app/source.test.ts`).
 *
 * NOTHING WHILE THERE ARE NO WORDS, so a dialog hands it over as it is. IT INTERRUPTS
 * (`role="alert"`), because nothing else on the screen moves: until it is heard, the press
 * seems to have done nothing, and is made again.
 */

import { useId, type ReactNode } from "react";
import { Callout } from "@crewlethq/ui";
import type { RefusalWords } from "~/lib/configRefusal.ts";
import { firstInvalid, focusWhenShown } from "~/lib/wizardFocus.ts";

export function Refused({
  variant = "danger",
  title,
  action,
  children,
}: {
  /** A warning where it may have been done after all, or where the reader has a way past it. */
  variant?: "danger" | "warning";
  title?: ReactNode;
  /** The way on, such as a Reload. */
  action?: ReactNode;
  children: ReactNode;
}) {
  return children ? (
    <Callout variant={variant} role="alert" title={title} action={action}>
      {children}
    </Callout>
  ) : null;
}

/** What a save that marked its fields says on the foot: the marks may stand out of sight. */
export const FIX_MARKED = "Fix the fields marked above.";

/** [Refused] for a press that the form itself stopped, over the fields it marked. */
export const FormRefused = () => <Refused title="Nothing was saved">{FIX_MARKED}</Refused>;

/** For a dialog whose form marks fields: its `Modal`'s `id`, and the focus sent to the first marked. */
export function useMarkedFields(): { id: string; goToMarked: () => void } {
  const id = useId();
  return { id, goToMarked: () => focusWhenShown(() => firstInvalid(document.getElementById(id))) };
}

/** [Refused] for a keyed write (`lib/keyedWrite.ts`): nothing while it is out, or once it landed. */
export function KeyedRefused({
  answer,
}: {
  answer: { kind: "done" } | { kind: "refused" | "unknown"; text: string } | null;
}) {
  if (!answer || answer.kind === "done") return null;
  return answer.kind === "unknown" ? (
    <Refused variant="warning" title="Not confirmed">
      {answer.text}
    </Refused>
  ) : (
    <Refused>{answer.text}</Refused>
  );
}

/** [Refused] for a change to the company document, in the words of `lib/configRefusal.ts`. */
export function ConfigRefused({ words }: { words: RefusalWords }) {
  return words.unconfirmed ? (
    <Refused variant="warning" title="Couldn’t confirm the save">
      {words.message}
    </Refused>
  ) : (
    <Refused title="Nothing was saved">{words.message}</Refused>
  );
}
