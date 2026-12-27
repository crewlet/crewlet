/**
 * How far an install has come: each node fetches the package itself, so each
 * says for itself whether it has it.
 */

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

export function Nodes({ write }: { write: ActivatedRevision }) {
  const { data } = useQuery("fleet", undefined, { pollMs: GETTING_POLL_MS });
  if (!data || data.nodes.length === 0) return null;
  const nodes = data.nodes.map((node) => ({ node, standing: fleetNodeStanding(node, write).kind }));
  const ready = nodes.every((n) => WORDS[n.standing].tone === "success");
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
