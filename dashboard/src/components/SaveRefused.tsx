/**
 * A SAVE THAT CAME TO NOTHING: refused by the engine, or stopped by the form itself. Apart from
 * `Refused.tsx`, which the page's first load carries.
 */

import { useId } from "react";
import type { RefusalWords } from "~/lib/configRefusal.ts";
import { firstInvalid, focusWhenShown } from "~/lib/wizardFocus.ts";
import { Refused } from "./Refused.tsx";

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

/** What a save that marked its fields says on the foot, whoever found them wrong. */
export const FIX_MARKED = "Fix the fields marked above.";

/** [Refused] for a press that the form itself stopped: in a low window its marks are out of sight. */
export const FormRefused = () => <Refused title="Nothing was saved">{FIX_MARKED}</Refused>;

/** For a dialog whose form marks fields: its `Modal`'s `id`, and the focus sent to the first marked. */
export function useMarkedFields(): { id: string; goToMarked: () => void } {
  const id = useId();
  return { id, goToMarked: () => focusWhenShown(() => firstInvalid(document.getElementById(id))) };
}
