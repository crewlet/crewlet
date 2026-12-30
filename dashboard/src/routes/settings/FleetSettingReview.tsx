/**
 * A change of what the whole fleet has one value of, looked at before it is
 * made: what it comes to, what it deletes for good, and what else to know
 * beforehand.
 *
 * THE ENGINE SAYS ALL OF IT, asked first for a check (`dry_run`), which it
 * judges as it would the change.
 */

import { Callout, Skeleton, useToast, type ConsequenceItem } from "@crewlethq/ui";
import { useState } from "react";
import { ConfigWarnings, brings } from "~/components/ConfigWarnings.tsx";
import { ConfirmModal } from "~/components/Modal.tsx";
import type { FleetSettingsChanged } from "~/contract/nodeSettings.ts";
import { patchOf } from "~/lib/nodeSettingChange.ts";
import { rest, type ConfigWarning } from "~/protocol/index.ts";
import { OrderRefusal } from "./NodeOrders.tsx";
import { moveGroups, refusedChange, useCheckedChange } from "./settingsChange.ts";
import type { FleetSettingsSaid } from "./useFleetSettings.ts";

/** Asks for each setting to be what `values` has at its path in the whole fleet, or for a check of that. */
async function change(
  values: Readonly<Record<string, unknown>>,
  tag: string,
  check: boolean,
  signal?: AbortSignal,
): Promise<FleetSettingsChanged> {
  const answer = await rest.request("PATCH", "/fleet/settings", {
    body: { settings: patchOf(values, null) },
    contentType: "application/merge-patch+json",
    headers: { "If-Match": `"${tag}"` },
    query: { dry_run: check ? "true" : undefined },
    signal,
  });
  return answer.body as FleetSettingsChanged;
}

/** What to do where no answer came to the change. */
const LOST = "The change may have been made all the same: look at the setting before asking again.";

export function FleetSettingReview({
  said,
  values,
  reread,
  onMade,
  onClose,
}: {
  /** The settings that the change is made from. */
  said: FleetSettingsSaid;
  /** What each is to be, by its path, null for one that nobody sets any more. */
  values: Readonly<Record<string, unknown>>;
  reread: () => Promise<void>;
  onMade: () => void;
  /** `refused` is why the fleet doesn't take it, null where it does. */
  onClose: (refused: unknown) => void;
}) {
  const toast = useToast();
  const { tag } = said.fleet;
  const [opened] = useState(tag);
  const { checked, checking, busy, err, tried, make } = useCheckedChange({
    tag,
    ask: (check, signal) => change(values, tag, check, signal),
    reread,
  });

  async function confirm() {
    if ((await make()) === null) return;
    toast.show({
      variant: "success",
      title: "Changed for all nodes",
      message: unset ? undefined : "They come to it while the company works.",
    });
    onMade();
  }

  const unset = Object.values(values).every((value) => value === null);
  const why = err ? refusedChange(err, tried ? LOST : "") : null;
  const answer = checked?.changed ? checked : null;
  // ONE THAT NOBODY SET moves from what the fleet has of it.
  const has = (path: string) => said.settings.find((s) => s.path === path)?.fleet?.is ?? undefined;
  const consequences: ConsequenceItem[] = answer?.deletes
    ? [{ kind: "fact", key: "deletes", tone: "danger", text: answer.deletes }]
    : [];
  const warnings = ((answer?.warnings ?? []) as ConfigWarning[]).filter((w) => w.introduced);
  const state = answer
    ? {
        // WHAT BECOMES OF THE COMPANY'S FILES the engine says in full.
        message:
          answer.files ||
          (unset
            ? "Nobody sets it from then on, and everything stays as it is now."
            : "Every node comes to it while the company works. None restarts."),
      }
    : checking
      ? {
          message: "The engine looks at the change first.",
          held: "The engine is looking at the change.",
        }
      : checked
        ? { message: "The fleet has that set already.", held: "Nothing would change." }
        : { message: "Nothing is changed yet.", held: "The fleet doesn’t take this change." };
  return (
    <ConfirmModal
      open
      title="Change this for all nodes?"
      message={state.message}
      changes={moveGroups(answer?.moves ?? [], has, "Not set")}
      consequences={consequences}
      confirmLabel={answer?.deletes ? "Change and delete" : "Change for all nodes"}
      destructive={Boolean(answer?.deletes)}
      confirmDisabled={!answer}
      confirmDisabledReason={state.held}
      submitting={busy}
      onConfirm={confirm}
      onClose={() => onClose(err)}
      outcome={
        why ? (
          <OrderRefusal refused={why} />
        ) : (
          tag !== opened &&
          !checking && (
            <Callout variant="info" role="status">
              <span>Somebody changed these settings since you opened this. Look at it again.</span>
            </Callout>
          )
        )
      }
    >
      {checking && <Skeleton variant="text" rows={2} label="The engine is looking at the change" />}
      {warnings.length > 0 && <ConfigWarnings warnings={warnings} title={brings} operator />}
    </ConfirmModal>
  );
}
