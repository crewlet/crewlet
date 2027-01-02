/** The fleet as a node's screens read it: Nodes, a node's page and its settings. */

import { useEffect, useMemo, useState } from "react";
import type { AwayNode } from "~/contract/fleet.ts";
import { underWay } from "~/lib/nodeAway.ts";
import { isGrowing } from "~/lib/fleetGrowth.ts";
import { comesSoon } from "~/lib/nodeJoin.ts";
import { goesOn } from "~/lib/nodeRemoval.ts";
import { useQuery } from "~/lib/useQuery.ts";
import type { FleetAnswer } from "~/protocol/index.ts";

/**
 * The lease table has no push behind it, so it polls — at 15 seconds, chosen
 * against the lease TTL rather than picked: a poll slower than the TTL would
 * show a node as alive after its lease had already expired somewhere else.
 */
export const FLEET_POLL_MS = 15_000;

/**
 * And how often while a node restarts, drains or stops, or is removed and waits for nobody, or a
 * new server is about to ask, or the company's data is to move: a restart is over in seconds, so the ordinary poll would show one step
 * of it, and whoever has just run a line looks for its server here. The command line's `-wait` asks
 * as often.
 */
export const UNDER_WAY_POLL_MS = 2_000;

/**
 * The fleet as this screen reads it, and `told` for a node's own answer to an order: what
 * it says of itself, where it says anything, stands on screen until the next reading, which
 * is asked for at once.
 */
export function useFleet(enabled = true) {
  const [moving, setMoving] = useState(false);
  const read = useQuery("fleet", undefined, {
    enabled,
    pollMs: moving ? UNDER_WAY_POLL_MS : FLEET_POLL_MS,
  });
  const [said, setSaid] = useState<{ over: FleetAnswer; by: AwayNode } | null>(null);
  const { refetch } = read;
  const data = useMemo(
    () =>
      read.data && said?.over === read.data
        ? {
            ...read.data,
            away: [...read.data.away.filter((a) => a.node !== said.by.node), said.by],
          }
        : read.data,
    [read.data, said],
  );
  const some =
    data !== undefined &&
    data !== null &&
    (data.away.some(underWay) ||
      data.removals.some(goesOn) ||
      data.joins.some(comesSoon) ||
      Boolean(data.growth && isGrowing(data.growth)));
  useEffect(() => setMoving(some), [some]);
  const told = (by?: AwayNode) => {
    if (read.data && by) setSaid({ over: read.data, by });
    refetch();
  };
  return { ...read, data, told };
}
