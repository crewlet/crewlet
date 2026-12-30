/**
 * What a person does at a module's app once its connection is made: the
 * module's own steps, the address its events arrive at, and each value Crewlet
 * keeps for the connection, a secret it made to paste there among them.
 */

import { useState } from "react";
import { Button, Copyable, DescriptionList, EmptyValue, Section } from "@crewlethq/ui";
import { pathSegment, rest } from "~/protocol/index.ts";
import type { SetupKept, SetupRequirement, SetupStep } from "~/contract/setup.ts";
import { refusalText } from "~/lib/refusal.ts";
import { fillTemplate, savedPlaces, vendorLink } from "../places.ts";
import { StepsBox } from "../SetupSteps.tsx";
import type { Tool } from "./model.ts";
import "~/styles/integrations.css";

export function AtTheApp({ tool }: { tool: Tool }) {
  const state = tool.sections.find((s) => s.tool.module && s.tool.configured)?.tool;
  if (!state?.module) return null;
  const { announce = [], kept } = state.module;
  if (announce.length === 0 && shownOf(kept).length === 0 && !state.public_url) return null;
  return (
    <Section spacing="tight" title={`At ${tool.entry.name}`}>
      <AtApp
        announce={announce}
        kept={kept}
        address={state.public_url}
        asked={state.requirements}
      />
    </Section>
  );
}

/**
 * The kept values there is something to say of. One Crewlet makes is for a person to paste, so
 * it is said to be missing; one it only reads at the app may never have anything to hold.
 */
const shownOf = (kept: readonly SetupKept[] = []) => kept.filter((k) => k.present || k.made);

/** What is left at the app for the company's connection, or for one agent of it. */
export function AtApp({
  announce = [],
  kept,
  address,
  asked,
}: {
  announce?: SetupStep[] | undefined;
  kept?: SetupKept[] | undefined;
  address: string | undefined;
  /** What the form asks, whose saved answers fill the steps. */
  asked: readonly SetupRequirement[];
}) {
  const places = savedPlaces(asked);
  const rows: [string, React.ReactNode][] = [];
  if (address) {
    rows.push(["Address for events", <Value label="the address for events" value={address} />]);
  }
  for (const k of shownOf(kept)) rows.push([k.label, <Kept kept={k} />]);
  if (announce.length === 0 && rows.length === 0) return null;
  return (
    <div className="int-at-app">
      {announce.length > 0 && (
        <StepsBox
          steps={announce}
          fill={(words) =>
            fillTemplate(words, places, (field) => asked.find((r) => r.field === field))
          }
          resolveUrl={(url) => vendorLink(url, places)}
        />
      )}
      {rows.length > 0 && <DescriptionList dense termWidth="minmax(8rem, 16rem)" items={rows} />}
    </div>
  );
}

function Value({ label, value }: { label: string; value: string }) {
  return (
    <Copyable
      value={value}
      display={value}
      monospace
      truncate
      title={value}
      ariaLabel={`Copy ${label}`}
    />
  );
}

function Kept({ kept }: { kept: SetupKept }) {
  if (kept.value) return <Value label={kept.label} value={kept.value} />;
  if (!kept.present) return <EmptyValue label="Not there yet" />;
  return <Secret kept={kept} />;
}

/**
 * A secret, shown on a press alone: the engine answers it to an administrator
 * with a fresh sign-in, and logs who asked. It is held by this row and nothing
 * else, so leaving the page forgets it.
 */
function Secret({ kept }: { kept: SetupKept }) {
  const [value, setValue] = useState<string | null>(null);
  const [asking, setAsking] = useState(false);
  const [refused, setRefused] = useState("");
  const show = async () => {
    setAsking(true);
    setRefused("");
    try {
      const answer = (await rest.get(`/secrets/${pathSegment(kept.secret_name)}?reveal=true`)) as {
        value: string;
      };
      setValue(answer.value);
    } catch (err) {
      setRefused(refusalText(err));
    }
    setAsking(false);
  };
  return (
    <span className="int-secret">
      {value !== null && <Value label={kept.label} value={value} />}
      <Button
        size="small"
        variant="secondary"
        loading={asking}
        aria-label={`${value === null ? "Show" : "Hide"} ${kept.label}`}
        onClick={() => (value === null ? void show() : setValue(null))}
      >
        {value === null ? "Show" : "Hide"}
      </Button>
      {refused && (
        <span className="t-caption" role="alert">
          {refused}
        </span>
      )}
    </span>
  );
}
