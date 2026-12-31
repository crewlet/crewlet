/**
 * WHAT A KEYED WRITE CAME TO (`lib/keyedWrite.ts`): nothing while it is out, or once it landed.
 * Apart from `Refused.tsx`, which the page's first load carries.
 */

import { Refused } from "./Refused.tsx";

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
