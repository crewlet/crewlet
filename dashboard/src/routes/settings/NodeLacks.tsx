/**
 * What a node's machine is without that agents need, and what keeps an agent from every node
 * (`GET /fleet`'s `lacks` and `unplaceable`).
 *
 * A NODE WITHOUT SOMETHING ISN'T BROKEN: agents that need it run on the nodes that have it. What a
 * person gets here is what to put where, so that an agent that runs nowhere runs again.
 */

import { Card, InlineCode, NoticeList, type NoticeEntry } from "@crewlethq/ui";
import { Fragment, type ReactNode } from "react";
import { href } from "~/app/router.tsx";
import type { RunnerCellName } from "~/contract/models.ts";
import { asSentence, openSentence, plural } from "~/lib/format.ts";
import { useSeatBadgeOf } from "~/lib/seats.ts";
import { useQuery } from "~/lib/useQuery.ts";
import type { FleetNode, FleetPlacement, MachineThing, UnplaceableSeat } from "~/protocol/index.ts";
import type { RunnersAnswer } from "~/protocol/models.ts";
import { either } from "./models/words.ts";

/** That a machine is without a thing: the words before its name, those after it, and how the place follows. */
interface Said {
  before: string;
  after?: string;
  at?: "on" | "from";
}

/** Of a cell, which its words name. */
const CELLS: Record<RunnerCellName, Said> = {
  direct: { before: "no run starts beside the engine" },
  container: { before: "no container starts" },
  kubernetes: { before: "no pod starts", at: "from" },
};

/** Of everything else, by its kind. */
const THINGS: Partial<Record<string, Said>> = {
  program: { before: "the engine doesn’t find" },
  "box-program": { before: "a run doesn’t find" },
  "sign-in": { before: "nothing signs", after: "in" },
};

/** Of a kind that only a newer node knows. */
const UNKNOWN: Said = { before: "there is no" };

/** Up to this many nodes are named for one thing; more are counted, as the alarm's line does. */
const NAMED_NODES = 3;

/**
 * That a machine is without `thing`: "no container starts on" and the nodes given, or "here". `first` opens
 * a sentence with it.
 */
function Lacking({ thing, on, first }: { thing: MachineThing; on?: ReactNode; first?: boolean }) {
  const cell = thing.kind === "cell" ? CELLS[thing.name as RunnerCellName] : undefined;
  const { before, after, at = "on" } = cell ?? THINGS[thing.kind] ?? UNKNOWN;
  return (
    <>
      {first ? openSentence(before) : before}
      {!cell && (
        <>
          {" "}
          <InlineCode>{thing.name}</InlineCode>
        </>
      )}
      {after && ` ${after}`}
      {on ? (
        <>
          {" "}
          {at} {on}
        </>
      ) : at === "on" ? (
        " here"
      ) : (
        ` ${at} here`
      )}
    </>
  );
}

const key = (t: MachineThing) => `${t.kind}:${t.name}`;

/** Those of `ids` that are named, and the words for how many more there are, if any. */
function namedOf(ids: readonly string[]): { named: readonly string[]; more: string } {
  const named = ids.length > NAMED_NODES + 1 ? ids.slice(0, NAMED_NODES) : ids;
  const more = ids.length - named.length;
  return { named, more: more > 0 ? plural(more, "more", "more") : "" };
}

/** The nodes by name, each its own page. */
function Nodes({ ids }: { ids: readonly string[] }) {
  const { named, more } = namedOf(ids);
  return named.map((id, i) => {
    const last = i === named.length - 1;
    return (
      <Fragment key={id}>
        {i > 0 && (last && !more ? " and " : ", ")}
        <a className="t-link" href={href(["settings", "nodes", id])}>
          {id}
        </a>
        {last && more && ` and ${more}`}
      </Fragment>
    );
  });
}

/** What keeps an agent from the nodes it may run on, each thing once with those without it. */
function KeptFrom({ missing }: { missing: NonNullable<UnplaceableSeat["missing"]> }) {
  const by = new Map<string, { thing: MachineThing; on: string[] }>();
  for (const { node, lacks } of missing)
    for (const thing of lacks) {
      const seen = by.get(key(thing)) ?? { thing, on: [] };
      seen.on.push(node);
      by.set(key(thing), seen);
    }
  return [...by.entries()].map(([id, { thing, on }], i) => (
    <Fragment key={id}>
      {i > 0 && "; "}
      <Lacking thing={thing} on={<Nodes ids={on} />} />
    </Fragment>
  ));
}

/** Those that no live node can run: not one that waits for a node to take agents again, which passes by itself. */
export const strandedOf = (seats: readonly UnplaceableSeat[] = []) =>
  seats.filter((s) => !s.closed);

/** That it waits for a node, or that it can't be placed. */
function standing({ waits_for: last, closed = [] }: UnplaceableSeat): string {
  const { named, more } = namedOf(last ? [last] : closed);
  return named.length > 0
    ? `Waits for ${either(more ? [...named, more] : named)}`
    : "Can’t be placed";
}

/**
 * The agents that no live node takes, as notices: what each waits for, or why it can't be placed. THOSE WITH
 * ONE REASON ARE ONE NOTICE, since one thing put on one node has them all run.
 */
export function unplaceableNotices(seats: readonly UnplaceableSeat[]): NoticeEntry[] {
  const why = ({ placement, missing, waits_for, closed }: UnplaceableSeat) =>
    JSON.stringify(missing?.length || closed ? [missing, waits_for, closed] : [placement]);
  return seats.map((seat) => ({
    kind: `unplaceable ${why(seat)}`,
    subject: seat.handle,
    title: standing(seat),
    detail: <WhyNowhere seat={seat} />,
    action: seats.every((other) => other === seat || why(other) !== why(seat)) ? (
      <a className="t-link" href={href(["company", "org", "seats", seat.handle])}>
        Open the seat
      </a>
    ) : null,
  }));
}

/** The reason in a sentence, of one agent or several. */
function WhyNowhere({ seat }: { seat: UnplaceableSeat }) {
  const { placement, missing = [], waits_for: last, closed = [] } = seat;
  if (closed.length > 0)
    return (
      <>
        <Nodes ids={closed} /> could do the work, but {closed.length === 1 ? "takes" : "take"} no
        agents right now
        {missing.length > 0 && (
          <>
            ; <KeptFrom missing={missing} />
          </>
        )}
        .
      </>
    );
  if (last)
    return (
      <>
        That’s where the work was last done, and no node that’s up is signed in for it:{" "}
        <KeptFrom missing={missing} />.
      </>
    );
  return (
    <>Because {missing.length > 0 ? <KeptFrom missing={missing} /> : placementWords(placement)}.</>
  );
}

/**
 * That no node that runs seats is where a placement says: named as it pins, with the labels it needs, or
 * both.
 */
function placementWords(placement: FleetPlacement | undefined): ReactNode {
  const node = placement?.node;
  const labels = Object.entries(placement?.labels ?? {}).sort(([a], [b]) => a.localeCompare(b));
  if (!node && labels.length === 0) return "no live node runs seats";
  const pairs = labels.map(([k, v]) => `${k}=${v}`);
  return (
    <>
      no live node that runs seats
      {node && (
        <>
          {" "}
          is named <InlineCode>{node}</InlineCode>
        </>
      )}
      {node && pairs.length > 0 && " and"}
      {pairs.length > 0 && (
        <>
          {" "}
          carries {pairs.length === 1 ? "the label" : "the labels"}{" "}
          {pairs.map((pair, i) => (
            <Fragment key={pair}>
              {i > 0 && (i === pairs.length - 1 ? " and " : ", ")}
              <InlineCode>{pair}</InlineCode>
            </Fragment>
          ))}
        </>
      )}
    </>
  );
}

/** What puts a thing there: of a cell the node's own word on it, where it gave one. */
function mend(thing: MachineThing, cell: string): ReactNode {
  switch (thing.kind) {
    case "cell":
      return cell || null;
    case "program":
      return "Install it for the user that the engine runs as, in a directory on the engine’s PATH.";
    case "box-program":
      return "Install it for the user that the engine runs as.";
    case "sign-in": // By a login, a key or a cloud's own, which its page knows.
      return (
        <>
          Sign it in from{" "}
          <a className="t-link" href={href(["settings", "models", thing.name])}>
            its page
          </a>
          , which says how.
        </>
      );
  }
  return null;
}

/** What `node` last found of a cell that nothing starts in; "" where it hasn't said. */
function cellWords(answer: RunnersAnswer | null, node: string, name: string): string {
  const cell = answer?.nodes.find((n) => n.id === node)?.[name as RunnerCellName];
  if (!cell || cell.state === "ready") return "";
  return [cell.detail, cell.fix ?? ""].map(asSentence).filter(Boolean).join(" ");
}

/** What `node` is without that agents need, with who they are and what to do; nothing where it has it all. */
export function NodeLacksCard({ node }: { node: FleetNode }) {
  const lacks = node.lacks ?? [];
  const runners = useQuery("llm_runners", undefined, {
    enabled: lacks.some((t) => t.kind === "cell"),
  });
  const badge = useSeatBadgeOf();
  if (lacks.length === 0) return null;
  return (
    <Card>
      <Card.Header subtitle="agents that need it run on the nodes that have it">
        <Card.Title>Missing here</Card.Title>
      </Card.Header>
      <Card.Body padding="md">
        <NoticeList
          notices={lacks.map((thing) => ({
            key: key(thing),
            title: <Lacking thing={thing} first />,
            lines: [
              {
                subject: "Needed by",
                items: thing.seats.map((handle) => (
                  <a
                    key={handle}
                    className="t-link"
                    href={href(["company", "org", "seats", handle])}
                  >
                    {badge(handle).name}
                  </a>
                )),
              },
            ],
            detail: mend(thing, cellWords(runners.data, node.id, thing.name)),
          }))}
        />
      </Card.Body>
    </Card>
  );
}
