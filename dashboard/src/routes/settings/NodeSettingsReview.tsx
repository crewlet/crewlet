/**
 * The changes of a node's settings, looked at before they are made: what each
 * comes to, what the node does for them, and what it refuses.
 *
 * THE NODE SAYS ALL OF IT, asked first for a check (`dry_run`), which it judges
 * as it would the change. The check and the change both name the settings they
 * were made from (`If-Match`): where those moved they are read again and
 * checked again, and nothing is made that nobody has looked at.
 *
 * WHERE CREWLET CAN'T WRITE THE FILE the node answers with what to put in it,
 * and that is what is shown.
 */

import { useState } from "react";
import {
  Button,
  Callout,
  CodeBlock,
  InlineCode,
  Skeleton,
  useToast,
  type ConsequenceItem,
} from "@crewlethq/ui";
import { ConfigWarnings, brings } from "~/components/ConfigWarnings.tsx";
import { ConfirmModal, Modal } from "~/components/Modal.tsx";
import { NODE_ORDER_TIMEOUT_MS } from "~/contract/fleet.ts";
import {
  SETTINGS_TRIAL_MS,
  type NodeSettings,
  type NodeSettingsByHand,
  type NodeSettingsChanged,
  type SETTINGS_TRIERS,
} from "~/contract/nodeSettings.ts";
import { fmtSetting } from "~/lib/format.ts";
import { awaySentence } from "~/lib/nodeAway.ts";
import { addressAfter, patchOf, type AddressAfter, type Staged } from "~/lib/nodeSettingChange.ts";
import { pathSegment, rest, RestError } from "~/protocol/index.ts";
import type { ConfigWarning, FleetAnswer } from "~/protocol/index.ts";
import { OrderRefusal, orderWords, UNSPARED, type Refused } from "./NodeOrders.tsx";
import { moveGroups, refusedChange, useCheckedChange } from "./settingsChange.ts";

type Trier = (typeof SETTINGS_TRIERS)[number];

/** How a change is asked for, beside what it is. */
interface How {
  check?: boolean;
  now?: boolean;
  force?: boolean;
}

/** Asks for `staged` to be made in the settings `says` holds, or to be checked. */
async function change(
  says: NodeSettings,
  staged: Staged,
  how: How,
  signal?: AbortSignal,
): Promise<NodeSettingsChanged> {
  const flag = (set: boolean | undefined) => (set ? "true" : undefined);
  const answer = await rest.request("PATCH", `/fleet/settings/${pathSegment(says.node)}`, {
    body: { settings: patchOf(staged, says.settings) },
    contentType: "application/merge-patch+json",
    headers: { "If-Match": `"${says.tag}"` },
    query: {
      confirm: says.node,
      dry_run: flag(how.check),
      now: flag(how.now),
      force: flag(how.force),
    },
    timeoutMs: NODE_ORDER_TIMEOUT_MS,
    signal,
  });
  return answer.body as NodeSettingsChanged;
}

const TRIAL = fmtSetting(SETTINGS_TRIAL_MS / 1000);

/** What the confirmation does, by what has the node try the changed file. */
const CONFIRM: Record<Trier, string> = {
  restart: "Change and restart",
  start: "Change and start",
  next_start: "Change",
};

/** What the node does with a change, and what becomes of one it doesn't get to work with. */
function whatItDoes(answer: NodeSettingsChanged, fleet: FleetAnswer): string {
  const back = `If it isn’t at work within ${TRIAL} of that, it goes back to the file it had.`;
  switch (answer.tried_by as Trier) {
    case "start":
      return `Its engine can’t run, and is started with the change now. ${back}`;
    case "next_start":
      return `It’s stopped, and stays so. It tries the change once somebody starts it. ${back}`;
    default:
      return `${orderWords("restart", nodeOf(answer.node, fleet), fleet)} ${back}`;
  }
}

/** The node as the fleet has it, or as one that runs nothing where it is down. */
function nodeOf(id: string, fleet: FleetAnswer) {
  return fleet.nodes.find((n) => n.id === id) ?? { id, roles: [], in_flight: 0 };
}

/** What is said once the node took the change. */
function madeWords(answer: NodeSettingsChanged): { title: string; message?: string } {
  const { node, away } = answer;
  if (!away) return { title: `${node}’s settings are changed` }; // Which nothing takes for done.
  switch (answer.tried_by as Trier) {
    case "start":
      return { title: `${node} is starting`, message: "It tries the change." };
    case "next_start":
      return {
        title: `${node}’s settings are changed`,
        message: "It tries them once somebody starts it.",
      };
    default:
      return { title: `${node} restarts with the change`, message: awaySentence(away) };
  }
}

export function NodeSettingsReview({
  says,
  staged,
  fleet,
  reread,
  onMade,
  onClose,
}: {
  /** The settings that the changes were made from. */
  says: NodeSettings;
  staged: Staged;
  fleet: FleetAnswer;
  /** Reads the settings again, where they aren't those any more. */
  reread: () => Promise<void>;
  /** The node took the changes, and `after` is where a browser at its page finds it then. */
  onMade: (answer: NodeSettingsChanged, after: AddressAfter) => void;
  onClose: () => void;
}) {
  const toast = useToast();
  const { tag } = says;
  const [opened] = useState(tag);
  const [how, setHow] = useState({ now: false, force: false });
  const { checked, checking, busy, err, tried, make, again } = useCheckedChange({
    tag,
    how: String(how.force),
    ask: (check, signal) => change(says, staged, check ? { check, force: how.force } : how, signal),
    reread,
  });

  const here = says.node === fleet.this_node;
  const after = (answer: NodeSettingsChanged): AddressAfter =>
    here
      ? addressAfter(answer.moves, says.effective, new URL(window.location.href))
      : { kind: "same" };

  async function confirm() {
    const made = await make();
    if (made === null) {
      setHow((was) => ({ ...was, force: false }));
      return;
    }
    toast.show({ variant: "success", ...madeWords(made) });
    onMade(made, after(made));
  }

  const why = err ? refusedChange(err, tried ? undefined : "") : null;
  const theirs = err instanceof RestError ? (err.body.change as NodeSettingsByHand) : undefined;
  if (theirs || (says.refusal?.by_hand && !checked)) {
    return <ByHand says={says} change={theirs} why={why} onClose={onClose} />;
  }

  const answer = checked?.changed ? checked : null;
  const items: ConsequenceItem[] = [];
  if (answer?.needs_keeping) {
    items.push({
      kind: "fact",
      key: "keep",
      tone: "info",
      text: `Once it’s at work with the change, somebody has to sign in and keep it within ${TRIAL}. Otherwise it goes back.`,
    });
  }
  if (answer && here && answer.tried_by !== "next_start") {
    items.push({ kind: "fact", key: "here", tone: "info", text: hereWords(after(answer)) });
  }
  if (answer?.tried_by === "restart" && nodeOf(says.node, fleet).in_flight !== 0) {
    items.push({
      kind: "choice",
      key: "now",
      label: "Don’t wait for its turns",
      description:
        "They end where they are, and run again on whichever node takes each seat. What was done outside Crewlet may be done twice.",
      checked: how.now,
      onCheckedChange: (now) => setHow({ ...how, now }),
      disabled: busy,
    });
  }
  if (why?.forceable || how.force) {
    items.push({
      kind: "choice",
      key: "force",
      label: "Change it all the same",
      description: UNSPARED,
      tone: "danger",
      checked: how.force,
      onCheckedChange: (force) => {
        again();
        setHow({ ...how, force });
      },
      disabled: busy,
    });
  }
  const warnings = ((answer?.warnings ?? []) as ConfigWarning[]).filter((w) => w.introduced);
  // ONE THE FILE DIDN'T GIVE moves from its default, where that is known.
  const byDefault = (path: string) =>
    says.effective.find((s) => s.path === path && s.from === "default")?.value;
  const groups = moveGroups(answer?.moves ?? [], byDefault, "Default");
  const state = answer
    ? { message: whatItDoes(answer, fleet) }
    : checking
      ? {
          message: "The node looks at the changes first.",
          held: "The node is looking at the changes.",
        }
      : checked
        ? { message: "The file holds all of this already.", held: "Nothing would change." }
        : { message: "Nothing is changed yet.", held: "The node doesn’t take these changes." };
  return (
    <ConfirmModal
      open
      title={`Change ${says.node}’s settings?`}
      message={state.message}
      changes={groups}
      // EVERY ONE IS SHOWN: what is folded away is what nobody looked at.
      changesCollapseAfter={groups.length}
      consequences={items}
      confirmLabel={CONFIRM[(answer?.tried_by ?? "restart") as Trier] ?? CONFIRM.restart}
      confirmVariant={how.force ? "danger" : "primary"}
      confirmDisabled={!answer}
      confirmDisabledReason={state.held}
      submitting={busy}
      busyReason="Waiting for the node to answer."
      onConfirm={confirm}
      onClose={onClose}
      outcome={
        why ? (
          <OrderRefusal refused={why} />
        ) : (
          tag !== opened &&
          !checking && (
            <Callout variant="info" role="status">
              <span>The node’s settings changed since you opened this. Look at it again.</span>
            </Callout>
          )
        )
      }
    >
      {checking && <Skeleton variant="text" rows={3} label="The node is looking at the changes" />}
      {warnings.length > 0 && <ConfigWarnings warnings={warnings} title={brings} operator />}
    </ConfirmModal>
  );
}

/** What the change means for the page that it is made from, where the node serves it. */
function hereWords(after: AddressAfter): string {
  switch (after.kind) {
    case "same":
      return "It serves this page, which comes back with it.";
    case "moved":
      return `It serves this page, and comes back at ${after.address}.`;
    case "unknown":
      return "It serves this page, and its address changes. If this one no longer reaches it, open the new one.";
  }
}

/** What a person puts in the file themselves, where Crewlet can't write it. */
function ByHand({
  says,
  change,
  why,
  onClose,
}: {
  says: NodeSettings;
  /** What to put in the file, undefined until the node has looked at the changes, or where it refuses them. */
  change: NodeSettingsByHand | undefined;
  why: Refused | null;
  onClose: () => void;
}) {
  const remove = change?.remove ?? [];
  return (
    <Modal
      open
      onClose={onClose}
      title={`Change ${says.node}’s file yourself`}
      footer={
        <Button variant="primary" onClick={onClose}>
          Done
        </Button>
      }
    >
      <div className="col gap-4">
        {!why && <Skeleton variant="text" rows={3} label="The node is looking at the changes" />}
        {why && !change && <OrderRefusal refused={why} />}
        {why && change && (
          <p>
            {why.words} {why.hint}
          </p>
        )}
        {change?.give && (
          <div className="col gap-2">
            <span>
              Put this in <InlineCode close=":">{says.file}</InlineCode>
            </span>
            <CodeBlock language="yaml" code={change.give} copyable />
          </div>
        )}
        {remove.length > 0 && (
          <div className="col gap-2">
            <span>{change?.give ? "And take this out of it:" : "Take this out of the file:"}</span>
            <ul className="problems">
              {remove.map((path) => (
                <li key={path}>
                  <InlineCode>{path}</InlineCode>
                </li>
              ))}
            </ul>
          </div>
        )}
      </div>
    </Modal>
  );
}
