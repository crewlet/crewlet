/**
 * How far an install has come: each node fetches the package itself, so each
 * says for itself whether it has it.
 */

import { useEffect } from "react";
import { Section, StatusDot } from "@crewlethq/ui";
import { useQuery } from "~/lib/useQuery.ts";
import { plural } from "~/lib/format.ts";
import { fleetNodeStanding, type ActivatedRevision, type Standing } from "~/lib/nodeStanding.ts";

/** While a node is getting it: fast enough to be seen, and an engine that is busy is not asked more. */
const GETTING_POLL_MS = 4_000;

const WORDS: Record<Standing["kind"], { tone: "success" | "info" | "danger"; label: string }> = {
  applied: { tone: "success", label: "Ready" },
  // A LATER CHANGE of the settings took this one's place on the node, and
  // names the module as this one did.
  passed: { tone: "success", label: "Ready" },
  applying: { tone: "info", label: "Getting it" },
  refused: { tone: "danger", label: "Couldn't get it" },
};

export function Nodes({ write, onReady }: { write: ActivatedRevision; onReady: () => void }) {
  const { data } = useQuery("fleet", undefined, { pollMs: GETTING_POLL_MS });
  const nodes = (data?.nodes ?? []).map((node) => ({
    node,
    standing: fleetNodeStanding(node, write).kind,
  }));
  const have = nodes.filter((n) => WORDS[n.standing].tone === "success").length;
  // THE PAGE READS WHAT IS INSTALLED AGAIN once one more has it, so it offers to set the
  // module up when these lines say that it is there.
  useEffect(() => {
    if (have > 0) onReady();
  }, [have, onReady]);
  if (nodes.length === 0) return null;
  const ready = have === nodes.length;
  return (
    <Section
      spacing="tight"
      title={`${ready ? "Installed" : "Installing"} on ${plural(nodes.length, "node")}`}
    >
      <ul className="int-nodes">
        {nodes.map(({ node, standing }) => (
          <li key={node.id}>
            <span>{node.id}</span>
            <StatusDot tone={WORDS[standing].tone}>{WORDS[standing].label}</StatusDot>
            {standing === "refused" && node.config_error && (
              <p className="t-caption">{node.config_error}</p>
            )}
          </li>
        ))}
      </ul>
    </Section>
  );
}
