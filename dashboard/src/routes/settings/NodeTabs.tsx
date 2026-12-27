/**
 * One node's page as tabs: what the fleet knows of it, and a look inside it, which the node
 * answers itself.
 *
 * ONLY WHERE SOMETHING ANSWERS FOR IT, so a node that is gone has none. One whose engine is
 * down says what it logged and what runs on its machine, but there is no engine to watch.
 */

import { TabPanel, Tabs } from "@crewlethq/ui";
import { useId, type ReactNode } from "react";

import { useTab } from "~/app/frame/tabs.ts";
import { NodeEngineTab } from "./NodeEngine.tsx";
import { NodeLogTab } from "./NodeLog.tsx";
import { NodeProgramsTab } from "./NodePrograms.tsx";

const DOWN = [
  { value: "overview", label: "Overview" },
  { value: "log", label: "Log" },
  { value: "programs", label: "Programs" },
] as const;
const RUNNING = [...DOWN, { value: "engine", label: "Engine" }] as const;

export function NodeTabs({
  node,
  running,
  children,
}: {
  node: string;
  /** Whether its engine runs. */
  running: boolean;
  /** What the fleet knows of it. */
  children: ReactNode;
}) {
  const tabs = running ? RUNNING : DOWN;
  const [shown, setShown] = useTab(
    "tab",
    tabs.map((t) => t.value),
  );
  const panel = useId();
  return (
    <div className="tab-detail">
      <Tabs
        variant="underline"
        overflow="menu"
        ariaLabel={`${node} sections`}
        panelId={panel}
        value={shown}
        onValueChange={(value) => setShown(value as typeof shown)}
        items={[...tabs]}
      />
      <TabPanel id={panel} value={shown} className="tabpanel">
        {shown === "overview" && children}
        {shown === "log" && <NodeLogTab node={node} />}
        {shown === "programs" && <NodeProgramsTab node={node} />}
        {shown === "engine" && <NodeEngineTab node={node} />}
      </TabPanel>
    </div>
  );
}
