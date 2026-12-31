/**
 * Where the company's files are, as one row of settings with the pencil to the
 * form that says it (`FilesDialog`): on the page of the settings that all nodes
 * have one value of, and on File storage.
 */

import { SettingsTable } from "@crewlethq/ui";
import { useState } from "react";
import { SettingPencil } from "~/components/SettingEditor.tsx";
import { FILES_AT, filesStanding } from "~/lib/fleetFiles.ts";
import { FilesDialog } from "./FilesDialog.tsx";
import { pencilID, Standing, UNREAD } from "./FleetSettingStanding.tsx";
import type { FleetSettingsSaid } from "./useFleetSettings.ts";

export function FilesRow({
  label,
  said,
  unread,
  reread,
}: {
  label: string;
  /** What the fleet has set, as it was last read. */
  said: FleetSettingsSaid;
  /** Why it can't be read just now, "" where it can. */
  unread: string;
  reread: () => Promise<void>;
}) {
  const [changing, setChanging] = useState(false);
  const told = said.settings.find((s) => s.path === FILES_AT)?.fleet?.value ?? null;
  return (
    <>
      <SettingsTable.Row
        label={label}
        settingKey={FILES_AT}
        source={told === null ? "Not set" : "Set for all nodes"}
        changed={told !== null}
        actions={
          <SettingPencil
            id={pencilID(FILES_AT)}
            label={label}
            held={unread ? UNREAD : undefined}
            onClick={() => setChanging(true)}
          />
        }
      >
        <Standing stands={filesStanding(said.files)} />
      </SettingsTable.Row>
      {changing && <FilesDialog said={said} reread={reread} onClose={() => setChanging(false)} />}
    </>
  );
}
