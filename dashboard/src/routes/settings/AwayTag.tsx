import { Tag } from "@crewlethq/ui";

import { awayWord, engineFailure, isStopped, type NodeDoing } from "~/lib/nodeAway.ts";

/**
 * The tag a node that takes no work wears, on every surface that names it: quiet for one
 * that somebody stopped, whether or not anything still answers for it.
 */
export function AwayTag({
  away,
  title,
}: {
  away: NodeDoing & { overdue?: boolean };
  title?: string;
}) {
  const stopped = isStopped(away);
  if (away.overdue && !stopped) {
    return (
      <Tag variant="danger" title={title}>
        not back
      </Tag>
    );
  }
  return (
    <Tag variant={stopped ? "neutral" : engineFailure(away) ? "danger" : "warning"} title={title}>
      {awayWord(away)}
    </Tag>
  );
}
