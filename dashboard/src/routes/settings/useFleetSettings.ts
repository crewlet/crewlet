/** What the whole fleet has one value of, for each page that shows any of it. */

import { useState } from "react";
import type { FleetSettings, FleetSettingsSet } from "~/contract/nodeSettings.ts";
import { onItsWay } from "~/lib/fleetSettings.ts";
import { refusalText } from "~/lib/refusal.ts";
import { useRest } from "~/lib/useRest.ts";
import { rest } from "~/protocol/index.ts";
import { FLEET_POLL_MS, UNDER_WAY_POLL_MS } from "./useFleet.ts";

/** An answer that says what is set. */
export type FleetSettingsSaid = FleetSettings & { fleet: FleetSettingsSet };

const says = (answer: FleetSettings | null): answer is FleetSettingsSaid => Boolean(answer?.fleet);

/** What the fleet has set, as it was last read, and why it can't be read just now. */
export function useFleetSettings() {
  const [last, setLast] = useState<FleetSettingsSaid | null>(null);
  const moving = last?.settings.some((s) => s.fleet && onItsWay(s.fleet)) ?? false;
  const read = useRest(
    "the settings of the whole fleet",
    (signal) => rest.get("/fleet/settings?class=fleet", signal) as Promise<FleetSettings>,
    { pollMs: moving ? UNDER_WAY_POLL_MS : FLEET_POLL_MS },
  );
  if (says(read.data) && read.data !== last) setLast(read.data);
  const unread = read.error ? refusalText(read.error) : (read.data?.fleet_error ?? "");
  return { ...read, last, unread };
}
