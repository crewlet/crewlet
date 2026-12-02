/**
 * SAVE THE KEY, from the plan step itself: the key a browser step downloaded
 * for an agent's identity, saved through that identity sheet's own save
 * (`lib/seatAccess/identitySave.ts`: the same hand-in rule, the same route, the same
 * verdict), with no sheet opened over the drawer.
 *
 * THE PERSON'S PRESS IS THE SAVE (ADR-0183): the model has no tool and no
 * route that reaches it. A step-up the engine asks for is confirmed here, in
 * the step, never in a dialog over it. A file the hand-in will not take as it
 * is (no key ID in its name) is said, and the step's Open finishes it on the
 * sheet. The key is saved to the agent and the lane the engine's binding
 * names, never the first lane that happens to take a file.
 */

import { useState } from "react";
import { Button, Callout, Text } from "@crewlethq/ui";
import {
  ASSISTANT_PLAN_LABEL_SAVE_KEY,
  type AssistantPlanBrowserIdentity,
} from "~/contract/assistant.ts";
import { fileSaved, readFile, type HandedFile } from "~/lib/desktop/handoff.ts";
import { StepUpForm } from "~/app/StepUp.tsx";
import { accessApi, refusalWords } from "~/lib/seatAccess/api.ts";
import { broughtFromFile, saveIdentity } from "~/lib/seatAccess/identitySave.ts";

/** The step's button, naming the agent the key is saved to, as the engine's words name it. */
export function saveKeyLabel(identity: AssistantPlanBrowserIdentity): string {
  return `${ASSISTANT_PLAN_LABEL_SAVE_KEY} to ${identity.agent}`;
}

export function SaveKey({
  file,
  identity,
  onSaved,
}: {
  /** The file the app holds for this step, routed to the agent's identity slot. */
  file: HandedFile;
  /** The agent and the lane whose identity the key is saved as, from the engine's binding. */
  identity: AssistantPlanBrowserIdentity;
  /** The key was saved and checked: the plan reads again and its check runs. */
  onSaved: () => void;
}) {
  const [busy, setBusy] = useState(false);
  const [said, setSaid] = useState<string | null>(null);
  const [asking, setAsking] = useState<((confirmed: boolean) => void) | null>(null);

  async function save() {
    if (busy) return;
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
      const seat = answer.seats.find((s) => s.handle === identity.seat);
      const guide = seat?.lanes[identity.lane as keyof typeof seat.lanes]?.identity?.guide;
      if (!seat || guide?.back.kind !== "file") {
        setSaid(
          `${identity.agent} has no ${identity.lane_name} identity here that takes a file now.`,
        );
        return;
      }
      const brought = broughtFromFile(guide.back, guide.vendor, new File([text], file.name));
      if (!brought.ok) {
        setSaid(`${brought.message} Open the agent's identity to finish it there.`);
        return;
      }
      const { verdict } = await saveIdentity(
        { kind: file.kind, seat, lane: identity.lane },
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
        {saveKeyLabel(identity)}
      </Button>
      <Text variant="caption" tone="secondary" as="span">
        {`As its ${identity.lane_name} identity`}
      </Text>
    </>
  );
}
