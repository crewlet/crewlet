/** The lines every pane about an executor ends or begins with. */

import { Link, Text } from "@crewlethq/ui";
import { href } from "~/app/router.tsx";
import { runStanding } from "~/lib/runStanding.ts";
import type { OrgIndex } from "~/lib/seats.ts";
import type { ExecutorRow } from "~/protocol/index.ts";

/** The way from an executor's question to its page, after what is said of its hold. */
export function RunLink({ turnId, hold = "" }: { turnId: string; hold?: string }) {
  return (
    <Text as="p" variant="caption">
      {hold ? `${hold}. ` : ""}
      <Link href={href(["live", "executors", turnId])} size="inherit">
        Open the executor
      </Link>
    </Text>
  );
}

/**
 * WHOM A RUN WAITS ON, where it is not the reader: a run they may answer that
 * is put to somebody else (the Inbox's "Waiting on others" group) says so
 * before anything else, so the controls under it read as stepping in rather
 * than as a question put to them. Nothing for a run that waits on the reader.
 */
export function StandingLine({ run, index }: { run: ExecutorRow; index: OrgIndex }) {
  const standing = runStanding(run, (h) => index.byHandle.get(h)?.name ?? h);
  if (standing.needs) return null;
  return (
    <Text as="p" variant="caption">
      {standing.answers ? `${standing.word}. You can answer it.` : `${standing.word}.`}
    </Text>
  );
}
