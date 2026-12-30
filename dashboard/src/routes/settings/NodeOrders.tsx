/**
 * Telling a node to restart, to drain or to stop (`POST /fleet/restart/{node}`, `POST
 * /fleet/drain/{node}`, `POST /fleet/stop/{node}`), or to start its engine, which is
 * down (`POST /fleet/start/{node}`), and how far each node that takes no work has got.
 *
 * THE ENGINE JUDGES AN ORDER, never this screen: whether another node is away, or the
 * broker needs this one, is asked as the order is given. Where forcing gets past what it
 * refused, the refusal says so (`actions`), and only then is forcing offered, beside the
 * reason.
 *
 * AN ANSWER IS THE FIRST STEP, not the last: the node answers what it is doing as soon
 * as it has judged the order, and `GET /fleet`'s `away` says the rest, from whichever
 * node serves the page.
 */

import { useState } from "react";
import {
  Button,
  Callout,
  Card,
  FormField,
  Select,
  TableDateCell,
  TableKeyCell,
  useToast,
  type ConsequenceItem,
} from "@crewlethq/ui";

import { DataGrid } from "~/app/frame/DataGrid.tsx";
import { href } from "~/app/router.tsx";
import { ConfirmModal } from "~/components/Modal.tsx";
import { Refused } from "~/components/Refused.tsx";
import { NODE_MODES, NODE_OPS, NODE_ORDER_TIMEOUT_MS, type AwayNode } from "~/contract/fleet.ts";
import { ago } from "~/lib/ago.ts";
import { authorLabel, calledAuthor } from "~/lib/attribution.ts";
import { relTime } from "~/lib/format.ts";
import {
  awaySentence,
  awayWarning,
  awayWord,
  drainEnded,
  engineFailure,
  isStopped,
  notNow,
  startsNow,
  type NodeOp,
  type WorkingNodeOp,
} from "~/lib/nodeAway.ts";
import { removalOf, staysDown } from "~/lib/nodeRemoval.ts";
import { engineWords, refusalText } from "~/lib/refusal.ts";
import { pathSegment, rest, RestError } from "~/protocol/index.ts";
import type { FleetAnswer, FleetNode } from "~/protocol/index.ts";
import { Problems } from "~/ui/Problems.tsx";
import { AwayTag } from "./AwayTag.tsx";

const VERB: Record<NodeOp, string> = {
  restart: "Restart",
  drain: "Drain",
  stop: "Stop",
  start: "Start",
};

/** The orders a node that works is offered. */
const WORKING_OPS: WorkingNodeOp[] = NODE_OPS.filter((op) => op !== "start");

/** What the next start can run as, in the words of the guide's own table. */
const MODE_WORDS: Record<(typeof NODE_MODES)[number], { label: string; description: string }> = {
  normal: { label: "Normal", description: "Out of a mode its command line names." },
  maintenance: {
    label: "Maintenance",
    description: "Runs no agent and writes nothing, for moving the company’s files.",
  },
};

/** The mode of an order that names none. */
const UNNAMED = "";

/** What there is to choose from, by what a node comes back in where the order names none. */
const modes = (unnamed: string) => [
  { value: UNNAMED, label: unnamed },
  ...NODE_MODES.map((mode) => ({ value: mode, ...MODE_WORDS[mode] })),
];

const MODES = modes("As usual");

/** Until an engine runs, each start is asked for the mode that the one before it was. */
const MODES_AGAIN = modes("Same as the last try");

/** What a restart can cost where the fleet can't spare the node (`engine.BrokerNeedsNode`). */
export const UNSPARED =
  "The broker may stop writing until enough of its members are back, and messages that only this node’s copy holds may be lost for good.";

/** And where the node wouldn't start again (`engine.WouldNotStart`). */
const NOT_BACK =
  "It stays down until somebody puts right, on its machine, what keeps it from starting.";

/** What a stop can cost beside that, where no other node does what this one does (`engine.RolesNeedNode`). */
const UNDONE = "What only this node does isn’t done until it’s started.";

/** What the last order came back with, where the node didn't take it. */
export interface Refused {
  /** The engine's own code for it, "" where it isn't the engine's answer. */
  code: string;
  words: string;
  hint: string;
  /** Forcing gets past it, by the engine's own word. */
  forceable: boolean;
  /** Which loss a node's removal goes past it with, by the engine's word too; "" where none does. */
  unless: string;
}

/** What to do about an order to a node that no answer came to. */
const MAYBE_TAKEN = "The node may be doing it: look at the list of nodes before asking again.";

/** Why what was asked for isn't done. `lost` is what to do where no answer came to it. */
export function refusedBy(err: unknown, lost = MAYBE_TAKEN): Refused {
  if (!(err instanceof RestError) || err.fault) {
    return { code: "", words: refusalText(err), hint: "", forceable: false, unless: "" };
  }
  // NOT THE ENGINE'S ANSWER, or none at all: what was asked for may have reached the engine.
  if (err.unanswered) {
    return { code: "", words: refusalText(err), hint: lost, forceable: false, unless: "" };
  }
  const { actions, unless } = err.body;
  return {
    code: err.code,
    words: engineWords(err),
    hint: err.hint,
    forceable: Array.isArray(actions) && actions.includes("force"),
    unless: typeof unless === "string" ? unless : "",
  };
}

/** Why an order wasn't taken, and what to do about it. */
export function OrderRefusal({ refused }: { refused: Refused }) {
  return (
    <Refused variant={refused.forceable || refused.unless ? "warning" : "danger"}>
      <span className="col" style={{ gap: 6 }}>
        <Problems detail={refused.words} />
        {refused.hint && <span className="t-caption">{refused.hint}</span>}
      </span>
    </Refused>
  );
}

/** What giving the order all the same can cost, by what refused it. */
function costOf(op: NodeOp, refused: Refused): string {
  if (op === "stop") return `${UNDONE} ${UNSPARED}`;
  if (op !== "restart") return "Fewer nodes are left to do the work.";
  return refused.code === "node_would_not_start" ? NOT_BACK : UNSPARED;
}

/** How an order is to be followed, beside what it is. */
interface How {
  mode: string;
  now: boolean;
  force: boolean;
}

/** Gives the order, and answers what the node says of itself. */
async function tell(op: NodeOp, node: string, how: How): Promise<AwayNode> {
  const options = {
    body: {},
    query: {
      confirm: node,
      mode: how.mode || undefined,
      now: how.now ? "true" : undefined,
      force: how.force ? "true" : undefined,
    },
    timeoutMs: NODE_ORDER_TIMEOUT_MS,
  };
  // EACH ROUTE WRITTEN OUT, so the dev proxy's gate reads its path.
  const ask = {
    restart: () => rest.request("POST", `/fleet/restart/${pathSegment(node)}`, options),
    drain: () => rest.request("POST", `/fleet/drain/${pathSegment(node)}`, options),
    stop: () => rest.request("POST", `/fleet/stop/${pathSegment(node)}`, options),
    start: () => rest.request("POST", `/fleet/start/${pathSegment(node)}`, options),
  };
  return (await ask[op]()).body as AwayNode;
}

/** What an order's dialog reads of the node it is given to. */
type Told = Pick<FleetNode, "id" | "roles" | "in_flight">;

/** What a node does once its work is over, by what it is told. */
const THEN: Record<WorkingNodeOp, string> = {
  restart: "it goes down and starts again.",
  drain: "it stays up and takes no work until it’s restarted.",
  stop: "it goes down, and stays down until somebody starts it.",
};

const sentence = (words: string) => words.charAt(0).toUpperCase() + words.slice(1);

/** Whether another node of those that `answer` says take work has `role`. */
function othersHave(role: string, node: string, answer: FleetAnswer): boolean {
  const away = new Set(answer.away.map((a) => a.node));
  return answer.nodes.some((n) => n.id !== node && n.roles.includes(role) && !away.has(n.id));
}

/** What following the order means for the company, for the node it is given to. */
export function orderWords(op: NodeOp, node: Told, answer: FleetAnswer): string {
  if (op === "start") return "Its engine is started now.";
  const own = answer.away.find((a) => a.node === node.id);
  if (own && startsNow(own)) return "It’s tried no more, and stays down until somebody starts it.";
  // IT HAS NO SEAT TO HAND OVER: it runs none, or a drain took them already.
  if (!node.roles.includes("seats") || (own && drainEnded(own))) return sentence(THEN[op]);
  // A STOP WAITS FOR THE BOXES TOO: what runs in one goes on through a restart and a drain, and
  // nobody would be there to collect it from a node that stays down.
  const work = op === "stop" ? "its turns and what agents run in boxes there" : "the turns it runs";
  const first = othersHave("seats", node.id, answer)
    ? `It finishes ${work}, and hands its seats to the other nodes.`
    : `It finishes ${work}. No other node can take its seats, so no agent works until it’s back.`;
  return op === "drain" ? `${first} ${sentence(THEN.drain)}` : `${first} Then ${THEN[op]}`;
}

/** The node took an order, and `says` is what it says of itself: nothing where it did it already. */
type OnTold = (says?: AwayNode) => void;

/**
 * Restart, Drain and Stop, for a node that is live, each opening its dialog. NOTHING FOR ONE THAT
 * GOES DOWN TO BE REMOVED: the engine has it stopped, and starts it for nobody.
 */
export function NodeOrders({
  node,
  answer,
  onTold,
}: {
  node: FleetNode;
  answer: FleetAnswer;
  onTold: OnTold;
}) {
  const [asking, setAsking] = useState<WorkingNodeOp | null>(null);
  const away = answer.away.find((a) => a.node === node.id);
  if (!asking && staysDown(removalOf(answer, node.id))) return null;
  return (
    <>
      {WORKING_OPS.map((op) => {
        const held = notNow(op, away) || undefined;
        return (
          <Button
            key={op}
            variant="secondary"
            size="small"
            disabledReason={held}
            title={held}
            onClick={() => setAsking(op)}
          >
            {VERB[op]}
          </Button>
        );
      })}
      {asking && (
        <NodeOrderDialog
          op={asking}
          node={node}
          answer={answer}
          onTold={onTold}
          onClose={() => setAsking(null)}
        />
      )}
    </>
  );
}

/**
 * What a node whose engine is down can be told: to start it, which is all that has one that
 * somebody stopped back, and for one that can't run saves the wait for the next try; and to
 * try that one no more. NOTHING WHERE WHAT RUNS THE NODE starts the next one, or where
 * nothing answers for the node any longer: there is nobody to tell. Nor for one that somebody
 * removed, which nobody can start.
 */
export function DownNodeOrders({
  away,
  answer,
  onTold,
}: {
  away: AwayNode;
  answer: FleetAnswer;
  onTold: OnTold;
}) {
  const [asking, setAsking] = useState<"start" | "stop" | null>(null);
  if (!asking && (!startsNow(away) || staysDown(removalOf(answer, away.node)))) return null;
  const stopped = isStopped(away);
  return (
    <>
      <Button variant="secondary" size="small" onClick={() => setAsking("start")}>
        {stopped ? VERB.start : "Start now"}
      </Button>
      {!stopped && (
        <Button variant="secondary" size="small" onClick={() => setAsking("stop")}>
          {VERB.stop}
        </Button>
      )}
      {asking && (
        <NodeOrderDialog
          op={asking}
          // IT IS DOWN: it runs nothing, and holds nothing to hand over.
          node={{ id: away.node, roles: [], in_flight: 0 }}
          answer={answer}
          onTold={onTold}
          onClose={() => setAsking(null)}
        />
      )}
    </>
  );
}

/**
 * One order, asked before it is given. A node that follows it already is asked again by
 * the same dialog, which is how it is told not to wait any longer.
 */
export function NodeOrderDialog({
  op,
  node,
  answer,
  onTold,
  onClose,
}: {
  op: NodeOp;
  node: Told;
  answer: FleetAnswer;
  onTold: OnTold;
  onClose: () => void;
}) {
  const verb = VERB[op];
  const toast = useToast();
  const [how, setHow] = useState<How>({ mode: UNNAMED, now: false, force: false });
  const [busy, setBusy] = useState(false);
  const [refused, setRefused] = useState<Refused | null>(null);
  // One whose engine can't run is on its way back, as one that restarts is.
  const reason = op === "start" ? "restart" : op;
  const own = answer.away.find((a) => a.node === node.id);
  const following = own?.reason === reason ? own : undefined;
  const down = own !== undefined && startsNow(own);

  async function give() {
    setBusy(true);
    try {
      const says = await tell(op, node.id, how);
      toast.show({
        variant: "success",
        title: `${node.id} is ${op === "start" ? "starting" : awayWord(says)}`,
        message: [awaySentence(says), awayWarning(says)].filter(Boolean).join(" "),
      });
      onTold(says);
      onClose();
    } catch (err) {
      const why = refusedBy(err);
      if (why.code === "node_running" && how.mode === UNNAMED) {
        // ALL THAT WAS ASKED FOR, of a node this screen is behind.
        toast.show({ variant: "success", title: `${node.id} runs already` });
        onTold();
        onClose();
        return;
      }
      setRefused(why);
      setHow((was) => ({ ...was, force: false }));
    } finally {
      setBusy(false);
    }
  }

  const items: ConsequenceItem[] = [];
  if (op !== "drain" && node.id === answer.this_node) {
    items.push({
      kind: "fact",
      key: "here",
      tone: "info",
      text:
        op === "restart"
          ? "It serves this page, which comes back with it."
          : othersHave("ingress", node.id, answer)
            ? "It serves this page. Start it again from another node."
            : "It serves this page, and no other node can. To start it again, open this address with one of the node’s own admin tokens, or start its service.",
    });
  }
  if (op === "start" && own?.warning) {
    items.push({
      kind: "fact",
      key: "warning",
      tone: "warning",
      text: awayWarning(own),
    });
  }
  if (op === "stop" && !down && node.roles.includes("seats")) {
    items.push({
      kind: "fact",
      key: "boxes",
      tone: "info",
      text: "What agents keep in boxes there, such as uncommitted changes, can’t be reached while it’s stopped.",
    });
  }
  // WHAT THERE IS TO WAIT FOR: its work, where the node says it has any or doesn't say,
  // and for one that waits to go down, what it told of.
  if (following?.state === "waiting") {
    items.push({
      kind: "choice",
      key: "now",
      label: "Go down without waiting",
      // WHICHEVER IT WAITS FOR: the sentence above this says which, in the node's own words.
      description:
        op === "stop"
          ? `What agents still run in boxes there ends, and runs again on another node. ${UNDONE} ${UNSPARED}`
          : `${UNSPARED} If it wouldn’t start again, it stays down.`,
      tone: "danger",
      checked: how.now,
      onCheckedChange: (now) => setHow({ ...how, now }),
      disabled: busy,
    });
  } else if (op === "stop" ? !down : node.in_flight !== 0) {
    // WHAT RUNS IN ITS BOXES ISN'T COUNTED among what it has in flight, so a stop asks always.
    const its = op === "stop" ? "work" : "turns";
    items.push({
      kind: "choice",
      key: "now",
      label: `Don’t wait for its ${its}`,
      description: `${op === "stop" ? "Its turns and what agents run in boxes there" : "They"} end where they are, and run again on whichever node takes each seat. What was done outside Crewlet may be done twice.`,
      checked: how.now,
      onCheckedChange: (now) => setHow({ ...how, now }),
      disabled: busy,
    });
  }
  if (refused?.forceable) {
    items.push({
      kind: "choice",
      key: "force",
      label: `${verb} it all the same`,
      description: costOf(op, refused),
      tone: "danger",
      checked: how.force,
      onCheckedChange: (force) => setHow({ ...how, force }),
      disabled: busy,
    });
  }

  return (
    <ConfirmModal
      open
      title={following && op === "start" ? `Start ${node.id} now?` : `${verb} ${node.id}?`}
      message={following ? awaySentence(following) : orderWords(op, node, answer)}
      moveTo={
        op === "restart" || op === "start" ? (
          <FormField label="Start it">
            {(field) => (
              <Select
                id={field.id}
                value={how.mode}
                options={following && op === "start" ? MODES_AGAIN : MODES}
                onChange={(mode) => setHow({ ...how, mode: String(mode) })}
                disabled={busy}
              />
            )}
          </FormField>
        ) : undefined
      }
      consequences={items}
      confirmLabel={verb}
      confirmVariant={how.force ? "danger" : "primary"}
      submitting={busy}
      busyReason="Waiting for the node to answer."
      onConfirm={give}
      onClose={onClose}
      outcome={refused && <OrderRefusal refused={refused} />}
    />
  );
}

/** Who the engine says sent a node away where the node did so itself: it takes changed settings back. */
const ITSELF = "engine";

/** Who sent a node away and when, or that its engine failed, or what runs it stopped or started it. */
function askedBy(a: AwayNode, now: number): string {
  const when = relTime(a.since, now);
  if (a.by === ITSELF && a.by_kind === "system") return `By itself, ${when}.`;
  if (a.by) {
    const who = authorLabel(a.by, a.operator_id, calledAuthor(a.by));
    return `${isStopped(a) ? "Stopped" : "Asked"} by ${who}, ${when}.`;
  }
  return a.failed
    ? `Its engine first failed ${ago(a.failed.since, now)}.`
    : `By what runs it, ${when}.`;
}

/** How far a node has got, and what its engine ended on where that is why it isn't back. */
function HowFar({ away }: { away: AwayNode }) {
  const failed = engineFailure(away);
  return (
    <span className="col" style={{ gap: 4 }}>
      <span>{awaySentence(away)}</span>
      {failed && <span className="t-caption">{failed.error}</span>}
      {away.warning && <span className="t-caption">{awayWarning(away)}</span>}
    </span>
  );
}

/** On a node's own page: how far it has got, and who sent it. */
export function AwayNote({ away, now }: { away: AwayNode; now: number }) {
  const wrong = engineFailure(away) !== undefined || (away.overdue && !isStopped(away));
  return (
    <Callout variant={wrong ? "warning" : "neutral"} role="status">
      <span className="col" style={{ gap: 6 }}>
        <HowFar away={away} />
        <span className="t-caption">{askedBy(away, now)}</span>
      </span>
    </Callout>
  );
}

/**
 * The nodes that take no work, in the order they were told, or nothing where every node
 * works. ITS OWN LIST, because one that is down holds no lease and is in no other.
 */
export function AwayNodes({ away, now }: { away: AwayNode[]; now: number }) {
  if (away.length === 0) return null;
  return (
    <Card padding="none">
      <Card.Header count={away.length}>
        <Card.Title>Taking no work</Card.Title>
      </Card.Header>
      <DataGrid<AwayNode>
        name="away-nodes"
        rows={away}
        rowKey={(a) => a.node}
        defaultSort="since"
        columns={[
          {
            key: "node",
            header: "Node",
            width: "max-content",
            sortValue: (a) => a.node,
            cell: (a) => <TableKeyCell value={a.node} href={href(["settings", "nodes", a.node])} />,
          },
          {
            key: "doing",
            header: "Doing",
            shrink: true,
            sortValue: (a) => awayWord(a),
            cell: (a) => <AwayTag away={a} />,
          },
          {
            key: "far",
            header: "How far",
            overflow: "wrap",
            cell: (a) => <HowFar away={a} />,
          },
          {
            key: "since",
            header: "Since",
            align: "right",
            shrink: true,
            sortValue: (a) => Date.parse(a.since),
            cell: (a) => <TableDateCell value={a.since} now={now} />,
          },
        ]}
      />
    </Card>
  );
}
