/**
 * Settings › Nodes › a node › Node settings: what the node reads from its own
 * file when it starts, what gives each value, and the changes put together here.
 *
 * CHANGES ARE MADE TOGETHER, never one as it is typed: the node restarts for
 * each time it is changed. They are looked at first (`NodeSettingsReview`).
 *
 * WHAT IT LAST SAID STAYS ON SCREEN while the node can't be asked, which it
 * can't for a moment after every change.
 */

import {
  ArrowRightGlyph,
  ArrowUpRightGlyph,
  RotateCcwGlyph,
  SearchGlyph,
} from "@crewlethq/icons/glyphs";
import {
  Button,
  ButtonLink,
  Callout,
  Card,
  EmptyState,
  IconButton,
  IconButtonLink,
  InlineCode,
  Input,
  PageNote,
  Popover,
  returnFocus,
  SegmentedControl,
  SelectionBar,
  SettingsTable,
  Skeleton,
  useToast,
} from "@crewlethq/ui";
import { useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { useAssistantDraft, useDraftState, writeTo } from "~/app/assistant/draft.ts";
import { FactLine } from "~/app/frame/ObjectHeader.tsx";
import { PageToolbar } from "~/app/frame/PageToolbar.tsx";
import { href, useLeaveGuard, useNavigator, useParam } from "~/app/router.tsx";
import { usePublishFleet } from "~/app/Shell.tsx";
import { QueryState } from "~/components/common.tsx";
import { ConfirmModal } from "~/components/Modal.tsx";
import { SettingPencil } from "~/components/SettingEditor.tsx";
import { NODE_ORDER_TIMEOUT_MS, type AwayNode } from "~/contract/fleet.ts";
import {
  SETTINGS_TRIAL_MS,
  type NodeSetting,
  type NodeSettingInForce,
  type NodeSettings,
  type NodeSettingsChange,
  type NodeSettingsRefusal,
  type SETTING_CLASSES,
  type SETTING_SOURCES,
  type SETTINGS_CHANGE_STATES,
} from "~/contract/nodeSettings.ts";
import { authorLabel, calledAuthor } from "~/lib/attribution.ts";
import { useNow } from "~/lib/clock.ts";
import { docsHref } from "~/lib/docsSite.ts";
import { fleetSettingsLink } from "~/lib/fleetSettingsLink.ts";
import { fmtSetting, fmtTime, plural, REDACTED, relTime } from "~/lib/format.ts";
import { notNow, underWay } from "~/lib/nodeAway.ts";
import {
  heldBy,
  holds,
  settingKind,
  stage,
  type AddressAfter,
  type Staged,
} from "~/lib/nodeSettingChange.ts";
import {
  fileGives,
  NODE_SETTING_SEARCH,
  settingCards,
  settingLabel,
  settingWords,
  sourceWords,
} from "~/lib/nodeSettings.ts";
import { carriesReference } from "~/lib/references.ts";
import { refusalText } from "~/lib/refusal.ts";
import { useRest } from "~/lib/useRest.ts";
import { andList } from "~/lib/words.ts";
import { pathSegment, rest, type FleetAnswer } from "~/protocol/index.ts";
import { HeldAll, SetRow } from "~/ui/surface.tsx";
import { AwayNote, OrderRefusal, refusedBy, type Refused } from "./NodeOrders.tsx";
import { NodeSettingEditor } from "./NodeSettingEditor.tsx";
import { nodeSettingsDraft } from "./nodeSettingsDraft.ts";
import { NodeSettingsReview } from "./NodeSettingsReview.tsx";
import { FLEET_POLL_MS, UNDER_WAY_POLL_MS, useFleet } from "./useFleet.ts";

type ChangeState = (typeof SETTINGS_CHANGE_STATES)[number];

/** One that the whole fleet has one value of, and what gives a node that. */
const FLEET = "fleet" satisfies (typeof SETTING_CLASSES)[number] & (typeof SETTING_SOURCES)[number];

/** What became of the last change, or is to. */
const BECAME: Record<ChangeState, string> = {
  untried: "Tried at its next start",
  trying: "Being tried",
  kept: "Kept",
  put_back: "Taken back",
  overwritten: "Edited by hand since",
};

/** The last change is one the node is at work with, or starts with, and may still go back from. */
const isTried = (change: NodeSettingsChange | undefined) =>
  change?.state === ("trying" satisfies ChangeState);

/** What the node said last. IT STAYS WHILE THE NODE CAN'T BE ASKED: `error` says so beside it. */
function useNodeSettings(id: string, moving: boolean) {
  const [last, setLast] = useState<NodeSettings | null>(null);
  const settling = moving || (isTried(last?.change) && !last?.change?.keep_by);
  const read = useRest(
    `node settings ${id}`,
    (signal) => rest.get(`/fleet/settings/${pathSegment(id)}`, signal) as Promise<NodeSettings>,
    { pollMs: settling ? UNDER_WAY_POLL_MS : FLEET_POLL_MS },
  );
  if (read.data && read.data !== last) setLast(read.data);
  return { ...read, data: read.data ?? last };
}

export function NodeSettingsScreen({ id }: { id: string }) {
  const now = useNow();
  const fleet = useFleet();
  usePublishFleet(fleet.data);
  const away = fleet.data?.away.find((a) => a.node === id);
  const says = useNodeSettings(id, away !== undefined && underWay(away));
  // WHAT THERE IS TO SET is the build's that serves this page, and moves with it alone.
  const all = useRest(
    "every node setting",
    (signal) => rest.get("/fleet/settings", signal) as Promise<{ settings: NodeSetting[] }>,
    { refetchOnReconnect: "unreached" },
  );
  const refused = [says, all].find((read) => read.error && !read.data)?.error;
  return (
    <>
      <PageNote>
        What this node reads from its own file when it starts. It restarts for a change, and goes
        back to the file it had if it isn&rsquo;t at work again within{" "}
        {fmtSetting(SETTINGS_TRIAL_MS / 1000)}.
      </PageNote>
      {away && <AwayNote away={away} now={now} />}
      {refused && !refused.unauthorized ? (
        // IN THE ENGINE'S WORDS, which name the node and what it is doing.
        <Callout variant="warning" role="status">
          <span>{refusalText(refused)}</span>
        </Callout>
      ) : (
        <QueryState
          error={refused ? "unauthorized" : fleet.data ? null : fleet.error}
          refusal={refused ? refused.refusal : fleet.refusal}
          loading={!(says.data && all.data && fleet.data)}
          placeholder={<Skeleton variant="text" rows={8} label="Loading the settings" />}
        >
          {says.data && all.data && fleet.data && (
            <Settings
              says={says.data}
              unread={says.error ? refusalText(says.error) : ""}
              all={all.data.settings}
              fleet={fleet.data}
              away={away}
              now={now}
              reload={says.reload}
              onTold={fleet.told}
            />
          )}
        </QueryState>
      )}
    </>
  );
}

/** The two arrangements: what somebody gave a value, and every setting there is. */
type Shown = "here" | "all";

function Settings({
  says,
  unread,
  all,
  fleet,
  away,
  now,
  reload,
  onTold,
}: {
  says: NodeSettings;
  /** Why the node couldn't be asked just now, "" where it answered. */
  unread: string;
  all: readonly NodeSetting[];
  fleet: FleetAnswer;
  away: AwayNode | undefined;
  now: number;
  reload: (options?: { quiet?: boolean }) => Promise<void>;
  onTold: (by?: AwayNode) => void;
}) {
  const nav = useNavigator();
  const [q, setQ] = useParam(NODE_SETTING_SEARCH, "");
  const [show] = useParam("show", "here" satisfies Shown);
  const [staged, setStaged] = useDraftState<Staged>({});
  const [reviewing, setReviewing] = useState(false);
  const [moved, setMoved] = useState<AddressAfter>({ kind: "same" });
  const reread = useCallback(() => reload({ quiet: true }), [reload]);

  const settings = useMemo(() => new Map(all.map((s) => [s.path, s])), [all]);
  const inForce = useMemo(() => new Map(says.effective.map((s) => [s.path, s])), [says.effective]);
  const given = (path: string) => (inForce.get(path)?.from ?? "default") !== "default";
  const here = (path: string) => given(path) || Object.hasOwn(staged, path);
  const words = q.toLowerCase().split(/\s+/).filter(Boolean);
  const found = (path: string) => {
    const text = `${settingLabel(path)} ${path} ${settings.get(path)?.description ?? ""}`;
    return words.every((word) => text.toLowerCase().includes(word));
  };
  // A SEARCH IS OVER EVERY SETTING: whoever looks for one doesn't know yet whether it is set.
  const shown: Shown = words.length > 0 || show === "all" ? "all" : "here";
  const cards = useMemo(
    () => settingCards([...settings.keys(), ...inForce.keys()]),
    [settings, inForce],
  );
  const paths = cards.flatMap((card) => card.paths);
  const drawn = cards
    .map((card) => ({
      ...card,
      paths: card.paths.filter(words.length ? found : shown === "all" ? Boolean : here),
    }))
    .filter((card) => card.paths.length > 0);

  const count = Object.keys(staged).length;
  const leaving = useLeaving(count > 0);
  const refusal = says.refusal;
  // WHAT LETS NOBODY CHANGE ANYTHING, where what is asked for isn't even written out.
  const closed = refusal && !refusal.by_hand ? refusal.detail : "";
  const held = closed || notNow("restart", away) || undefined;
  const noted = refusal && !isTried(says.change) && !(closed && away) ? refusal : undefined;
  const wentBack = says.change?.state === ("put_back" satisfies ChangeState);
  useBecameKept(says);
  useAssistantDraft(
    nodeSettingsDraft(staged, writeTo(setStaged), {
      says,
      settings,
      inForce,
      paths: drawn.flatMap((card) => card.paths),
      closed,
    }),
  );

  return (
    <>
      <FactLine facts={factsOf(says, now)} />
      {moved.kind !== "same" && !wentBack && <MovedNote node={says.node} to={moved} />}
      {isTried(says.change) && says.change?.keep_by && (
        <KeepNote says={says} change={says.change} by={says.change.keep_by} reread={reread} />
      )}
      {says.change && wentBack && (
        <Callout variant="warning" title="The last change was taken back">
          <span>
            The file is as it was before. The change was of{" "}
            {andList(says.change.settings.map(settingLabel))}. The node says why it didn&rsquo;t
            keep it: {says.change.why}
          </span>
        </Callout>
      )}
      {noted && <CantNote refusal={noted} />}
      {unread && !away && (
        <Callout variant="warning" role="status">
          <span>{unread} These are the settings as the node last gave them.</span>
        </Callout>
      )}

      <PageToolbar>
        <Input
          inputSize="sm"
          type="search"
          value={q}
          onChange={(e) => setQ(e.target.value)}
          onClear={() => setQ("")}
          clearLabel="Clear the search"
          leading={<SearchGlyph size="sm" />}
          placeholder="Search every setting"
          aria-label="Search every setting"
          width="md"
        />
        <SegmentedControl<Shown>
          label="Settings shown"
          semantics="radio"
          size="sm"
          value={shown}
          options={[
            { value: "here", label: "Set here", count: paths.filter(here).length },
            { value: "all", label: "All settings", count: paths.length },
          ]}
          onValueChange={(next) => nav.filter({ q: null, show: next === "here" ? null : next })}
        />
      </PageToolbar>

      {/* SAID ONCE: by the note above, and in each row where that note isn't drawn. */}
      <HeldAll why={noted && closed ? closed : undefined}>
        {drawn.map((card) => (
          <Card key={card.key} padding="none">
            <Card.Header count={card.paths.length}>
              <Card.Title id={`node-settings-${card.key}`}>{card.title}</Card.Title>
            </Card.Header>
            <SettingsTable aria-labelledby={`node-settings-${card.key}`}>
              {card.paths.map((path) => (
                <SettingRow
                  key={path}
                  path={path}
                  setting={settings.get(path)}
                  inForce={inForce.get(path)}
                  file={fileGives(says.settings, path)}
                  staged={staged}
                  closed={closed}
                  onStage={setStaged}
                />
              ))}
            </SettingsTable>
          </Card>
        ))}
      </HeldAll>
      {drawn.length === 0 && (
        <EmptyState
          size="compact"
          icon={<SearchGlyph size="xl" />}
          title={words.length > 0 ? "No setting matches" : "Nothing is set here"}
          description={
            words.length > 0
              ? "Search for what it does, or for its name in the file."
              : "Every setting is at its default."
          }
        />
      )}

      <SelectionBar
        className="node-settings-changes"
        count={count}
        onClear={() => setStaged({})}
        labels={{
          count: (n) => plural(n, "change"),
          // Said once none is left: they may have been made as well as discarded.
          cleared: "No changes left to make",
          clear: "Discard",
          label: "Changes not made yet",
        }}
      >
        <Button
          size="small"
          variant="primary"
          disabledReason={held}
          title={held}
          onClick={() => setReviewing(true)}
        >
          Review changes
        </Button>
      </SelectionBar>

      {reviewing && (
        <NodeSettingsReview
          says={says}
          staged={staged}
          fleet={fleet}
          reread={reread}
          onMade={(answer, after) => {
            setStaged({});
            setReviewing(false);
            setMoved(answer.tried_by === "next_start" ? { kind: "same" } : after);
            onTold(answer.away ?? undefined);
            void reread();
          }}
          onClose={() => setReviewing(false)}
        />
      )}
      {leaving}
    </>
  );
}

/** The file, and what became of the last change that Crewlet made in it. */
function factsOf(says: NodeSettings, now: number) {
  const { change } = says;
  const facts = [{ label: "File", value: <InlineCode>{says.file}</InlineCode>, whole: true }];
  if (!change) return facts;
  return [
    ...facts,
    {
      label: "Last change",
      value: (BECAME as Record<string, string>)[change.state ?? ""] ?? change.state ?? "Made",
      note: andList(change.settings.map(settingLabel)),
      setBy: {
        actor: authorLabel(change.by, change.operator_id, calledAuthor(change.by)),
        ago: relTime(change.at, now),
      },
    },
  ];
}

/** Says that the node keeps its changed settings, once, to whoever has the page open as it does. */
function useBecameKept(says: NodeSettings) {
  const toast = useToast();
  const { node, change } = says;
  const was = useRef(change);
  useEffect(() => {
    const before = was.current;
    was.current = change;
    if (change?.state !== ("kept" satisfies ChangeState)) return;
    if (before?.at !== change.at || before.state === change.state) return;
    toast.show({ variant: "success", title: `${node} keeps its changed settings` });
  }, [change, node, toast]);
}

/** Holds every way off the page while there are changes that weren't made, and asks. */
function useLeaving(dirty: boolean): ReactNode {
  const [asking, setAsking] = useState<{ leave: () => void } | null>(null);
  useLeaveGuard(
    dirty
      ? (_to, leave) => {
          setAsking({ leave });
          return true;
        }
      : null,
  );
  return (
    <ConfirmModal
      open={asking !== null}
      onClose={() => setAsking(null)}
      onConfirm={() => {
        const go = asking;
        setAsking(null);
        go?.leave();
      }}
      title="Leave without making the changes?"
      message="What you put together here is lost."
      confirmLabel="Discard and leave"
      cancelLabel="Stay"
      destructive
    />
  );
}

/** What keeps Crewlet from changing the file, and what there is to do all the same. */
function CantNote({ refusal }: { refusal: NodeSettingsRefusal }) {
  return (
    <Callout variant="info" title="Crewlet can’t change this file">
      <span className="col" style={{ gap: 6 }}>
        <span>
          {refusal.detail} {refusal.hint}
        </span>
        {refusal.by_hand && (
          <span className="t-caption">
            You can still put a change together here, and Crewlet writes out what goes in the file.
          </span>
        )}
      </span>
    </Callout>
  );
}

/** What somebody has to say for the node to stay with a change that may have shut everybody out. */
function KeepNote({
  says,
  change,
  by,
  reread,
}: {
  says: NodeSettings;
  change: NodeSettingsChange;
  /** When it goes back. */
  by: string;
  reread: () => Promise<void>;
}) {
  const [busy, setBusy] = useState(false);
  const [refused, setRefused] = useState<Refused | null>(null);
  async function keep() {
    setBusy(true);
    setRefused(null);
    try {
      await rest.request("POST", `/fleet/settings/${pathSegment(says.node)}/keep`, {
        timeoutMs: NODE_ORDER_TIMEOUT_MS,
      });
    } catch (err) {
      setRefused(refusedBy(err));
    } finally {
      setBusy(false);
    }
    // WHICHEVER WAY IT WENT: another administrator may have kept it, or the node gone back.
    await reread();
  }
  return (
    <>
      <Callout
        variant="warning"
        role="status"
        title="Keep these settings?"
        action={
          <Button size="small" variant="primary" loading={busy} onClick={() => void keep()}>
            Keep them
          </Button>
        }
      >
        <span>
          {says.node} is at work with a change of who gets in, or where:{" "}
          {andList(change.settings.map(settingLabel))}. At {fmtTime(by)} it goes back to the file it
          had, unless somebody who still gets in keeps them.
        </span>
      </Callout>
      {refused && <OrderRefusal refused={refused} />}
    </>
  );
}

/** Where the page is from now on, where the node that serves it goes to another address. */
function MovedNote({ node, to }: { node: string; to: AddressAfter }) {
  if (to.kind !== "moved") {
    return (
      <Callout variant="info" role="status">
        <span>
          {node} serves this page, and its address changes. If this one no longer reaches it, open
          the new one.
        </span>
      </Callout>
    );
  }
  return (
    <Callout
      variant="info"
      role="status"
      action={
        <ButtonLink
          size="small"
          variant="secondary"
          href={`${to.address}/dashboard${window.location.hash}`}
        >
          Open the new address
        </ButtonLink>
      }
    >
      <span>
        {node} serves this page, and comes back at another address: {to.address}.
      </span>
    </Callout>
  );
}

/** One setting: what it comes to, what gives it, and the pencil that adds a change of it. */
function SettingRow({
  path,
  setting,
  inForce,
  file,
  staged,
  closed,
  onStage,
}: {
  path: string;
  /** What it takes, undefined for one that only a node of another release has. */
  setting: NodeSetting | undefined;
  inForce: NodeSettingInForce | undefined;
  /** What the node's file gives it, undefined for nothing. */
  file: unknown;
  staged: Staged;
  /** Why nobody changes anything in the file, "" where they may. */
  closed: string;
  onStage: (next: Staged) => void;
}) {
  const pencil = useRef<HTMLButtonElement>(null);
  const [editing, setEditing] = useState(false);
  const label = settingLabel(path);
  const changes = Object.hasOwn(staged, path);
  const held = changes ? staged[path] : file;
  const kind = setting && settingKind(setting, held);

  function close() {
    setEditing(false);
    queueMicrotask(() => returnFocus(pencil.current));
  }

  let actions: ReactNode = null;
  let why: string | undefined;
  if (setting?.class === FLEET) {
    const to = fleetSettingsLink(path);
    actions = (
      <IconButtonLink
        size="sm"
        variant="ghost"
        icon={<ArrowRightGlyph />}
        label={`Change ${label} for all nodes`}
        href={href(to.path, to.query)}
      />
    );
  } else if (setting?.how) {
    // NO FILE IS CHANGED FOR IT: it takes more than a restart.
    actions = (
      <IconButtonLink
        size="sm"
        variant="ghost"
        icon={<ArrowUpRightGlyph />}
        label={`How to change ${label}`}
        href={docsHref(setting.how)}
        target="_blank"
        rel="noreferrer"
      />
    );
  } else if (setting) {
    why = closed || heldBy(inForce, kind);
    actions = (
      <>
        {changes && (
          <IconButton
            size="sm"
            variant="ghost"
            icon={<RotateCcwGlyph />}
            label={`Undo the change of ${label}`}
            onClick={() => onStage(stage(staged, path, file, file))}
          />
        )}
        <Popover
          label={label}
          align="end"
          height="layer"
          open={editing}
          onOpenChange={(next) => (next ? setEditing(true) : close())}
          trigger={(isOpen, toggle) => (
            <SettingPencil ref={pencil} label={label} aria-expanded={isOpen} onClick={toggle} />
          )}
        >
          {editing && kind && (
            <NodeSettingEditor
              kind={kind}
              setting={setting}
              held={held}
              inForce={inForce}
              onAdd={(value) => {
                onStage(stage(staged, path, value, file));
                close();
              }}
              onClose={close}
            />
          )}
        </Popover>
      </>
    );
  }
  const now = <InForce path={path} inForce={inForce} file={file} />;
  return (
    <SetRow
      label={label}
      settingKey={path}
      value={
        changes ? (
          <span className="setting-value">
            <span>{held === null ? "Default" : settingWords(path, held)}</span>
            <span className="t-caption">was {now}</span>
          </span>
        ) : (
          now
        )
      }
      from={changes ? "Not made yet" : sourceWords(inForce)}
      changed={changes}
      held={why}
      control={actions}
    />
  );
}

/** What a setting comes to on the node, with the variable that the file names for it. */
function InForce({
  path,
  inForce,
  file,
}: {
  path: string;
  inForce: NodeSettingInForce | undefined;
  file: unknown;
}) {
  const names = typeof file === "string" && carriesReference(file) && (
    <InlineCode>{file}</InlineCode>
  );
  // A CREDENTIAL IS SHOWN BY ITS VARIABLE ALONE: what that holds is never sent.
  if (names && inForce?.value === REDACTED) return names;
  // WHAT THE FILE ASKS FOR COUNTS FOR NOTHING where the whole fleet has another value set.
  const unmet = inForce?.from === FLEET && file !== undefined && !holds(file, inForce.value);
  return (
    <span className="setting-value">
      <span>{settingWords(path, inForce?.value)}</span>
      {names && <span className="t-caption">{names}</span>}
      {unmet && !names && (
        <span className="t-caption">this node’s file asks for {settingWords(path, file)}</span>
      )}
    </span>
  );
}
