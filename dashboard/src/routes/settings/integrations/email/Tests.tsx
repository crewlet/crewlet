/**
 * What email waits for, how each mail server stands where there are several, and what their
 * tests found: each test once for all the servers that agree, what says no first, and the ones
 * that say yes folded away.
 */

import { Disclosure, Section, StatusDot } from "@crewlethq/ui";
import { AgoTime } from "~/components/AgoTime.tsx";
import type { EmailNode, EmailStatusAnswer } from "~/contract/email.ts";
import { plural } from "~/lib/format.ts";
import { andList } from "~/lib/words.ts";
import { marked } from "~/ui/Problems.tsx";
import { canTurnOn, serverLines, type Standing, type Thing } from "./state.ts";
import { answerWords } from "./words.tsx";

/** The servers named in a row before the rest are counted. */
const NAMED = 3;

export function Missing({
  status,
  standing,
  named,
}: {
  status: EmailStatusAnswer;
  standing: Standing;
  /** Whether the servers are named: where the fleet has more than one. */
  named: boolean;
}) {
  // NO TEST SEES WHETHER OTHERS GET IN, and nobody can try it before a server's door is open.
  const unseen =
    standing.opened && status.way_in && status.way_in.answer !== "yes" ? status.way_in : null;
  if (standing.open.length === 0 && !unseen) return null;
  return (
    <Section
      spacing="tight"
      title="What is missing"
      description={
        standing.state === "off" && canTurnOn(status)
          ? "Nothing of this keeps you from turning email on."
          : undefined
      }
    >
      {standing.open.length > 0 && <Things things={standing.open} named={named} />}
      {standing.othersFollow && (
        <p className="t-caption">
          The other tests follow once the mail server’s name leads to a server of yours.
        </p>
      )}
      {unseen && (
        <>
          {standing.open.length > 0 && (
            <p className="t-caption">Nothing waits for this, and no test can see it:</p>
          )}
          <Things
            things={[
              {
                key: "way_in",
                title: "An email from outside",
                answer: unseen.answer,
                said: [unseen.said, unseen.do].filter(Boolean).join(" "),
                servers: [],
              },
            ]}
            named={false}
          />
        </>
      )}
    </Section>
  );
}

/** How each mail server stands, where a company has several. */
export function Servers({ nodes }: { nodes: readonly EmailNode[] }) {
  const lines = serverLines(nodes);
  if (lines.length < 2) return null;
  return (
    <Section spacing="tight" title="Mail servers">
      <ul className="int-issues">
        {lines.map(({ node, door, since, does }) => (
          <li key={node} className="int-issue">
            <div className="int-issue-text">
              <span className="int-issue-problem">{node}</span>
              <span className="t-caption">{does}</span>
            </div>
            <StatusDot tone={door.tone}>
              {door.label}
              {since && (
                <>
                  {" "}
                  since <AgoTime since value={since} />
                </>
              )}
            </StatusDot>
          </li>
        ))}
      </ul>
    </Section>
  );
}

export function Passed({ things, named }: { things: readonly Thing[]; named: boolean }) {
  if (things.length === 0) return null;
  return (
    <Disclosure title="Tests that say yes" count={things.length} lazy>
      <Things things={things} named={named} />
    </Disclosure>
  );
}

function Things({ things, named }: { things: readonly Thing[]; named: boolean }) {
  return (
    <ul className="int-issues">
      {things.map((thing) => (
        <ThingRow key={thing.key} thing={thing} named={named} />
      ))}
    </ul>
  );
}

function ThingRow({ thing, named }: { thing: Thing; named: boolean }) {
  const { label, tone } = answerWords(thing.answer);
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
