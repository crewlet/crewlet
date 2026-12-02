/**
 * SAVE THE KEY, from the plan step itself: the key a browser step downloaded
 * for an agent's identity, saved through that identity sheet's own save
 * (`identitySave.ts`: the same hand-in rule, the same route, the same
 * verdict), with no sheet opened over the drawer.
 *
 * THE PERSON'S PRESS IS THE SAVE (ADR-0183): the model has no tool and no
 * route that reaches it. A step-up the engine asks for is confirmed here, in
 * the step, never in a dialog over it. A file the hand-in will not take as it
 * is (no key ID in its name) is said, and the step's Open finishes it on the
 * sheet.
 */

import { useState } from "react";
import { Button, Callout } from "@crewlethq/ui";
import { ASSISTANT_PLAN_LABEL_SAVE_KEY } from "~/contract/assistant.ts";
import type { AccessSeat } from "~/contract/access.ts";
import { fileSaved, readFile, type HandedFile } from "~/lib/desktop/handoff.ts";
import { StepUpForm } from "~/app/StepUp.tsx";
import { accessApi, refusalWords } from "~/routes/settings/integrations/access/api.ts";
import {
  broughtFromFile,
  saveIdentity,
} from "~/routes/settings/integrations/access/identitySave.ts";

/** The agent an identity slot names (`identity:<handle>`), or null for a setup field. */
export function slotSeat(field: string): string | null {
  return field.startsWith("identity:") ? field.slice("identity:".length) : null;
}

/** The agent's product lane whose identity takes a file, and its guide's hand-in. */
function fileLane(seat: AccessSeat) {
  for (const [lane, saved] of Object.entries(seat.lanes)) {
    const guide = saved?.identity?.guide;
    if (guide && guide.back.kind === "file") return { lane, guide };
  }
  return null;
}

export function SaveKey({
  file,
  onSaved,
}: {
  /** The file the app holds for this step, routed to an agent's identity slot. */
  file: HandedFile;
  /** The key was saved and checked: the plan reads again and its check runs. */
  onSaved: () => void;
}) {
  const [busy, setBusy] = useState(false);
  const [said, setSaid] = useState<string | null>(null);
  const [asking, setAsking] = useState<((confirmed: boolean) => void) | null>(null);
  const handle = slotSeat(file.field);

  async function save() {
    if (busy || handle === null) return;
    setBusy(true);
    setSaid(null);
    try {
      const text = await readFile(file);
      if (text === null) {
        setSaid(
          "The Crewlet app no longer holds the file. Open the agent's identity to choose it.",
        );
        return;
      }
      const answer = await accessApi.read(file.kind);
      const seat = answer.seats.find((s) => s.handle === handle);
      const at = seat ? fileLane(seat) : null;
      if (!seat || !at) {
        setSaid("This agent has no identity here that takes a file now.");
        return;
      }
      const brought = broughtFromFile(at.guide.back, at.guide.vendor, new File([text], file.name));
      if (!brought.ok) {
        setSaid(`${brought.message} Open the agent's identity to finish it there.`);
        return;
      }
      const { verdict } = await saveIdentity(
        { kind: file.kind, seat, lane: at.lane },
        brought.brought,
        {
          confirmStepUp: () => new Promise<boolean>((resolve) => setAsking(() => resolve)),
        },
      );
      if (verdict.outcome === "works") {
        fileSaved(file);
        onSaved();
      } else {
        setSaid(verdict.summary);
      }
    } catch (err) {
      setSaid(refusalWords(err));
    } finally {
      setAsking(null);
      setBusy(false);
    }
  }

  return (
    <>
      {asking ? (
        <StepUpForm
          onDone={(confirmed) => {
            setAsking(null);
            asking(confirmed);
          }}
        />
      ) : null}
      {said ? (
        <Callout variant="warning" title="Not saved">
          {said}
        </Callout>
      ) : null}
      <Button size="small" variant="primary" loading={busy} onClick={() => void save()}>
        {ASSISTANT_PLAN_LABEL_SAVE_KEY}
      </Button>
    </>
  );
}
