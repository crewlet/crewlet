/**
 * A growth product's own part of its integration page: the caps its agents
 * spend within, and what they changed there.
 */

import { Section } from "@crewlethq/ui";
import { useViewer } from "~/lib/viewer.ts";
import { capWords } from "./words.ts";
import { RecentChanges } from "./RecentChanges.tsx";
import { SpendCapsSection } from "./SpendCaps.tsx";
import "~/styles/growth.css";

export function GrowthProductSection({ kind, product }: { kind: string; product: string }) {
  const viewer = useViewer();
  return (
    <div className="growth-product">
      <SpendCapsSection kind={kind} words={capWords(kind, product)} accounts={[]} />
      {/* THE ACCESS LOG IS AN ADMINISTRATOR'S, so only one is shown what agents did here. */}
      {viewer.admin ? (
        <Section spacing="tight" title="Recent agent changes">
          <RecentChanges product={kind} accounts={new Map()} />
        </Section>
      ) : null}
    </div>
  );
}
