import { Tag } from "@crewlethq/ui";

import { awayWord, engineFailure, type NodeDoing } from "~/lib/nodeAway.ts";

/** The tag a node that takes no work wears, on every surface that names it. */
export function AwayTag({
  away,
  title,
}: {
  away: NodeDoing & { overdue?: boolean };
  title?: string;
}) {
  return away.overdue ? (
    <Tag variant="danger" title={title}>
      not back
    </Tag>
  ) : (
    <Tag variant={engineFailure(away) ? "danger" : "warning"} title={title}>
      {awayWord(away)}
    </Tag>
  );
}
