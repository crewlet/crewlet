/**
 * The fleet broker's members: what every node advertises about its broker
 * beside what the broker's metadata group counts, and the way out for a member
 * that is gone for good.
 *
 * # Two records, and the disagreement that matters
 *
 * Every node advertises its broker kind on its presence lease — derived from
 * its own `stream` block, never from its roles — and the metadata group, the
 * raft group that places every stream and consumer, counts its voters for
 * itself. A member gone for good is where they part: its presence lapses with
 * its process, and the group goes on counting it in every election and every
 * create until it is removed. The engine names each disagreement
 * (`engine.BrokerFindingKinds`), and this panel says each in words — a dead
 * member with the gesture that removes it.
 *
 * # Read through a member, matched by peer id
 *
 * Only a member holds the group, so the node answering may have asked another
 * member for it; `group_from` names whose view this is. A group no member could
 * report is said to be unread, never drawn as an empty one — an empty table of
 * voters would read as a broker with no quorum at all.
 *
 * The group counts each voter by its raft PEER ID, and a voter's name is only
 * what the answering member has heard — a member that restarted after another
 * died never hears its name. So a voter is matched to its node by the peer id
 * each node row carries, and one nobody can name is a row of its own, by that
 * id.
 *
 * # A member goes with its node
 *
 * A dead member is a node that is gone for good, and removing that from the
 * fleet takes it out of the group too, so its button asks for that
 * (`RemoveNodeDialog`). Two are taken out of the group by themselves, by their
 * peer id: a voter that nobody can name, and one whose node lives on as a leaf
 * or a client, which votes no more. That is typed, because it counts in no
 * election from then on, which changes the quorum every node runs on.
 */

import { useState } from "react";
import { href } from "~/app/router.tsx";

import {
  Button,
  Callout,
  Card,
  type DataGridColumn,
  EmptyState,
  EmptyValue,
  InlineCode,
  Input,
  NoticeList,
  TableKeyCell,
  TableTagsCell,
  Tag,
  useToast,
} from "@crewlethq/ui";
import { Modal } from "~/components/Modal.tsx";
import { Refused } from "~/components/Refused.tsx";
import { NetworkGlyph } from "@crewlethq/icons/glyphs";
import { DataGrid } from "~/app/frame/DataGrid.tsx";

import { QueryState } from "~/components/common.tsx";
import { BROKER_REMOVE_TIMEOUT_MS, pathSegment, rest, RestError } from "~/protocol/index.ts";
import type {
  BrokerRemoved,
  FleetBrokerAnswer,
  LogRefusal,
  MetaGroup,
  MetaPeer,
  QueryRefusal,
} from "~/protocol/index.ts";
import { fmtDuration } from "~/lib/format.ts";
import { engineWords } from "~/lib/refusal.ts";
import { ROLE_LABELS } from "~/lib/listNouns.ts";
import { awayWord, isStopped } from "~/lib/nodeAway.ts";
import type { AwayNode } from "~/contract/fleet.ts";

/** One row of the panel: a live node, a voter no live node is, or both. */
export interface BrokerRow {
  /**
   * The node id — or empty for a voter no live node is and the answering
   * member cannot name.
   */
  node: string;
  /** The peer id the group counts it by (were it a voter). The row's key. */
  peer: string;
  /** What the node advertises, or undefined for a voter no live node is. */
  kind?: string;
  /** What that voter's node is doing, for one that comes back, or that somebody stopped. */
  away?: AwayNode;
  roles?: string[] | null;
  /** How the group counts it, or undefined for a node it does not. */
  voter?: MetaPeer;
}

/**
 * Every live node and every voter, once each, matched BY PEER ID and in id
 * order — so a voter no live node is still has a row (it is the member an
 * operator is looking for), and one whose name the answering member never
 * heard is still the live node it is where one is, or the one that is away.
 */
export function brokerRows(answer: FleetBrokerAnswer): BrokerRow[] {
  const rows = new Map<string, BrokerRow>();
  for (const n of answer.nodes ?? []) {
    rows.set(n.peer, { node: n.node, peer: n.peer, kind: n.kind, roles: n.roles });
  }
  for (const p of answer.group?.peers ?? []) {
    const row = rows.get(p.peer) ?? { node: p.name, peer: p.peer };
    row.voter = p;
    rows.set(p.peer, row);
  }
  for (const a of answer.away) {
    const row = rows.get(a.peer);
    // ONE THAT WAS TO BE BACK BY NOW is a voter like any other that nothing is. A stopped
    // one is what it is whether or not anything answers for it.
    if (!row || row.kind || (a.overdue && !isStopped(a))) continue;
    row.node = a.node;
    row.away = a;
  }
  return [...rows.values()].sort(
    (a, b) => a.node.localeCompare(b.node) || a.peer.localeCompare(b.peer),
  );
}

/** The metadata group's columns: drawn only where the fleet's broker has a group. */
const groupColumns: DataGridColumn<BrokerRow>[] = [
  {
    key: "voter",
    header: "Voter",
    sortValue: (r) => voterState(r.voter),
    cell: (r) => (
      <Tag
        variant={
          !r.voter
            ? "neutral"
            : r.voter.leader || r.voter.current || r.voter.self
              ? "success"
              : "warning"
        }
      >
        {voterState(r.voter)}
      </Tag>
    ),
  },
  {
    key: "peer",
    header: "Peer",
    shrink: true,
    sortValue: (r) => (r.voter ? r.peer : ""),
    // THE ID A REMOVAL OF A VOTER NOBODY CAN NAME GOES BY, and the
    // one the group counts every voter by.
    cell: (r) =>
      r.voter ? (
        <InlineCode>{r.peer}</InlineCode>
      ) : (
        // A MEMBER THAT VOTES IN NO GROUP HAS NO PEER ID, said as every
        // other empty value on the page is, never a blank cell.
        <EmptyValue label="Not a voter" />
      ),
  },
];

/** A voter by its peer id, and the node it was, empty where nobody can name that. */
interface Voter {
  node: string;
  peer: string;
}

/** A voter's node id where one is known, and its peer id where only that is. */
function voterLabel(node: string, peer?: string): string {
  return node || `peer ${peer ?? "?"}`;
}

/**
 * A node's broker kind as a tag — `unknown` marked, because it is the one
 * reading that is a guess. The fleet screen's Broker column draws the same tag.
 */
export function BrokerKindTag({ kind }: { kind: string }) {
  return <Tag variant={kind === "unknown" ? "warning" : "neutral"}>{kind}</Tag>;
}

/** How the group counts a node, in the words the command line uses. */
export function voterState(voter?: MetaPeer): string {
  if (!voter) return "not a voter";
  if (voter.leader) return "leader";
  if (voter.self || voter.current) return "current";
  if (voter.offline) {
    return voter.active !== null
      ? `offline, last heard ${fmtDuration(voter.active / 1e6)} ago`
      : "offline";
  }
  return "behind";
}

/** The group line: whose view, how many voters, and who leads — or that nobody does. */
export function groupSummary(group: MetaGroup, from?: string): string {
  const view = from ? `as ${from} reports it` : "as a member reports it";
  if (!group.leader) {
    return `Metadata group of ${group.cluster}: no leader. Electing one, or quorum lost.`;
  }
  return `Metadata group of ${group.cluster}, ${view}: ${group.peers.length} voters, led by ${group.leader}`;
}

/** What each finding kind is called on this screen. */
const FINDING_TITLE: Record<string, string> = {
  dead_member: "Dead member",
  not_in_group: "Not counted",
  unknown_kind: "Unknown broker",
};

export function BrokerMembership({
  answer,
  error,
  refusal = null,
  onRemove,
  onChanged,
}: {
  answer?: FleetBrokerAnswer;
  /** The last poll's failure, when there was one. */
  error?: string | null;
  /**
   * Why that poll was refused — `useQuery`'s own `refusal` — so a reader the
   * engine turned away is told which access would admit them (Admin)
   * rather than that the membership "could not be read".
   */
  refusal?: QueryRefusal | LogRefusal | null;
  /** Asks about the removal of a member's node. */
  onRemove: (node: string) => void;
  /** Called once a voter was taken out of the group, so the screen re-reads it. */
  onChanged?: () => void;
}) {
  /** The voter that is to leave the group by itself, once that is asked about. */
  const [removing, setRemoving] = useState<Voter | null>(null);
  if (!answer) {
    // NO READING EVER TAKEN: the failure is all there is to draw, said by
    // QueryState like every other read's, so an authority refusal names its
    // grants and a state-log one says that waiting will not clear it.
    return error ? (
      <Card>
        <Card.Header>
          <Card.Title>Broker members</Card.Title>
        </Card.Header>
        <QueryState error={error} refusal={refusal} loading={false} />
      </Card>
    ) : null;
  }
  if (answer.external) {
    return (
      <Card>
        <Card.Header>
          <Card.Title>Broker members</Card.Title>
        </Card.Header>
        <EmptyState
          size="compact"
          icon={<NetworkGlyph size="xl" />}
          title="An external NATS cluster"
          description="Its membership is managed outside Crewlet."
        />
      </Card>
    );
  }
  const rows = brokerRows(answer);
  const live = new Set((answer.nodes ?? []).map((n) => n.node));
  const goesAlone = (node: string) => node === "" || live.has(node);
  return (
    <Card padding="none">
      <Card.Header
        // THE COUNT IS THE TABLE'S ROWS: counting the group's voters said 0
        // over a table listing the one node that advertises a broker.
        count={rows.length}
        subtitle={
          answer.solo
            ? "One embedded broker, with no cluster"
            : answer.group
              ? groupSummary(answer.group, answer.group_from)
              : undefined
        }
      >
        <Card.Title>Broker members</Card.Title>
      </Card.Header>
      {((!answer.group && !answer.solo) || answer.findings.length > 0 || error) && (
        <Card.Body padding="md">
          <div className="col gap-2">
            {error && (
              <Callout variant="danger" role="alert">
                <span>Refresh failed ({error}). Showing the last good reading.</span>
              </Callout>
            )}
            {!answer.group && !answer.solo && (
              <Callout variant="warning" role="alert">
                <span>
                  Couldn’t read the metadata group: {answer.group_error}. Showing what nodes
                  advertise.
                </span>
              </Callout>
            )}
            {answer.findings.length > 0 && (
              <NoticeList
                notices={answer.findings.map((f) => ({
                  key: `${f.kind}:${f.node}:${f.peer ?? ""}`,
                  tone: f.kind === "dead_member" ? "warning" : "info",
                  subject: FINDING_TITLE[f.kind] ?? f.kind,
                  title: (
                    <>
                      <InlineCode close=":">{voterLabel(f.node, f.peer)}</InlineCode> {f.detail}.
                    </>
                  ),
                  action: f.kind === "dead_member" && (
                    <Button
                      variant="secondary"
                      size="small"
                      onClick={() =>
                        goesAlone(f.node)
                          ? setRemoving({ node: f.node, peer: f.peer ?? "" })
                          : onRemove(f.node)
                      }
                    >
                      {goesAlone(f.node) ? "Remove from the group" : "Remove the node"}
                    </Button>
                  ),
                }))}
              />
            )}
          </div>
        </Card.Body>
      )}
      <DataGrid<BrokerRow>
        name="broker-members"
        rows={rows}
        rowKey={(r) => r.peer}
        defaultSort="node"
        empty={{ title: "No node advertises a broker, and no voter was read" }}
        columns={[
          {
            key: "node",
            header: "Node",
            sortValue: (r) => r.node,
            cell: (r) =>
              !r.node ? (
                <span className="t-caption">name unknown</span>
              ) : live.has(r.node) ? (
                <TableKeyCell value={r.node} href={href(["settings", "nodes", r.node])} />
              ) : (
                <TableKeyCell value={r.node} />
              ),
          },
          {
            key: "kind",
            header: "Advertises",
            shrink: true,
            sortValue: (r) => r.kind ?? (r.away ? awayWord(r.away) : ""),
            cell: (r) =>
              r.kind ? (
                <BrokerKindTag kind={r.kind} />
              ) : r.away ? (
                <Tag>{awayWord(r.away)}</Tag>
              ) : (
                <span className="t-caption">no live node</span>
              ),
          },
          {
            key: "roles",
            header: "Roles",
            sortValue: (r) => (r.roles ?? []).join(","),
            cell: (r) => <TableTagsCell tags={r.roles} labels={ROLE_LABELS} />,
          },
          ...(answer.solo ? [] : groupColumns),
        ]}
      />
      {removing && (
        <BrokerRemoveDialog
          voter={removing}
          onDone={() => onChanged?.()}
          onClose={() => setRemoving(null)}
        />
      )}
    </Card>
  );
}

/** What the last request came back with. */
type Heard =
  | { kind: "removed"; answer: BrokerRemoved }
  | { kind: "refused"; detail: string; hint: string }
  | { kind: "unanswered"; why: string };

/** Sends one removal of a voter, and reads back what it did. */
async function remove(peer: string): Promise<Heard> {
  try {
    const answer = (
      await rest.request("POST", `/fleet/broker/remove-peer/${pathSegment(peer)}`, {
        body: {},
        query: { confirm: peer },
        timeoutMs: BROKER_REMOVE_TIMEOUT_MS,
      })
    ).body as BrokerRemoved | null;
    if (!answer) return { kind: "unanswered", why: "the node answered with no body" };
    return { kind: "removed", answer };
  } catch (err) {
    if (err instanceof RestError && err.unanswered) {
      return {
        kind: "unanswered",
        why:
          err.status === 0 || err.unread
            ? err.message
            : `a ${err.status} came back with no engine error code, so something in front of the node answered`,
      };
    }
    // THE ENGINE'S WORDS: its sentence for the code where it named nothing more,
    // never the bare code `message` falls back to ([engineWords]).
    if (err instanceof RestError) {
      return { kind: "refused", detail: engineWords(err), hint: err.hint };
    }
    return { kind: "refused", detail: String(err), hint: "" };
  }
}

/** What a removal that landed is confirmed by: who left, through whom, and who counts now. */
export function removedWords(answer: BrokerRemoved): { title: string; message: string } {
  const group = answer.group
    ? ` The group counts ${answer.group.peers.map((p) => voterLabel(p.name, p.peer)).join(", ")}.`
    : "";
  return {
    title: `${voterLabel(answer.node, answer.peer)} is no longer a voter`,
    message: `Removed through ${answer.by}'s system account.${group}`,
  };
}

/**
 * Removing a voter from the metadata group, and nothing but that, by its peer id. Its node's
 * name is typed where one is known, else the peer id. NOTHING IS FORCED: a node that still
 * votes is no dead member, so it is never asked about here.
 */
export function BrokerRemoveDialog({
  voter: { node, peer },
  onDone,
  onClose,
}: {
  voter: Voter;
  onDone: () => void;
  onClose: () => void;
}) {
  const [typed, setTyped] = useState("");
  const [busy, setBusy] = useState(false);
  const [heard, setHeard] = useState<Exclude<Heard, { kind: "removed" }> | null>(null);
  const toast = useToast();
  const id = node || peer;
  const confirmed = typed.trim() === id;

  async function send() {
    if (busy || !confirmed) return;
    setBusy(true);
    const next = await remove(peer);
    setBusy(false);
    onDone();
    if (next.kind === "removed") {
      toast.show({ variant: "success", ...removedWords(next.answer) });
      onClose();
      return;
    }
    setHeard(next);
  }

  return (
    <Modal
      open
      title={`Remove ${voterLabel(node, peer)} from the broker`}
      icon={<NetworkGlyph size="md" />}
      onClose={onClose}
      // A REQUEST IN FLIGHT HAS AN OUTCOME NOBODY HAS HEARD YET.
      dismissable={!busy}
      closeDisabledReason="Waiting for the metadata group to commit the change."
      size="md"
      stackBody
      footer={
        <>
          <Button variant="ghost" onClick={onClose} disabled={busy}>
            Cancel
          </Button>
          <Button variant="danger" onClick={() => void send()} disabled={busy || !confirmed}>
            {busy ? "Waiting for the commit" : heard ? "Send again" : "Remove"}
          </Button>
        </>
      }
      outcome={
        heard?.kind === "refused" ? (
          <Refused>
            <span className="col" style={{ gap: 6 }}>
              <span>{heard.detail}</span>
              {heard.hint && <span className="t-caption">{heard.hint}</span>}
            </span>
          </Refused>
        ) : heard?.kind === "unanswered" ? (
          <Refused variant="warning">
            <span>
              <strong>No answer</strong> ({heard.why}). Check the panel before sending again.
            </span>
          </Refused>
        ) : null
      }
    >
      <p className="t-body secondary" style={{ margin: 0 }}>
        <InlineCode>{voterLabel(node, peer)}</InlineCode> stops counting in elections. Use this for
        a member that is gone for good.
      </p>
      <label className="col" style={{ gap: 6 }}>
        <span className="t-caption">
          Type <InlineCode>{id}</InlineCode> to confirm
        </span>
        <Input
          value={typed}
          onChange={(e) => setTyped(e.target.value)}
          autoFocus
          spellCheck={false}
          disabled={busy}
          aria-label={`Type ${id} to confirm`}
        />
      </label>
    </Modal>
  );
}
