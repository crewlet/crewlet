/**
 * What the company uses an app for, on the app's own page and on the page of
 * the Crewlet service whose place it takes: one row for each job, the engine's
 * (`settings`), which writes the company document's setting in place.
 *
 * WHICH APPS HAVE THE ROW IS THE ENGINE'S ANSWER: the row's choices are the
 * connections whose app does the job, so an app that keeps no work has none.
 */

import { EmptyValue, SettingsTable } from "@crewlethq/ui";
import { UnreadSetting } from "~/components/SettingEditor.tsx";
import { TextSetting } from "~/components/TextSetting.tsx";
import { useQuery } from "~/lib/useQuery.ts";
import { useViewer } from "~/lib/viewer.ts";

const TRACKER = "tracker.backend";

/** The engine's row for the tracker, asked for by an administrator alone. */
function useTrackerRow() {
  const viewer = useViewer();
  const settings = useQuery("settings", undefined, { enabled: viewer.admin });
  return {
    admin: viewer.admin,
    row: settings.data?.settings.find((r) => r.key === TRACKER),
    refetch: settings.refetch,
  };
}

/** Where the company keeps its work, as a row of a page's own settings. */
export function TrackerSetting({ area }: { area: string }) {
  const { admin, row, refetch } = useTrackerRow();
  if (!row) {
    return (
      <UnreadSetting label="Work tracker" settingKey={TRACKER}>
        {admin ? <EmptyValue /> : <EmptyValue label="Admins see this" />}
      </UnreadSetting>
    );
  }
  return (
    <TextSetting
      row={row}
      label="Work tracker"
      area={area}
      reread="Reload to see the settings as they are now."
      onApplied={refetch}
      hint="Tasks already filed stay where they are."
    />
  );
}

export function UsedFor({ connection, name }: { connection: string; name: string }) {
  const { row } = useTrackerRow();
  if (!row?.choices?.some((c) => c.value === connection)) return null;
  return (
    <SettingsTable aria-label={`What your company uses ${name} for`}>
      <TrackerSetting area={name} />
    </SettingsTable>
  );
}
