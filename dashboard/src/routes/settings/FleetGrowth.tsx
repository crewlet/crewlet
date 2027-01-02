/**
 * The company's data kept on three servers in place of one (`/fleet/growth`).
 *
 * THE ENGINE LOOKS FIRST, and so does whoever asks: what is in the way, for how long the company
 * stands still and what stays as it is are its own words. Nothing is done before a person has read
 * them.
 */

import { useState } from "react";
import {
  Button,
  Callout,
  Card,
  Checkbox,
  FormField,
  Input,
  Skeleton,
  Text,
  VisuallyHidden,
  useToast,
  type ConsequenceItem,
} from "@crewlethq/ui";
import { ServerGlyph } from "@crewlethq/icons/glyphs";

import { ConfirmModal, Modal } from "~/components/Modal.tsx";
import {
  FLEET_GROWTH_TIMEOUT_MS,
  type FleetGrowth,
  type FleetGrowthSaid,
  type FleetGrowthStarted,
} from "~/contract/fleet.ts";
import { authorLabel, calledAuthor } from "~/lib/attribution.ts";
import {
  couldKeepIt,
  GROWS_BY,
  growthSentence,
  hasFailed,
  isGrowing,
  keptAloneBy,
} from "~/lib/fleetGrowth.ts";
import { relTime } from "~/lib/format.ts";
import { useWaiting } from "~/lib/waiting.ts";
import { rest } from "~/protocol/index.ts";
import type { FleetAnswer } from "~/protocol/index.ts";
import { OrderRefusal, refusedBy, type Refused } from "./NodeOrders.tsx";
import { useCheckedChange } from "./settingsChange.ts";

/** What to do where no answer came. */
const LOST = "It may have begun all the same: look at this page before asking again.";

interface Shown {
  answer: FleetAnswer;
  /** The engine took it, and the fleet is worth reading again. */
  onTold: () => void;
}

/** Where the three reach each other, as somebody typed it: "" for what the engine finds itself. */
interface Ways {
  port: string;
  addresses: Record<string, string>;
}

/** What the engine answers: a look, or a growth that began. */
interface Answered {
  said?: FleetGrowthSaid;
  started?: FleetGrowthStarted;
}

async function ask(
  keeper: string,
  two: readonly string[],
  ways: Ways,
  now: boolean,
  look: boolean,
  signal?: AbortSignal,
): Promise<Answered> {
  const addresses = Object.entries(ways.addresses)
    .filter(([, address]) => address.trim() !== "")
    .map(([node, address]) => `${node}=${address.trim()}`);
  const query = {
    with: two.join(","),
    port: ways.port.trim() || undefined,
    addresses: addresses.join(",") || undefined,
  };
  const options = { timeoutMs: FLEET_GROWTH_TIMEOUT_MS, signal };
  if (look) {
    const said = await rest.request("GET", "/fleet/growth", { ...options, query });
    return { said: said.body as FleetGrowthSaid };
  }
  const started = await rest.request("POST", "/fleet/growth", {
    ...options,
    body: {},
    query: { ...query, confirm: keeper, now: now ? "true" : undefined },
  });
  return { started: started.body as FleetGrowthStarted };
}

/** Nothing that a look names moves on, as a setting does. */
const nothing = async () => {};

/** Which two are to keep it beside `keeper`, where more could. */
function WhichTwo({
  keeper,
  from,
  onChosen,
  onClose,
}: {
  keeper: string;
  from: readonly string[];
  onChosen: (two: string[]) => void;
  onClose: () => void;
}) {
  const [two, setTwo] = useState<string[]>([]);
  const waiting = useWaiting();
  const enough = two.length === GROWS_BY;
  return (
    <Modal
      open
      size="sm"
      title="Which two servers?"
      icon={<ServerGlyph />}
      onClose={onClose}
      closeDisabledReason={waiting.reason}
      stackBody
      onSubmit={() => enough && onChosen(two)}
      footer={
        <>
          <Button variant="ghost" onClick={onClose}>
            Cancel
          </Button>
          <Button type="submit" variant="primary" disabled={!enough}>
            Next
          </Button>
        </>
      }
    >
      <Text as="p" variant="body">
        They keep the company’s data beside {keeper} from then on. Servers that stay up and have
        room on their disks are best.
      </Text>
      <fieldset className="col gap-2 delegated-kinds">
        <VisuallyHidden as="legend">Servers that only run agents</VisuallyHidden>
        {from.map((node) => (
          <Checkbox
            key={node}
            label={node}
            checked={two.includes(node)}
            disabled={enough && !two.includes(node)}
            onCheckedChange={(on) =>
              setTwo(on ? [...two, node] : two.filter((other) => other !== node))
            }
          />
        ))}
      </fieldset>
    </Modal>
  );
}

/** What it comes to with these two, and the one button that begins it. */
function MoveDialog({
  keeper,
  two,
  onTold,
  onClose,
}: {
  keeper: string;
  two: readonly string[];
  onTold: () => void;
  onClose: () => void;
}) {
  const toast = useToast();
  const [now, setNow] = useState(false);
  const [typed, setTyped] = useState<Ways>({ port: "", addresses: {} });
  const [ways, setWays] = useState(typed);
  const { checked, checking, busy, err, tried, make, again } = useCheckedChange<Answered>({
    tag: JSON.stringify([two, ways]),
    ask: (look, signal) => ask(keeper, two, ways, now, look, signal),
    reread: nothing,
  });
  const said = checked?.said;
  const ready = said?.ready === true;
  const why = err ? refusedBy(err, tried ? LOST : "") : null;
  const servers = [keeper, ...two];

  async function give() {
    const began = (await make())?.started;
    if (!began) return;
    toast.show({
      variant: "success",
      title: "The company’s data is on its way",
      message: growthSentence(began.growth),
    });
    onTold();
    onClose();
  }

  const items: ConsequenceItem[] = [
    ...(said?.whys ?? []).map(
      (text): ConsequenceItem => ({ kind: "fact", key: text, tone: "danger", text }),
    ),
    ...(ready ? said.warnings : []).map(
      (text): ConsequenceItem => ({ kind: "fact", key: text, tone: "warning", text }),
    ),
  ];
  if (ready) {
    items.push({
      kind: "choice",
      key: "now",
      label: "Don’t wait for the agents’ work",
      description: "Their turns on the three servers end where they are, and run again afterwards.",
      checked: now,
      onCheckedChange: setNow,
      disabled: busy,
    });
  }
  const look = () => {
    again();
    setWays(typed);
  };
  return (
    <ConfirmModal
      open
      shape="framed"
      title={`Keep the company’s data on ${servers.join(", ")}?`}
      message={
        checking
          ? "The three servers try whether they reach each other first. That takes some seconds."
          : ready
            ? "Nothing is in the way. Nothing is done yet."
            : "Nothing is done yet."
      }
      consequences={items}
      confirmLabel="Move the data"
      confirmDisabled={!ready}
      confirmDisabledReason={
        checking ? "The engine is looking at what that comes to." : "Something is in the way."
      }
      submitting={busy}
      onConfirm={give}
      onClose={onClose}
      outcome={why && <OrderRefusal refused={why} />}
    >
      {checking && <Skeleton variant="text" rows={3} label="The servers are trying it" />}
      {!checking && !ready && (
        <div className="col gap-3">
          <FormField
            label="Port"
            helper="Each of the three needs it open for the two others. 6222 unless you say so."
          >
            {(field) => (
              <Input
                id={field.id}
                aria-describedby={field.describedBy}
                width="full"
                inputMode="numeric"
                value={typed.port}
                onChange={(e) => setTyped({ ...typed, port: e.target.value })}
              />
            )}
          </FormField>
          {servers.map((node) => (
            <FormField
              key={node}
              label={`Where the others reach ${node}`}
              helper="A name or an IP address. Leave it empty to have its own tried."
            >
              {(field) => (
                <Input
                  id={field.id}
                  aria-describedby={field.describedBy}
                  width="full"
                  value={typed.addresses[node] ?? ""}
                  onChange={(e) =>
                    setTyped({
                      ...typed,
                      addresses: { ...typed.addresses, [node]: e.target.value },
                    })
                  }
                />
              )}
            </FormField>
          ))}
          <div>
            <Button variant="secondary" onClick={look}>
              Look again
            </Button>
          </div>
        </div>
      )}
    </ConfirmModal>
  );
}

/**
 * Where the company's data is, while one server has it alone, and how it gets onto three. Nothing
 * where several have it, or while it is on its way.
 */
export function CompanyData({ answer, now, onTold }: Shown & { now: number }) {
  const [asking, setAsking] = useState(false);
  const [two, setTwo] = useState<string[] | null>(null);
  const keeper = keptAloneBy(answer);
  const { growth } = answer;
  if (!keeper || (growth && isGrowing(growth))) return null;
  const from = couldKeepIt(answer);
  const chosen = from.length === GROWS_BY ? from : two;
  const close = () => {
    setAsking(false);
    setTwo(null);
  };
  return (
    <Card>
      <Card.Header
        actions={
          from.length >= GROWS_BY && (
            <Button variant="secondary" size="small" onClick={() => setAsking(true)}>
              Keep it on three servers
            </Button>
          )
        }
      >
        <Card.Title>The company’s data</Card.Title>
      </Card.Header>
      <Card.Body padding="md">
        <div className="col" style={{ gap: 6 }}>
          <Text as="p" variant="body">
            {keeper.id} has it alone: while that server is away, the company stands still. With the
            data on three servers the company works on while any one of them is away.
            {from.length < GROWS_BY && " Add two servers first."}
          </Text>
          {growth && hasFailed(growth) && (
            <Text as="p" variant="caption">
              The last try, {relTime(growth.since, now)}, came to nothing: {growth.why}.
            </Text>
          )}
        </div>
      </Card.Body>
      {asking && !chosen && (
        <WhichTwo keeper={keeper.id} from={from} onChosen={setTwo} onClose={close} />
      )}
      {asking && chosen && (
        <MoveDialog keeper={keeper.id} two={chosen} onTold={onTold} onClose={close} />
      )}
    </Card>
  );
}

/** Calling it off, asked before it is done. */
function CallOffDialog({
  growth,
  onTold,
  onClose,
}: {
  growth: FleetGrowth;
  onTold: () => void;
  onClose: () => void;
}) {
  const toast = useToast();
  const [busy, setBusy] = useState(false);
  const [refused, setRefused] = useState<Refused | null>(null);
  async function give() {
    setBusy(true);
    try {
      await rest.request("DELETE", "/fleet/growth");
      toast.show({
        variant: "success",
        title: "It’s called off",
        message: `The company’s data stays on ${growth.keeper} alone.`,
      });
      onTold();
      onClose();
    } catch (err) {
      setRefused(refusedBy(err, "It may be called off all the same: look at this page again."));
    } finally {
      setBusy(false);
    }
  }
  return (
    <ConfirmModal
      open
      title="Call it off?"
      message={`The company’s data stays on ${growth.keeper} alone, and the two others run agents again.`}
      confirmLabel="Call it off"
      submitting={busy}
      onConfirm={give}
      onClose={onClose}
      outcome={refused && <OrderRefusal refused={refused} />}
    />
  );
}

/** How far the data is on its way, and calling that off, or nothing where it isn't on any. */
export function GrowthUnderWay({ answer, now, onTold }: Shown & { now: number }) {
  const [asking, setAsking] = useState(false);
  const { growth } = answer;
  if (!growth || !isGrowing(growth)) return null;
  const who = authorLabel(growth.by, growth.operator_id, calledAuthor(growth.by));
  return (
    <>
      <Callout
        variant="info"
        role="status"
        title="The company’s data moves onto three servers"
        action={
          <Button variant="secondary" size="small" onClick={() => setAsking(true)}>
            Call it off
          </Button>
        }
      >
        <span className="col" style={{ gap: 6 }}>
          <span>{growthSentence(growth)}</span>
          <span className="t-caption">
            Asked for by {who}, {relTime(growth.at, now)}.
          </span>
        </span>
      </Callout>
      {asking && (
        <CallOffDialog growth={growth} onTold={onTold} onClose={() => setAsking(false)} />
      )}
    </>
  );
}
