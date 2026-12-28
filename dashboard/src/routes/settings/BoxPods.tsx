/**
 * What the boxes on Kubernetes use together (`coord.BoxPods`): they are on the
 * cluster's machines, so no node's Machine card has them. A bar for each thing the
 * quota on their namespace limits, then what is open and what it uses now.
 *
 * NOTHING UNKNOWN IS DRAWN AS NOTHING: a quota that could not be read is not said to be
 * none, nor a box that is not measured to use nothing.
 */

import { Card, DescriptionList, type DescriptionListEntry } from "@crewlethq/ui";

import { fmtBytes, fmtCores, fmtCount, plural } from "~/lib/format.ts";
import { andList } from "~/lib/words.ts";
import type { BoxPods, BoxQuota, QuotaTaken } from "~/protocol/index.ts";
import { Bar, coresWords, type InUse } from "./Machine.tsx";

type Words = (used: number, hard: number) => string;

const cores: Words = (used, hard) => `${fmtCores(used)} of ${coresWords(hard)}`;
const bytes: Words = (used, hard) => `${fmtBytes(used)} of ${fmtBytes(hard)}`;

/** What a quota may limit, in the order it is drawn, by what a box has of it. */
const LIMITED: readonly [keyof BoxQuota, string, Words][] = [
  ["pods", "Boxes", (used, hard) => `${fmtCount(used)} of ${fmtCount(hard)}`],
  ["requests_cores", "CPU set aside", cores],
  ["requests_memory_bytes", "Memory set aside", bytes],
  ["limits_cores", "CPU ceilings", cores],
  ["limits_memory_bytes", "Memory ceilings", bytes],
];

/** So much of a limit taken. A LIMIT OF NONE IS FULL, where the kit's bar has no limit. */
function taken({ used, hard }: QuotaTaken, words: Words): InUse {
  const of = hard > 0 ? hard : 1;
  return { used: hard > 0 ? used : of, of, words: words(used, hard) };
}

const openBoxes = ({ runs, checks, questions }: BoxPods) => runs + checks + questions;

/** What the open boxes use now, and of how many of them that is said. */
function usedNow(pods: BoxPods): string {
  const { measured, cores: cpu, memory_bytes: memory } = pods;
  if (cpu === undefined || memory === undefined) {
    return "Not measured. The cluster measures a box within a minute, where it runs a metrics server.";
  }
  const use = `${coresWords(cpu)} and ${fmtBytes(memory)} of memory`;
  return measured < openBoxes(pods) ? `${use}, by the ${fmtCount(measured)} measured so far` : use;
}

function lines(pods: BoxPods): DescriptionListEntry[] {
  const { runs, checks, questions, quota } = pods;
  const open = [
    runs && plural(runs, "run"),
    checks && plural(checks, "check"),
    questions && `${fmtCount(questions)} for Ask Crewlet`,
  ].filter((of) => typeof of === "string");
  const out: DescriptionListEntry[] = [["Open", andList(open) || "None"]];
  if (open.length > 0) out.push(["In use", usedNow(pods)]);
  if (!quota) {
    out.push(["Quota", "It can’t be read. The log of the node that counts the boxes says why."]);
  } else if (LIMITED.every(([what]) => !quota[what])) {
    out.push(["Quota", "None. Only the cluster’s own size limits them."]);
  }
  return out;
}

export function BoxPodsCard({ pods }: { pods: BoxPods }) {
  const bars = LIMITED.flatMap(([what, label, words]) => {
    const limit = pods.quota?.[what];
    return limit ? [{ label, of: taken(limit, words), full: limit.used >= limit.hard }] : [];
  });
  return (
    <Card padding="none">
      <Card.Header
        count={fmtCount(openBoxes(pods))}
        subtitle="on the cluster’s own machines, not on these nodes"
      >
        <Card.Title>Boxes on Kubernetes</Card.Title>
      </Card.Header>
      <Card.Body padding="md">
        <div className="col gap-4">
          {bars.length > 0 && (
            <div className="grid grid-auto-lg">
              {bars.map(({ label, of, full }) => (
                <Bar key={label} label={label} of={of}>
                  {full && "Full. The next run waits until a box ends."}
                </Bar>
              ))}
            </div>
          )}
          <DescriptionList dense items={lines(pods)} />
        </div>
      </Card.Body>
    </Card>
  );
}
