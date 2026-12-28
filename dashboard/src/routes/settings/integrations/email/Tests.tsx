/**
 * What email waits for, and what its servers found: each test once for all the servers that
 * agree, what says no first, and the ones that say yes folded away.
 */

import { Disclosure, Section, StatusDot } from "@crewlethq/ui";
import { AgoTime } from "~/components/AgoTime.tsx";
import type { EmailWayIn } from "~/contract/email.ts";
import { plural } from "~/lib/format.ts";
import { andList } from "~/lib/words.ts";
import { marked } from "~/ui/Problems.tsx";
import type { Standing, Thing } from "./state.ts";
import { ANSWER_WORDS } from "./words.tsx";

/** The servers named in a row before the rest are counted. */
const NAMED = 3;

export function Missing({
  standing,
  wayIn,
  named,
}: {
  standing: Standing;
  wayIn: EmailWayIn | null;
  /** Whether the servers are named: where the fleet has more than one. */
  named: boolean;
}) {
  // THE LAST THING TO DO, which nobody can do before a server's door is open.
  const unseen = standing.open.length === 0 && wayIn?.answer !== "yes" ? wayIn : null;
  if (standing.open.length === 0 && !unseen) return null;
  return (
    <Section
      spacing="tight"
      title="What is missing"
      description={
        standing.state === "off" ? "Nothing of this keeps you from turning email on." : undefined
      }
    >
      <ul className="int-issues">
        {standing.open.map((thing) => (
          <ThingRow key={thing.key} thing={thing} named={named} />
        ))}
        {unseen && (
          <ThingRow
            thing={{
              key: "way_in",
              title: "An email from outside",
              answer: unseen.answer,
              said: [unseen.said, unseen.do].filter(Boolean).join(" "),
              servers: [],
            }}
            named={false}
          />
        )}
      </ul>
      {standing.othersFollow && (
        <p className="t-caption">
          The other tests follow once the mail server’s name leads to a server of yours.
        </p>
      )}
    </Section>
  );
}

export function Passed({ things, named }: { things: readonly Thing[]; named: boolean }) {
  if (things.length === 0) return null;
  return (
    <Disclosure title="Tests that say yes" count={things.length} lazy>
      <ul className="int-issues">
        {things.map((thing) => (
          <ThingRow key={thing.key} thing={thing} named={named} />
        ))}
      </ul>
    </Disclosure>
  );
}

function ThingRow({ thing, named }: { thing: Thing; named: boolean }) {
  const { label, tone } = ANSWER_WORDS[thing.answer];
  const servers = named && thing.servers.length > 0 ? `On ${someOf(thing.servers)}` : "";
  return (
    <li className="int-issue">
      <div className="int-issue-text">
        <span className="int-issue-problem">{marked(thing.title)}</span>
        {thing.said && <span className="t-caption">{marked(thing.said)}</span>}
        {(servers || thing.asked) && (
          <span className="int-issue-meta">
            <span title={thing.servers.length > NAMED ? andList(thing.servers) : undefined}>
              {servers}
            </span>
            {servers && thing.asked && <span className="int-issue-sep">·</span>}
            {thing.asked && (
              <span>
                Looked at <AgoTime value={thing.asked} />
              </span>
            )}
          </span>
        )}
      </div>
      <StatusDot tone={tone}>{label}</StatusDot>
    </li>
  );
}

function someOf(servers: readonly string[]): string {
  const rest = servers.length - NAMED;
  return andList(rest > 0 ? [...servers.slice(0, NAMED), plural(rest, "other server")] : servers);
}
