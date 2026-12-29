/**
 * Removing a node from the fleet for good (`POST /fleet/remove/{node}`), having one back
 * (`POST /fleet/readmit/{node}`), and how far each of either is.
 *
 * THE ENGINE SAYS WHAT IT COMES TO, asked first for a check (`dry_run`), which it judges as it
 * would the removal. Where the others can't do without the node it says why, and which loss gets
 * past that where one does (`unless`): THAT ONE ALONE IS OFFERED, so nobody gives up what they
 * weren't told of.
 *
 * ONE REMOVAL AT A TIME IS SEEN TO, by whichever node the fleet has for that, so an answer is the
 * first step: `GET /fleet`'s `removals` says the rest.
 */

import { useState } from "react";
import {
  Button,
  Callout,
  Card,
  Skeleton,
  TableDateCell,
  TableKeyCell,
  Tag,
  useToast,
  type ConsequenceItem,
} from "@crewlethq/ui";

import { DataGrid } from "~/app/frame/DataGrid.tsx";
import { href } from "~/app/router.tsx";
import { ConfirmModal } from "~/components/Modal.tsx";
import {
  NODE_REMOVAL_TIMEOUT_MS,
  REMOVAL_LOSSES,
  type NodeRemoval,
  type NodeRemovalSaid,
} from "~/contract/fleet.ts";
import { authorLabel, calledAuthor } from "~/lib/attribution.ts";
import { relTime } from "~/lib/format.ts";
import { awaySentence, startsNow, underWay } from "~/lib/nodeAway.ts";
import {
  comesBack,
  comesTo,
  isGoing,
  isRemoved,
  removalOf,
  removalSentence,
  removalWord,
} from "~/lib/nodeRemoval.ts";
import { pathSegment, rest } from "~/protocol/index.ts";
import type { FleetAnswer } from "~/protocol/index.ts";
import { OrderRefusal, refusedBy, type Refused } from "./NodeOrders.tsx";
import { useCheckedChange } from "./settingsChange.ts";

/** What to do where no answer came to either request. */
const LOST = "The fleet may see to it all the same: look at the node before asking again.";

/** What both dialogs are about, and what they tell. */
interface Asked {
  node: string;
  answer: FleetAnswer;
  /** The fleet took it, and is worth reading again. */
  onTold: () => void;
  onClose: () => void;
}

type Loss = (typeof REMOVAL_LOSSES)[number];

/** What giving each of them up costs. */
const COSTS: Record<Loss, string> = {
  without_roles: "What only it does for the company isn’t done until another node does it.",
  without_copies: "What only it has is lost for good.",
};

/** The loss that the engine names, null where it names none or one that only a newer node knows. */
const lossOf = (named: string | undefined): Loss | null =>
  REMOVAL_LOSSES.find((loss) => loss === named) ?? null;

/** Asks for `node` to be removed, or for a check of that. */
async function remove(
  node: string,
  how: { now: boolean; without: Loss | null; check: boolean },
  signal?: AbortSignal,
): Promise<NodeRemovalSaid> {
  const answer = await rest.request("POST", `/fleet/remove/${pathSegment(node)}`, {
    body: {},
    query: {
      confirm: node,
      now: how.now ? "true" : undefined,
      without_roles: how.without === "without_roles" ? "true" : undefined,
      without_copies: how.without === "without_copies" ? "true" : undefined,
      dry_run: how.check ? "true" : undefined,
    },
    timeoutMs: NODE_REMOVAL_TIMEOUT_MS,
    signal,
  });
  return answer.body as NodeRemovalSaid;
}

/** Nothing that a check of a removal names moves on, as a setting does. */
const nothing = async () => {};

/**
 * The removal of `node`, looked at before it is asked for. One that is under way is asked for
 * again by the same dialog, which is how it is told to wait for less.
 */
export function RemoveNodeDialog({ node, answer, onTold, onClose }: Asked) {
  const toast = useToast();
  const [now, setNow] = useState(false);
  const [without, setWithout] = useState<Loss | null>(null);
  const { checked, checking, busy, err, tried, make, again } = useCheckedChange({
    tag: node,
    how: without ?? "",
    ask: (check, signal) => remove(node, { now, without, check }, signal),
    reread: nothing,
  });
  const live = answer.nodes.some((n) => n.id === node);
  const was = removalOf(answer, node);
  const going = was && isGoing(was) ? was : undefined;
  const why = err ? refusedBy(err, tried ? LOST : "") : null;

  async function give() {
    const said = await make();
    if (said === null) return;
    toast.show({
      variant: "success",
      title: `${node} is ${removalWord(said.removal)}`,
      message: removalSentence(said.removal),
    });
    onTold();
    onClose();
  }

  const items: ConsequenceItem[] = [];
  if (live && node === answer.this_node) {
    items.push({
      kind: "fact",
      key: "here",
      tone: "info",
      text: "It serves this page. Once it’s down, open the page from another node.",
    });
  }
  for (const text of checked?.warnings ?? []) {
    items.push({ kind: "fact", key: text, tone: "warning", text });
  }
  if (live && !going?.now) {
    items.push({
      kind: "choice",
      key: "now",
      label: "Don’t wait for its work",
      description:
        "Its turns and what agents run in boxes there end where they are, and run again on whichever node takes each seat. What was done outside Crewlet may be done twice.",
      checked: now,
      onCheckedChange: setNow,
      disabled: busy,
    });
  }
  // What stands in the way now comes first: a node that died since has another loss to give up.
  const loss = lossOf(why?.unless || (without ?? going?.unless));
  if (loss) {
    items.push({
      kind: "choice",
      key: loss,
      label: "Remove it all the same",
      description: COSTS[loss],
      tone: "danger",
      checked: without === loss,
      onCheckedChange: (on) => {
        again();
        setWithout(on ? loss : null);
      },
      disabled: busy,
    });
  }

  const more = now || (without && checked?.removal[without]);
  const state = checking
    ? {
        message: "The engine looks at what that comes to first.",
        held: "The engine is looking at what that comes to.",
      }
    : !checked
      ? { message: "Nothing is done yet.", held: "It can’t be removed like this." }
      : checked.again
        ? {
            message: `It’s being removed already. ${removalSentence(checked.removal)}`,
            held: more ? undefined : "Nothing would change.",
          }
        : { message: comesTo(checked, now) };
  return (
    <ConfirmModal
      open
      title={`Remove ${node}?`}
      message={state.message}
      consequences={items}
      confirmLabel="Remove"
      destructive
      confirmDisabled={state.held !== undefined}
      confirmDisabledReason={state.held}
      submitting={busy}
      onConfirm={give}
      onClose={onClose}
    >
      {checking && <Skeleton variant="text" rows={2} label="The engine is looking at it" />}
      {why && <OrderRefusal refused={why} />}
    </ConfirmModal>
  );
}

/** Having `node` back, asked before it is done. */
export function HaveBackDialog({ node, answer, onTold, onClose }: Asked) {
  const toast = useToast();
  const [busy, setBusy] = useState(false);
  const [refused, setRefused] = useState<Refused | null>(null);
  const away = answer.away.find((a) => a.node === node);
  let starts = " Once you have done this, start it on its machine.";
  if (away?.reason === "stop" && underWay(away)) starts = " It’s still going down, so it restarts.";
  else if (answer.nodes.some((n) => n.id === node)) starts = "";
  else if (away && startsNow(away)) starts = " Its engine is started for that.";

  async function give() {
    setBusy(true);
    try {
      const back = (
        await rest.request("POST", `/fleet/readmit/${pathSegment(node)}`, {
          body: {},
          query: { confirm: node },
          timeoutMs: NODE_REMOVAL_TIMEOUT_MS,
        })
      ).body as NodeRemoval;
      toast.show({
        variant: "success",
        title: `${node} is ${removalWord(back)}`,
        message: removalSentence(back),
      });
      onTold();
      onClose();
    } catch (err) {
      setRefused(refusedBy(err, LOST));
    } finally {
      setBusy(false);
    }
  }

  return (
    <ConfirmModal
      open
      title={`Have ${node} back?`}
      message={`It may run again, and counts again once it has caught up with the others.${starts}`}
      confirmLabel="Have it back"
      submitting={busy}
      onConfirm={give}
      onClose={onClose}
    >
      {refused && <OrderRefusal refused={refused} />}
    </ConfirmModal>
  );
}

/**
 * Removing the node, for one that is not out yet: ONE THAT IS ON ITS WAY may be told to wait for
 * less.
 */
export function RemoveNode({ node, answer, onTold }: Omit<Asked, "onClose">) {
  const [asking, setAsking] = useState(false);
  const removal = removalOf(answer, node);
  return (
    <>
      {!(removal && isRemoved(removal)) && (
        <Button variant="secondary" size="small" onClick={() => setAsking(true)}>
          Remove
        </Button>
      )}
      {asking && (
        <RemoveNodeDialog
          node={node}
          answer={answer}
          onTold={onTold}
          onClose={() => setAsking(false)}
        />
      )}
    </>
  );
}

/** The tag such a node wears: quiet once it is out. */
export function RemovalTag({ removal }: { removal: Pick<NodeRemoval, "step"> }) {
  return <Tag variant={isRemoved(removal) ? "neutral" : "warning"}>{removalWord(removal)}</Tag>;
}

/**
 * On a node's own page: how far it has come, who asked for it, and having it back. THAT STANDS HERE,
 * beside what it takes back, and not in the header, whose row of buttons is full on a phone.
 */
export function RemovalNote({
  removal,
  answer,
  now,
  onTold,
}: Pick<Asked, "answer" | "onTold"> & { removal: NodeRemoval; now: number }) {
  const [asking, setAsking] = useState(false);
  const who = authorLabel(removal.by, removal.operator_id, calledAuthor(removal.by));
  return (
    <>
      <Callout
        variant={removal.waits ? "warning" : "neutral"}
        role="status"
        action={
          !comesBack(removal) && (
            <Button variant="secondary" size="small" onClick={() => setAsking(true)}>
              Have it back
            </Button>
          )
        }
      >
        <span className="col" style={{ gap: 6 }}>
          <span>{removalSentence(removal)}</span>
          <span className="t-caption">
            Asked for by {who}, {relTime(removal.at, now)}.
          </span>
        </span>
      </Callout>
      {asking && (
        <HaveBackDialog
          node={removal.node}
          answer={answer}
          onTold={onTold}
          onClose={() => setAsking(false)}
        />
      )}
    </>
  );
}

/**
 * The nodes that somebody removed, the latest first, or nothing where nobody did. EACH IS IN NO
 * OTHER LIST but that of the nodes that run, so what one that comes back does is said here too.
 */
export function RemovedNodes({ answer, now }: { answer: FleetAnswer; now: number }) {
  const { removals } = answer;
  if (removals.length === 0) return null;
  return (
    <Card padding="none">
      <Card.Header count={removals.length}>
        <Card.Title>Removed</Card.Title>
      </Card.Header>
      <DataGrid<NodeRemoval>
        name="removed-nodes"
        aria-label="Removed"
        rows={removals}
        rowKey={(r) => r.node}
        defaultSort="-at"
        columns={[
          {
            key: "node",
            header: "Node",
            width: "max-content",
            sortValue: (r) => r.node,
            cell: (r) => <TableKeyCell value={r.node} href={href(["settings", "nodes", r.node])} />,
          },
          {
            key: "doing",
            header: "Doing",
            shrink: true,
            sortValue: (r) => removalWord(r),
            cell: (r) => <RemovalTag removal={r} />,
          },
          {
            key: "far",
            header: "How far",
            overflow: "wrap",
            cell: (r) => {
              const away = comesBack(r) && answer.away.find((a) => a.node === r.node);
              return (
                <span className="col" style={{ gap: 4 }}>
                  <span>{removalSentence(r)}</span>
                  {away && <span className="t-caption">{awaySentence(away)}</span>}
                </span>
              );
            },
          },
          {
            key: "at",
            header: "Asked for",
            align: "right",
            shrink: true,
            sortValue: (r) => Date.parse(r.at),
            cell: (r) => <TableDateCell value={r.at} now={now} />,
          },
        ]}
      />
    </Card>
  );
}
