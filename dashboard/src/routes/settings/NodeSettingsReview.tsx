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

import { useEffect, useState } from "react";
import {
  Button,
  Callout,
  CodeBlock,
  InlineCode,
  Skeleton,
  useToast,
  type ChangeGroup,
  type ChangeListRow,
  type ConsequenceItem,
} from "@crewlethq/ui";
import { ConfigWarnings, brings } from "~/components/ConfigWarnings.tsx";
import { ConfirmModal, Modal } from "~/components/Modal.tsx";
import { NODE_ORDER_TIMEOUT_MS } from "~/contract/fleet.ts";
import {
  SETTINGS_TRIAL_MS,
  type NodeSettingInForce,
  type NodeSettingMove,
  type NodeSettings,
  type NodeSettingsByHand,
  type NodeSettingsChanged,
  type SETTINGS_TRIERS,
} from "~/contract/nodeSettings.ts";
import { docsHref } from "~/lib/docsSite.ts";
import { fmtSetting } from "~/lib/format.ts";
import { awaySentence } from "~/lib/nodeAway.ts";
import { addressAfter, patchOf, type AddressAfter, type Staged } from "~/lib/nodeSettingChange.ts";
import { settingCard, settingLabel, settingWords } from "~/lib/nodeSettings.ts";
import { useRest } from "~/lib/useRest.ts";
import { pathSegment, rest, RestError } from "~/protocol/index.ts";
import type { ConfigWarning, FleetAnswer } from "~/protocol/index.ts";
import { OrderRefusal, orderWords, refusedBy, UNSPARED, type Refused } from "./NodeOrders.tsx";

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

/** The settings aren't the ones that a request named any more. */
const movedOn = (err: unknown) => err instanceof RestError && err.code === "version_moved";

/** The setting that a line of the engine's starts with, and a page of the docs that one names. */
const SETTING_FIRST = /^[a-z_]+(?:\.[a-z0-9_]+)+(?=[ :])/gm;
const DOCS_PAGE = /\bdocs\/[\w/-]+\.md(?:#[\w-]+)?/g;

/** Why the node doesn't take a change, each setting by its name on the page and a page of the docs as a link. */
function refusedChange(err: unknown): Refused {
  const refused = refusedBy(err);
  const words = refused.words
    .replace(SETTING_FIRST, (path) => settingLabel(path))
    .replace(DOCS_PAGE, (page) => `[its page](${docsHref(page)})`);
  return { ...refused, words };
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

/** One setting as it moves. One the file didn't give moves from its default, where that is known. */
function moveRow(move: NodeSettingMove, inForce: readonly NodeSettingInForce[]): ChangeListRow {
  const label = settingLabel(move.path);
  const now = inForce.find((s) => s.path === move.path);
  const before = move.before ?? (now?.from === "default" ? now.value : undefined);
  const to = move.after === undefined ? "Default" : settingWords(move.path, move.after);
  return before === undefined
    ? { kind: "added", label, to }
    : { kind: "changed", label, from: settingWords(move.path, before), to };
}

/** The settings as they move, by the card of the page that each is on. */
function moveGroups(
  moves: readonly NodeSettingMove[],
  inForce: readonly NodeSettingInForce[],
): ChangeGroup[] {
  const cards = new Map<string, ChangeListRow[]>();
  for (const move of moves) {
    const card = settingCard(move.path);
    cards.set(card, [...(cards.get(card) ?? []), moveRow(move, inForce)]);
  }
  return [...cards].map(([card, rows]) => ({ key: card, subject: card, subjectText: card, rows }));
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
  const [busy, setBusy] = useState(false);
  /** Why the changes weren't made, of the settings as they were read then: of others it says nothing. */
  const [unmade, setUnmade] = useState<{ tag: string; err: unknown } | null>(null);
  const check = useRest(
    `${tag} ${how.force}`,
    (signal) => change(says, staged, { check: true, force: how.force }, signal),
    { refetchOnReconnect: false },
  );

  // THE CHECK SAYS THAT THE SETTINGS MOVED: they are read again, and what they are by then is
  // checked. `asked` is the tag for which that was done and brought no other.
  const stale = movedOn(check.error);
  const [asked, setAsked] = useState("");
  useEffect(() => {
    if (stale) void reread().finally(() => setAsked(tag));
  }, [stale, reread, tag]);

  const here = says.node === fleet.this_node;
  const after = (answer: NodeSettingsChanged): AddressAfter =>
    here
      ? addressAfter(answer.moves, says.effective, new URL(window.location.href))
      : { kind: "same" };

  async function make() {
    setBusy(true);
    setUnmade(null);
    try {
      const answer = await change(says, staged, how);
      toast.show({ variant: "success", ...madeWords(answer) });
      onMade(answer, after(answer));
    } catch (err) {
      if (movedOn(err)) await reread();
      setUnmade({ tag, err });
      setHow((was) => ({ ...was, force: false }));
    } finally {
      setBusy(false);
    }
  }

  const checking = check.loading || (stale && asked !== tag);
  const err = unmade?.tag === tag ? unmade.err : checking ? null : check.error;
  const why = err ? refusedChange(err) : null;
  const theirs = err instanceof RestError ? (err.body.change as NodeSettingsByHand) : undefined;
  if (theirs || (says.refusal?.by_hand && !check.data)) {
    return <ByHand says={says} change={theirs} why={why} onClose={onClose} />;
  }

  const answer = check.data?.changed ? check.data : null;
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
        setUnmade(null);
        setHow({ ...how, force });
      },
      disabled: busy,
    });
  }
  const warnings = ((answer?.warnings ?? []) as ConfigWarning[]).filter((w) => w.introduced);
  const groups = moveGroups(answer?.moves ?? [], says.effective);
  const state = answer
    ? { message: whatItDoes(answer, fleet) }
    : checking
      ? {
          message: "The node looks at the changes first.",
          held: "The node is looking at the changes.",
        }
      : check.data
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
      onConfirm={make}
      onClose={onClose}
    >
      {checking && <Skeleton variant="text" rows={3} label="The node is looking at the changes" />}
      {tag !== opened && !checking && !why && (
        <Callout variant="info" role="status">
          <span>The node’s settings changed since you opened this. Look at it again.</span>
        </Callout>
      )}
      {warnings.length > 0 && <ConfigWarnings warnings={warnings} title={brings} operator />}
      {why && <OrderRefusal refused={why} />}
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
