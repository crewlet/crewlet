/**
 * What a token ceiling's write came to: one line both shapes of the write
 * draw, the dialog a stopped seat's row opens on its foot (`budgetWrite.tsx`)
 * and the Budgets screen's editor under the ceiling (`routes/spend/CeilingEditor.tsx`).
 */

import { Button, Callout } from "@crewlethq/ui";
import type { CeilingWrite } from "~/lib/useCeilingWrite.ts";
import { brings, ConfigWarnings } from "./ConfigWarnings.tsx";
import { PlanLink } from "./WithheldNotice.tsx";

/**
 * The line of a ceiling being changed: checking, what the change would
 * introduce, why it was refused — each with the one control that answers it.
 *
 * A LIVE REGION, because each of these arrives after the press with nothing
 * else on screen moving: a reader who pressed Save and heard nothing would
 * press it again.
 */
export function CeilingWriteStatus({
  write,
  onReload,
}: {
  write: CeilingWrite;
  onReload: () => void;
}) {
  const { state } = write;
  return (
    <div className="ceiling-status" role="status" aria-live="polite">
      {state.kind === "checking" && <span className="t-caption">Checking with the engine…</span>}
      {state.kind === "saving" && <span className="t-caption">Saving…</span>}
      {state.kind === "unchanged" && <span className="t-caption">Already the limit.</span>}
      {state.kind === "warned" && <ConfigWarnings warnings={state.warnings} title={brings} />}
      {state.kind === "refused" && (
        <Callout
          variant={state.unconfirmed ? "warning" : "danger"}
          action={
            state.planPage ? (
              <PlanLink planPage={state.planPage} />
            ) : (
              state.reload && (
                <Button size="small" variant="secondary" onClick={onReload}>
                  Reload
                </Button>
              )
            )
          }
        >
          {state.message}
        </Callout>
      )}
    </div>
  );
}
