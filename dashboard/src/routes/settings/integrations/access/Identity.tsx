/**
 * Whose account an agent works with at the vendor: the choice, where the
 * company has one, or the engine's line saying there is none.
 */

import { SegmentedControl, Text } from "@crewlethq/ui";
import type { AccessIdentityMode, AccessSeat } from "~/contract/access.ts";
import { useId } from "react";
import { identityEffect, type Lane } from "./logic.ts";
import { IDENTITY_NAMES } from "./words.ts";

/** Whose account the vendor sees, where every agent works with the company's. */
export function IdentityLine({ said }: { said: string }) {
  return (
    <div className="agent-access-identity">
      <Text as="p" variant="caption" tone="secondary">
        {said}
      </Text>
    </div>
  );
}

export interface IdentityChoiceProps {
  seat: AccessSeat;
  lane: Lane;
  /** Who the agent works as as the draft stands, and as it is saved. */
  want: AccessIdentityMode;
  saved: AccessIdentityMode | undefined;
  /** Who the vendor sees now, in the engine's words; absent where the agent is off. */
  said: string | undefined;
  /** Why nothing here may change now, or undefined. */
  held: string | undefined;
  onChoose: (to: AccessIdentityMode) => void;
}

/**
 * Whose account an agent works with, where the company chooses: a setting of
 * the draft like its level, with what a change does said under it.
 */
export function IdentityChoice({
  seat,
  lane,
  want,
  saved,
  said,
  held,
  onChoose,
}: IdentityChoiceProps) {
  const note = useId();
  const closed = want === "own" ? undefined : lane.own_unavailable;
  return (
    <div className="agent-access-identity">
      <SegmentedControl<AccessIdentityMode>
        semantics="radio"
        activate="manual"
        size="sm"
        label={`Whose account ${seat.name} works with`}
        value={want}
        onValueChange={onChoose}
        options={(["own", "company"] as const).map((mode) => ({
          value: mode,
          label: IDENTITY_NAMES[mode],
          disabled: held !== undefined || (mode === "own" && closed !== undefined),
          describedBy: note,
        }))}
      />
      <Text as="p" id={note} variant="caption" tone="secondary">
        {held ?? (want !== saved ? identityEffect(lane, seat.name, want) : (closed ?? said))}
      </Text>
    </div>
  );
}
