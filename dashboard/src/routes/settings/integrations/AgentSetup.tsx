/**
 * One agent's own setup at a module: what the module asks of the agent, on a
 * form of its own at an address of its own, and what is left at the app once it
 * is on. An agent's row on the Agents tab and its own page both open it.
 */

import { Button, ButtonLink } from "@crewlethq/ui";
import type { SetupSection } from "../SetupForm.tsx";
import type { AgentSetup } from "./access/AgentsAccess.tsx";
import { agentFormAddress } from "./address.ts";
import { AtApp } from "./AtTheApp.tsx";
import type { Tool } from "./model.ts";

/**
 * The form's one section for the agent with this handle, or undefined where the
 * connection has none to open: `held` says why nothing here may be changed, and
 * `readOnly` that the operator writes who is on, so only an agent already on
 * has something to give here.
 */
export function agentSection(
  tool: Tool,
  handle: string,
  held: string | undefined,
  readOnly: string | undefined,
): SetupSection | undefined {
  const state = tool.sections.find((s) => s.tool.module && s.tool.configured)?.tool;
  const seat = state?.seats?.find((s) => s.handle === handle);
  if (!state || !seat?.module || held || (readOnly && !seat.enrolled)) return undefined;
  if (seat.requirements.every((r) => r.hidden)) return undefined;
  return { name: seat.name || handle, tool: state, seat: handle };
}

/**
 * What each agent's row draws of its setup, or null for a tool that asks nothing of one.
 * The way to its form is held while `unsaved` says why: the form would open without
 * what was chosen on the row.
 */
export function agentSetupFor(
  tool: Tool,
  held: string | undefined,
  readOnly: string | undefined,
): (handle: string, unsaved?: string) => AgentSetup | null {
  return (handle, unsaved) => {
    const seat = tool.sections
      .flatMap((s) => (s.tool.configured ? (s.tool.seats ?? []) : []))
      .find((s) => s.handle === handle);
    if (!seat?.module) return null;
    const label = seat.enrolled && seat.satisfied ? "Edit setup" : "Set up";
    const named = `${label}: ${seat.name || handle}`;
    return {
      open: !agentSection(tool, handle, held, readOnly) ? null : unsaved ? (
        <Button size="small" variant="secondary" disabledReason={unsaved} aria-label={named}>
          {label}
        </Button>
      ) : (
        <ButtonLink
          size="small"
          variant="secondary"
          href={agentFormAddress(tool.entry.key, handle)}
          aria-label={named}
        >
          {label}
        </ButtonLink>
      ),
      about: (
        <AtApp
          announce={seat.module.announce}
          kept={seat.module.kept}
          address={seat.public_url}
          asked={seat.requirements}
        />
      ),
    };
  };
}
