/** How a setting of the whole fleet is drawn in its row, whichever page that is on. */

import type { FleetSettingStanding } from "~/lib/fleetSettings.ts";
import { marked } from "~/ui/Problems.tsx";

/** The pencil of the setting at `path`, which a link to it brings into view. */
export const pencilID = (path: string) => `fleet-setting-${path}`;

/** Why none of them can be changed while the engine can't say what is set. */
export const UNREAD = "What is set can’t be read just now.";

/** What it is to be, and under that how far the fleet is from it. */
export function Standing({ stands }: { stands: FleetSettingStanding | undefined }) {
  return (
    <span className="setting-value">
      <span>{stands ? stands.value : "Not known yet"}</span>
      {stands?.far && (
        <span className={stands.stuck ? "t-caption setting-value-stuck" : "t-caption"}>
          {marked(stands.far, "inherit")}
        </span>
      )}
    </span>
  );
}
