/**
 * Adding a server (`POST /fleet/joins`) and the servers that join: letting one in (`POST
 * /fleet/joins/{id}/approve`), and turning it away or withdrawing its code (`DELETE
 * /fleet/joins/{id}`).
 *
 * THE LINE IS SHOWN ONCE, and works for one server. Whoever reads it can only ask with it: the keys
 * go to none that nobody let in here, and the characters that a server shows on its own screen tell
 * which one asks.
 */

import { useState } from "react";
import { Button, Callout, Card, FormField, Input, List, Text, useToast } from "@crewlethq/ui";
import { PlusGlyph, ServerGlyph } from "@crewlethq/icons/glyphs";

import { ConfirmModal, Modal } from "~/components/Modal.tsx";
import { ShownOnce } from "~/components/people.tsx";
import type { NodeJoin, NodeJoinStarted } from "~/contract/fleet.ts";
import { authorLabel, calledAuthor } from "~/lib/attribution.ts";
import { docsHref } from "~/lib/docsSite.ts";
import { fmtAt } from "~/lib/format.ts";
import { useNow } from "~/lib/clock.ts";
import {
  hasSettings,
  isTurnedAway,
  isUnused,
  joinName,
  joinSentence,
  machineWords,
  waitsForSomebody,
} from "~/lib/nodeJoin.ts";
import { useWaiting } from "~/lib/waiting.ts";
import { pathSegment, rest } from "~/protocol/index.ts";
import type { FleetAnswer } from "~/protocol/index.ts";
import { OrderRefusal, refusedBy, type Refused } from "./NodeOrders.tsx";

const GUIDE = docsHref("docs/guides/adding-a-server.md");
const INSTALLATION = docsHref("docs/getting-started/installation.md");
const CHANGE_KEYS = docsHref("docs/concepts/secret-store.md#where-somebody-else-may-have-a-key");

/** What to do where no answer came: the list under it says what became of it. */
const LOST = "It may be done all the same: look at the list of new servers before doing it again.";

/** A link out of a sentence, to a page of the docs. */
function Docs({ href, children }: { href: string; children: string }) {
  return (
    <a className="t-link prose-link" href={href} target="_blank" rel="noreferrer">
      {children}
    </a>
  );
}

/** One write, and why it came to nothing: `done` is told what the engine answered. */
function useWrite() {
  const [busy, setBusy] = useState(false);
  const [refused, setRefused] = useState<Refused | null>(null);
  async function write<T>(ask: () => Promise<{ body: unknown }>, done: (body: T) => void) {
    setBusy(true);
    setRefused(null);
    try {
      done((await ask()).body as T);
    } catch (err) {
      setRefused(refusedBy(err, LOST));
    } finally {
      setBusy(false);
    }
  }
  return { busy, write, outcome: refused && <OrderRefusal refused={refused} /> };
}

/** The button that a new server starts from. */
export function AddServer({ onTold }: { onTold: () => void }) {
  const [adding, setAdding] = useState(false);
  return (
    <>
      <Button
        variant="primary"
        size="small"
        leadingIcon={<PlusGlyph size="sm" />}
        onClick={() => setAdding(true)}
      >
        Add a server
      </Button>
      {adding && <AddServerDialog onTold={onTold} onClose={() => setAdding(false)} />}
    </>
  );
}

/** Asks for a line, and shows it. */
function AddServerDialog({ onTold, onClose }: { onTold: () => void; onClose: () => void }) {
  const now = useNow();
  const waiting = useWaiting();
  const { busy, write, outcome } = useWrite();
  const [made, setMade] = useState<NodeJoinStarted | null>(null);

  const ask = () =>
    write<NodeJoinStarted>(
      () => rest.request("POST", "/fleet/joins", { body: {} }),
      (body) => {
        setMade(body);
        onTold();
      },
    );

  return (
    <Modal
      open
      size="md"
      title={made ? "Run this on the new server" : "Add a server"}
      icon={<ServerGlyph />}
      onClose={onClose}
      dismissable={!busy}
      closeDisabledReason={waiting.reason}
      stackBody
      onSubmit={() => void (made || ask())}
      footer={
        made ? (
          <Button variant="primary" onClick={onClose}>
            Done
          </Button>
        ) : (
          <>
            <Button variant="ghost" onClick={onClose} disabled={busy}>
              Cancel
            </Button>
            <Button type="submit" variant="primary" loading={busy}>
              Get the line
            </Button>
          </>
        )
      }
      outcome={outcome}
    >
      {made ? (
        <>
          <ShownOnce label="Line" value={made.command}>
            Copy it now. You won’t see it again. One server can join with it, until{" "}
            {fmtAt(made.join.until, now)}.
          </ShownOnce>
          {made.warnings.map((text) => (
            <Callout key={text} variant="warning">
              {text}
            </Callout>
          ))}
          <Text as="p" variant="body">
            {made.installs ? (
              `It’s for Linux on ${made.installs}, and installs Crewlet there.`
            ) : (
              <>
                It’s for a server that{" "}
                <Docs href={INSTALLATION}>Crewlet is installed on</Docs>.
              </>
            )}{" "}
            The server shows eight characters then, and waits. It’s listed on this page with the
            same ones, where you let it in.
          </Text>
        </>
      ) : (
        <Text as="p" variant="body">
          You get a line to run there, as an ordinary user or in the script that a cloud provider
          starts a server with. The server then asks to join, and you let it in on this page.{" "}
          <Docs href={GUIDE}>What it needs</Docs>
        </Text>
      )}
    </Modal>
  );
}

/** What a dialog about one of them is given. */
interface About {
  join: NodeJoin;
  /** The engine did it, and the fleet is worth reading again. */
  onTold: () => void;
  onClose: () => void;
}

/** Letting the server in that waits, under a name of its own. */
function LetInDialog({ join, onTold, onClose }: About) {
  const toast = useToast();
  const now = useNow();
  const { busy, write, outcome } = useWrite();
  const [node, setNode] = useState(join.node ?? "");
  const id = node.trim();

  const letIn = () =>
    write<NodeJoin>(
      () =>
        rest.request("POST", `/fleet/joins/${pathSegment(join.id)}/approve`, {
          body: { node: id },
        }),
      (is) => {
        toast.show({
          variant: "success",
          title: `${joinName(is)} is let in`,
          message: joinSentence(is, now),
        });
        onTold();
        onClose();
      },
    );

  return (
    <ConfirmModal
      open
      shape="framed"
      title={`Let ${joinName(join)} in?`}
      message="It gets the company’s settings, and its keys with them. Let it in only if its own screen shows these characters:"
      confirmLabel="Let it in"
      confirmDisabled={id === ""}
      confirmDisabledReason="Give it a name."
      submitting={busy}
      onConfirm={letIn}
      onClose={onClose}
      outcome={outcome}
    >
      <Text as="p" variant="heading" mono>
        {join.characters}
      </Text>
      <FormField label="Its name among the nodes" helper="It keeps this name.">
        {(field) => (
          <Input
            id={field.id}
            aria-describedby={field.describedBy}
            width="full"
            value={node}
            onChange={(e) => setNode(e.target.value)}
          />
        )}
      </FormField>
    </ConfirmModal>
  );
}

/** What ending a join is called and comes to, by how far it is. */
function ending(join: NodeJoin): { verb: string; title: string; message: string; done: string } {
  const name = joinName(join);
  if (isUnused(join)) {
    return {
      verb: "Withdraw",
      title: "Withdraw the line?",
      message: "No server can join with it then.",
      done: "The line is withdrawn",
    };
  }
  if (hasSettings(join)) {
    return {
      verb: "Forget",
      title: `Forget ${name}?`,
      message:
        "It isn’t waited for any more. It keeps its settings, and can still start with them.",
      done: `${name} is forgotten`,
    };
  }
  return {
    verb: "Turn away",
    title: `Turn ${name} away?`,
    message: "It’s told so, and asks no more. To join after all, it needs another line.",
    done: `${name} is turned away`,
  };
}

/** Ending a join, wherever it stands. */
function EndDialog({ join, onTold, onClose }: About) {
  const toast = useToast();
  const { busy, write, outcome } = useWrite();
  const { verb, title, message } = ending(join);

  const end = () =>
    write<NodeJoin>(
      () => rest.request("DELETE", `/fleet/joins/${pathSegment(join.id)}`),
      // BY WHAT THE ENGINE ENDED, not by what this page last read: one that was let in may have
      // come for its settings meanwhile, and then it wasn't turned away.
      (was) => {
        const late = hasSettings(was) && !hasSettings(join);
        toast.show({
          variant: late ? "warning" : "success",
          title: late ? `${joinName(was)} had its settings already` : ending(was).done,
          ...(late && {
            message: "It can still start with them: change the company’s keys if it must not.",
          }),
        });
        onTold();
        onClose();
      },
    );

  return (
    <ConfirmModal
      open
      title={title}
      message={message}
      confirmLabel={verb}
      destructive={!isUnused(join)}
      submitting={busy}
      onConfirm={end}
      onClose={onClose}
      outcome={outcome}
    >
      {hasSettings(join) && (
        <Callout variant="warning">
          The company’s keys are in them. If it must not have them,{" "}
          <Docs href={CHANGE_KEYS}>change the keys</Docs>.
        </Callout>
      )}
    </ConfirmModal>
  );
}

/** One of them: what it is, how far, and what there is to decide. */
function Joining({ join, now, onTold }: { join: NodeJoin; now: number; onTold: () => void }) {
  const [asking, setAsking] = useState<"let-in" | "end" | null>(null);
  const about = { join, onTold, onClose: () => setAsking(null) };
  const who = authorLabel(join.by, join.operator_id, calledAuthor(join.by));
  return (
    <List.Item className="node-join">
      <span className="node-join-line">
        <span className="col" style={{ gap: 4 }}>
          <span>{joinName(join)}</span>
          {join.machine && <span className="t-caption">{machineWords(join.machine)}</span>}
          <span className="t-caption">
            {joinSentence(join, now)}
            {waitsForSomebody(join) && (
              <>
                {" Its own screen shows "}
                <span className="nowrap">{join.characters}</span>.
              </>
            )}
          </span>
          {!waitsForSomebody(join) && (
            <span className="t-caption">
              {isUnused(join) ? "Made" : "Let in"} by {who}.
            </span>
          )}
        </span>
        <span className="row gap-1">
          {waitsForSomebody(join) && (
            <Button variant="primary" size="small" onClick={() => setAsking("let-in")}>
              Let it in
            </Button>
          )}
          <Button variant="secondary" size="small" onClick={() => setAsking("end")}>
            {ending(join).verb}
          </Button>
        </span>
      </span>
      {asking === "let-in" && <LetInDialog {...about} />}
      {asking === "end" && <EndDialog {...about} />}
    </List.Item>
  );
}

/** The servers that join, those first that wait for somebody, or nothing where none does. */
export function JoiningServers({
  answer,
  now,
  onTold,
}: {
  answer: FleetAnswer;
  now: number;
  onTold: () => void;
}) {
  const joins = answer.joins.filter((join) => !isTurnedAway(join));
  if (joins.length === 0) return null;
  const first = [
    ...joins.filter(waitsForSomebody),
    ...joins.filter((join) => !waitsForSomebody(join)),
  ];
  return (
    <Card padding="none">
      <Card.Header count={joins.length}>
        <Card.Title>New servers</Card.Title>
      </Card.Header>
      <List aria-label="New servers">
        {first.map((join) => (
          <Joining key={join.id} join={join} now={now} onTold={onTold} />
        ))}
      </List>
    </Card>
  );
}
