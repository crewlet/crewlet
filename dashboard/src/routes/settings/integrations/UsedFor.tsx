/**
 * What the company uses an app for, on the app's own page and on the page of
 * the Crewlet service whose place it takes: one row for each job, the engine's
 * (`settings`), which writes the company document's setting in place.
 *
 * WHICH APPS HAVE A ROW IS THE ENGINE'S ANSWER: the row's choices are the
 * connections whose app does the job, so an app that keeps no work has none for
 * the tracker.
 */

import { EmptyValue, SettingsTable } from "@crewlethq/ui";
import { UnreadSetting } from "~/components/SettingEditor.tsx";
import { TextSetting } from "~/components/TextSetting.tsx";
import { useQuery } from "~/lib/useQuery.ts";
import { useViewer } from "~/lib/viewer.ts";

/**
 * Each job as its row: the setting's key, what it is called there and in a
 * sentence, and what a change leaves alone.
 */
const JOBS = {
  tracker: {
    key: "tracker.backend",
    label: "Work tracker",
    as: "work tracker",
    hint: "Tasks already filed stay where they are. A move to an app counts at once. Worklet starts once each node restarts, so keep the app connected until then.",
  },
  knowledge: {
    key: "knowledge.backend",
    label: "Knowledge base",
    as: "knowledge base",
    hint: "Pages already written stay where they are. A move to an app counts at once. Doclet starts once each node restarts, so keep the app connected until then.",
  },
  chat: {
    key: "chat.backend",
    label: "Company chat",
    as: "chat",
    hint: "Conversations stay where they are. A move to an app counts at once. Chatlet starts once each node restarts, so keep the app connected until then.",
  },
} as const;

type Job = keyof typeof JOBS;

/** The engine's rows, asked for by an administrator alone. */
function useJobRows() {
  const viewer = useViewer();
  const settings = useQuery("settings", undefined, { enabled: viewer.admin });
  return {
    admin: viewer.admin,
    rowOf: (job: Job) => settings.data?.settings.find((r) => r.key === JOBS[job].key),
    reading: settings.loading,
    refetch: settings.refetch,
  };
}

/** Which app does a job for the company, as a row of a page's own settings. */
export function JobSetting({ job, area }: { job: Job; area: string }) {
  const { admin, rowOf, refetch } = useJobRows();
  const { key, label, hint } = JOBS[job];
  const row = rowOf(job);
  if (!row) {
    return (
      <UnreadSetting label={label} settingKey={key}>
        {admin ? <EmptyValue /> : <EmptyValue label="Admins see this" />}
      </UnreadSetting>
    );
  }
  return (
    <TextSetting
      row={row}
      label={label}
      area={area}
      reread="Reload to see the settings as they are now."
      onApplied={refetch}
      hint={hint}
    />
  );
}

/** One job a connection does for the company: "chat", and what moving it leaves alone. */
export interface JobHeld {
  as: string;
  hint: string;
}

/** The jobs the company has given to any of these connections, "reading" until that is known. */
export function useJobsHeldBy(connections: readonly string[]): JobHeld[] | "reading" {
  const { rowOf, reading } = useJobRows();
  if (reading) return "reading";
  return (Object.keys(JOBS) as Job[])
    .filter((job) => connections.some((c) => rowOf(job)?.value === c))
    .map((job) => ({ as: JOBS[job].as, hint: JOBS[job].hint }));
}

export function UsedFor({ connection, name }: { connection: string; name: string }) {
  const { rowOf } = useJobRows();
  const jobs = (Object.keys(JOBS) as Job[]).filter((job) =>
    rowOf(job)?.choices?.some((c) => c.value === connection),
  );
  if (jobs.length === 0) return null;
  return (
    <SettingsTable aria-label={`What your company uses ${name} for`}>
      {jobs.map((job) => (
        <JobSetting key={job} job={job} area={name} />
      ))}
    </SettingsTable>
  );
}
