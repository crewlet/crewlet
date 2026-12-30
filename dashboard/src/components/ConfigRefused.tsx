/** Why a change to the company document came to nothing, in the words of `lib/configRefusal.ts`. */

import type { RefusalWords } from "~/lib/configRefusal.ts";
import { Refused } from "./Refused.tsx";

export function ConfigRefused({ words }: { words: RefusalWords }) {
  return words.unconfirmed ? (
    <Refused variant="warning" title="Couldn’t confirm the save">
      {words.message}
    </Refused>
  ) : (
    <Refused title="Nothing was saved">{words.message}</Refused>
  );
}
