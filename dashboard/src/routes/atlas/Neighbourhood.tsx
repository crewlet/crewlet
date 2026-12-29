/**
 * One entry among its neighbours, in the map's own look: what uses it, the
 * entry, what it depends on, what it runs on and what stands around it, each
 * in the cluster that says how it relates. A still diagram (no zoom bar, no
 * legend), read from one step along every relation in both directions.
 */

import { useMemo } from "react";
import {
  GraphCanvas,
  type GraphBand,
  type GraphEdge,
  type GraphLane,
  type GraphNode,
} from "@crewlethq/ui";
import type { AtlasMapEdge, AtlasSummary, AtlasTraceAnswer } from "~/contract/atlas.ts";
import { MAP_LABELS, cardOf, lineOf } from "./graph.tsx";
import { RELATIONS } from "./words.ts";

type Cluster = "used" | "self" | "uses" | "runs" | "around";

const CLUSTERS: Readonly<Record<Cluster, GraphLane>> = {
  used: { id: "used", label: "Relies on it" },
  self: { id: "self", label: "This entry" },
  uses: { id: "uses", label: "Depends on" },
  runs: { id: "runs", label: "Runs on", columns: 2 },
  around: { id: "around", label: "Around it", columns: 2 },
};

/** On a wide surface: the entry's path across, what it stands on and what stands around under it. */
const WIDE: readonly (readonly Cluster[])[] = [
  ["used", "self", "uses"],
  ["runs", "around"],
];
/** On a sheet: one cluster under another, each two columns wide. */
const STACKED: readonly (readonly Cluster[])[] = [
  ["used"],
  ["self"],
  ["uses"],
  ["runs"],
  ["around"],
];

/** The cluster a neighbour stands in, read off the relation that joins it to the entry. */
function clusterOf(edge: AtlasMapEdge, self: string): Cluster {
  if (edge.family === "around") return "around";
  if (edge.to === self) return "used";
  return edge.family === "runs_on" ? "runs" : "uses";
}

/** How many neighbours the diagram stands in each of its clusters. */
export interface Touching {
  /** The entries that rely on this one. */
  usedBy: number;
  /** The entries it relies on: what it depends on and what it runs on. */
  reliesOn: number;
  /** The entries around it: its account, its monitors, what it is built from. */
  around: number;
}

/** A diagram's neighbours counted by the cluster each stands in. */
export function touching(nodes: readonly GraphNode[]): Touching {
  const count = (...lanes: Cluster[]) =>
    nodes.filter((node) => (lanes as string[]).includes(node.lane)).length;
  return { usedBy: count("used"), reliesOn: count("uses", "runs"), around: count("around") };
}

/** The diagram of one entry: its cards and its lines. */
export type Near = ReturnType<typeof neighbourhood>;

/** One related entry and how it relates, from either side: "Runs on", "Depends on it". */
export interface Related {
  relation: string;
  entry: AtlasSummary;
}

/**
 * WHAT ONE ENTRY TOUCHES, ONE STEP OUT, IN ONE GROUPING: what relies on it,
 * what it relies on (what it calls and what it runs on) and what stands around
 * it, each neighbour once, in the group of its first relation (the path's,
 * before what it runs on, before what stands around). The diagram draws these
 * clusters, the sentence over it counts them, and the sheet's and the page's
 * lists list them, so one entry never reports two counts of one thing. Every
 * hop is another question, and says so ([AtlasMap]'s dock, the page's trace).
 */
function placed(
  self: string,
  down: AtlasTraceAnswer | null,
  up: AtlasTraceAnswer | null,
): {
  summaries: Map<string, AtlasSummary>;
  lines: Map<string, AtlasMapEdge>;
  chosen: Map<string, { cluster: Cluster; edge: AtlasMapEdge }>;
} {
  const summaries = new Map<string, AtlasSummary>();
  const lines = new Map<string, AtlasMapEdge>();
  for (const trace of [down, up]) {
    for (const summary of trace?.hops[0]?.entries ?? []) summaries.set(summary.id, summary);
    for (const edge of trace?.edges ?? []) {
      if (edge.from !== self && edge.to !== self) continue;
      lines.set(`${edge.from}>${edge.to}:${edge.relation}`, edge);
    }
  }
  const rank: Cluster[] = ["used", "uses", "runs", "around"];
  const chosen = new Map<string, { cluster: Cluster; edge: AtlasMapEdge }>();
  for (const edge of lines.values()) {
    const other = edge.from === self ? edge.to : edge.from;
    if (!summaries.has(other)) continue;
    const cluster = clusterOf(edge, self);
    const held = chosen.get(other);
    if (!held || rank.indexOf(cluster) < rank.indexOf(held.cluster))
      chosen.set(other, { cluster, edge });
  }
  return { summaries, lines, chosen };
}

/** What one entry touches, one step out: see [placed]. */
export interface RelatedGroups {
  /** The entries that rely on it: "Depends on it". */
  reliedOnBy: Related[];
  /** What it relies on: what it calls, then what it runs on. */
  reliesOn: Related[];
  /** Its account, its monitors, what it is built and deployed from. */
  around: Related[];
}

export function relatedOf(
  self: string,
  down: AtlasTraceAnswer | null,
  up: AtlasTraceAnswer | null,
): RelatedGroups {
  const { summaries, chosen } = placed(self, down, up);
  const out: RelatedGroups = { reliedOnBy: [], reliesOn: [], around: [] };
  const runs: Related[] = [];
  for (const [id, { cluster, edge }] of chosen) {
    const entry = summaries.get(id)!;
    const words = RELATIONS[edge.relation];
    const related = { relation: edge.from === self ? words : `${words} it`, entry };
    if (cluster === "used") out.reliedOnBy.push(related);
    else if (cluster === "around") out.around.push(related);
    else if (cluster === "runs") runs.push(related);
    else out.reliesOn.push(related);
  }
  out.reliesOn.push(...runs);
  return out;
}

/** The entry and everything one step from it as the diagram's cards and lines. */
export function neighbourhood(
  self: AtlasSummary,
  down: AtlasTraceAnswer | null,
  up: AtlasTraceAnswer | null,
  now: number,
): { nodes: GraphNode[]; edges: GraphEdge[] } {
  const { summaries, lines, chosen } = placed(self.id, down, up);
  const apps = { ...up?.vendor_apps, ...down?.vendor_apps };
  const nodes: GraphNode[] = [{ ...cardOf(self, now, apps), lane: "self" }];
  for (const [id, { cluster }] of chosen) {
    const summary = summaries.get(id);
    if (summary) nodes.push({ ...cardOf(summary, now, apps), lane: cluster });
  }
  return {
    nodes,
    edges: [...lines.values()]
      .filter((edge) => chosen.has(edge.from === self.id ? edge.to : edge.from))
      .map(lineOf),
  };
}

export function Neighbourhood({
  self,
  near,
  stacked = false,
}: {
  self: AtlasSummary;
  /** The entry and what stands one step from it ([neighbourhood]). */
  near: Near;
  /** One cluster under another, for a sheet too narrow for the path across. */
  stacked?: boolean;
}) {
  const { nodes, edges } = near;
  // A CLUSTER NOTHING STANDS IN IS LEFT OUT rather than drawn empty: a still
  // diagram is short of room, and the sections beside it say what is missing.
  const bands = useMemo<GraphBand[]>(() => {
    const filled = new Set(nodes.map((node) => node.lane));
    return (stacked ? STACKED : WIDE)
      .map((row, i) => ({
        id: `row-${i}`,
        lanes: row.filter((id) => filled.has(id)).map((id) => CLUSTERS[id]),
      }))
      .filter((band) => band.lanes.length > 0);
  }, [nodes, stacked]);
  return (
    <div className="atlas-near" data-rows={bands.length}>
      <GraphCanvas
        label={`${self.name} and what it touches`}
        bands={bands}
        nodes={nodes}
        edges={edges}
        labels={MAP_LABELS}
        selectedId={self.id}
        chrome={false}
      />
    </div>
  );
}
