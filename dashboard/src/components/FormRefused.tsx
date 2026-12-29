/**
 * A PRESS THAT THE FORM ITSELF STOPPED, or that marked its fields: in a low window the marks are
 * out of sight, so the foot says that nothing was saved and the focus goes to the first of them.
 * Apart from `Refused.tsx`, which the page's first load carries.
 */

import { useId } from "react";
import { firstInvalid, focusWhenShown } from "~/lib/wizardFocus.ts";
import { Refused } from "./Refused.tsx";

/** What a save that marked its fields says on the foot, whoever found them wrong. */
export const FIX_MARKED = "Fix what is marked above.";

/** `title` says what did not happen, where the press was to do something other than save. */
export const FormRefused = ({ title = "Nothing was saved" }: { title?: string }) => (
  <Refused title={title}>{FIX_MARKED}</Refused>
);

/** For a dialog whose form marks fields: its `Modal`'s `id`, and the focus sent to the first marked. */
export function useMarkedFields(): { id: string; goToMarked: () => void } {
  const id = useId();
  return { id, goToMarked: () => focusWhenShown(() => firstInvalid(document.getElementById(id))) };
}
