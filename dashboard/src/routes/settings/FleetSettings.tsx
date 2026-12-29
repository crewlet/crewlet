/**
 * Settings › Nodes › Settings for all nodes: what the whole fleet has one
 * value of, how far it has come to that, and where it is changed.
 *
 * EACH IS CHANGED ON ITS OWN, where it is read: no node restarts for one, so
 * there is nothing to put together first, as on a node's own page
 * (`NodeSettings`). It is looked at before it is made (`FleetSettingReview`).
 * WHERE THE COMPANY'S FILES ARE IS ONE ROW, though several settings say it: no
 * one of them can be changed on its own.
 *
 * WHAT IT LAST SAID STAYS ON SCREEN while it can't be read.
 */

import {
  Callout,
  Card,
  PageNote,
  Popover,
  returnFocus,
  SettingsTable,
  Skeleton,
} from "@crewlethq/ui";
import { useCallback, useEffect, useRef, useState } from "react";
import { href, useRoute } from "~/app/router.tsx";
import { usePublishFleet } from "~/app/Shell.tsx";
import { AgoTime } from "~/components/AgoTime.tsx";
import { QueryState } from "~/components/common.tsx";
import { SettingPencil } from "~/components/SettingEditor.tsx";
import type { FleetSetting, FleetSettings, FleetSettingsSet } from "~/contract/nodeSettings.ts";
import { calledAuthor } from "~/lib/attribution.ts";
import { FILES_AT, filesStanding, ofFiles } from "~/lib/fleetFiles.ts";
import { fleetSettingStanding, onItsWay, type FleetSettingStanding } from "~/lib/fleetSettings.ts";
import { FLEET_SETTING_AT } from "~/lib/fleetSettingsLink.ts";
import { settingKind } from "~/lib/nodeSettingChange.ts";
import { settingCards, settingLabel } from "~/lib/nodeSettings.ts";
import { refusalText } from "~/lib/refusal.ts";
import { reveal } from "~/lib/scroller.ts";
import { useRest } from "~/lib/useRest.ts";
import { rest } from "~/protocol/index.ts";
import { marked } from "~/ui/Problems.tsx";
import { FleetSettingReview } from "./FleetSettingReview.tsx";
import { FleetSettingAlarms } from "./NodeAlarms.tsx";
import { NodeSettingEditor } from "./NodeSettingEditor.tsx";
import { FLEET_POLL_MS, UNDER_WAY_POLL_MS, useFleet } from "./useFleet.ts";

/** An answer that says what is set. */
type Said = FleetSettings & { fleet: FleetSettingsSet };

const says = (answer: FleetSettings | null): answer is Said => Boolean(answer?.fleet);

/** What the fleet has set, as it was last read, and why it can't be read just now. */
function useFleetSettings() {
  const [last, setLast] = useState<Said | null>(null);
  const moving = last?.settings.some((s) => s.fleet && onItsWay(s.fleet)) ?? false;
  const read = useRest(
    "the settings of the whole fleet",
    (signal) => rest.get("/fleet/settings?class=fleet", signal) as Promise<FleetSettings>,
    { pollMs: moving ? UNDER_WAY_POLL_MS : FLEET_POLL_MS },
  );
  if (says(read.data) && read.data !== last) setLast(read.data);
  const unread = read.error ? refusalText(read.error) : (read.data?.fleet_error ?? "");
  return { ...read, last, unread };
}

export function FleetSettingsView() {
  const fleet = useFleet();
  usePublishFleet(fleet.data);
  const { last, unread, error, loading, reload } = useFleetSettings();
  const reread = useCallback(() => reload({ quiet: true }), [reload]);
  const [change, setChange] = useState<{ path: string; value: unknown } | null>(null);
  const changed = last?.settings.find((s) => s.path === change?.path);
  useBroughtIntoView(last !== null);
  return (
    <>
      <PageNote>
        What all nodes have one value of. No node restarts for a change of these: the nodes come to
        it while the company works.
      </PageNote>
      {fleet.data && <FleetSettingAlarms answer={fleet.data} />}
      {unread && !error?.unauthorized && (
        <Callout variant="warning" role="status">
          <span>
            {unread} {last && "These are the settings as they were last read."}
          </span>
        </Callout>
      )}
      {last ? (
        <Cards said={last} unread={unread} onChange={(path, value) => setChange({ path, value })} />
      ) : (
        (!unread || error?.unauthorized) && (
          <QueryState
            error={error ? "unauthorized" : null}
            refusal={error?.refusal ?? null}
            loading={loading}
            placeholder={<Skeleton variant="text" rows={8} label="Loading the settings" />}
          />
        )
      )}
      {last && change && changed && (
        <FleetSettingReview
          setting={changed}
          value={change.value}
          tag={last.fleet.tag}
          reread={reread}
          onMade={() => {
            setChange(null);
            void reread();
          }}
          onClose={() => setChange(null)}
        />
      )}
    </>
  );
}

const pencilID = (path: string) => `fleet-setting-${path}`;

/** Brings the setting that a link names into view, once each time somebody arrives by one. */
function useBroughtIntoView(drawn: boolean) {
  const route = useRoute();
  const at = route.query.get(FLEET_SETTING_AT);
  const brought = useRef("");
  useEffect(() => {
    if (!at || !drawn || brought.current === route.hash) return;
    brought.current = route.hash;
    reveal(document.getElementById(pencilID(at)), { focus: true });
  }, [at, drawn, route.hash]);
}

function Cards({
  said,
  unread,
  onChange,
}: {
  said: Said;
  /** Why they can't be read just now, "" where they can. */
  unread: string;
  onChange: (path: string, value: unknown) => void;
}) {
  const settings = new Map(said.settings.map((s) => [s.path, s]));
  const { by, at } = said.fleet;
  const rows = [...settings.keys()].filter((path) => path === FILES_AT || !ofFiles(path));
  const held = unread ? "What is set can’t be read just now." : undefined;
  return (
    <>
      {settingCards(rows).map((card) => (
        <Card key={card.key} padding="none">
          <Card.Header count={card.paths.length}>
            <Card.Title id={`fleet-settings-${card.key}`}>{card.title}</Card.Title>
          </Card.Header>
          <SettingsTable aria-labelledby={`fleet-settings-${card.key}`}>
            {card.paths.map((path) =>
              path === FILES_AT ? (
                <FilesRow
                  key={path}
                  stands={filesStanding(said.files)}
                  set={(settings.get(path)!.fleet?.value ?? null) !== null}
                  held={held}
                />
              ) : (
                <Row
                  key={path}
                  setting={settings.get(path)!}
                  held={held}
                  onChange={(value) => onChange(path, value)}
                />
              ),
            )}
          </SettingsTable>
        </Card>
      ))}
      {at && (
        <p className="t-caption muted">
          {calledAuthor(by)} last changed these <AgoTime value={at} />. The{" "}
          <a className="t-link prose-link" href={href(["settings", "audit"])}>
            Audit log
          </a>{" "}
          has every change.
        </p>
      )}
    </>
  );
}

/** Where the company's files are, by all the settings that say so. */
function FilesRow({
  stands,
  set,
  held,
}: {
  stands: FleetSettingStanding;
  /** The fleet is told where they are to be. */
  set: boolean;
  held: string | undefined;
}) {
  const label = settingLabel(FILES_AT);
  return (
    <SettingsTable.Row
      label={label}
      settingKey={FILES_AT}
      source={set ? "Set for all nodes" : "Not set"}
      changed={set}
      actions={
        <SettingPencil
          id={pencilID(FILES_AT)}
          label={label}
          held={held ?? "Several settings say this together: crewlet fleet set changes them."}
        />
      }
    >
      <Standing stands={stands} />
    </SettingsTable.Row>
  );
}

function Standing({ stands }: { stands: FleetSettingStanding | undefined }) {
  return (
    <span className="setting-value">
      <span>{stands ? stands.value : "Not known yet"}</span>
      {stands?.far && (
        <span className={stands.stuck ? "t-caption setting-value-stuck" : "t-caption"}>
          {marked(stands.far, "inherit")}
        </span>
      )}
    </span>
  );
}

/** One of them: what it is to be, how far the fleet is from that, and its editor. */
function Row({
  setting,
  held,
  onChange,
}: {
  setting: FleetSetting;
  /** Why it can't be changed just now, undefined where it can. */
  held: string | undefined;
  onChange: (value: unknown) => void;
}) {
  const { path, fleet } = setting;
  const pencil = useRef<HTMLButtonElement>(null);
  const [editing, setEditing] = useState(false);
  const label = settingLabel(path);
  const set = fleet?.value ?? undefined;
  const kind = settingKind(setting, set);
  const stands = fleet && fleetSettingStanding(path, fleet);

  function close() {
    setEditing(false);
    queueMicrotask(() => returnFocus(pencil.current));
  }

  return (
    <SettingsTable.Row
      label={label}
      settingKey={path}
      source={set === undefined ? "Not set" : "Set for all nodes"}
      changed={set !== undefined}
      actions={
        <Popover
          label={label}
          align="end"
          height="layer"
          open={editing}
          onOpenChange={(next) => (next ? setEditing(true) : close())}
          trigger={(isOpen, toggle) => (
            <SettingPencil
              ref={pencil}
              id={pencilID(path)}
              label={label}
              held={held}
              aria-expanded={isOpen}
              onClick={toggle}
            />
          )}
        >
          {editing && kind && (
            <NodeSettingEditor
              kind={kind}
              setting={setting}
              held={set}
              // WHERE NOBODY SET IT an empty field stands for what the streams have.
              inForce={{ path, value: fleet?.is ?? undefined, from: "default" }}
              saveLabel="Review change"
              onAdd={(value) => {
                setEditing(false);
                onChange(value);
              }}
              onClose={close}
            />
          )}
        </Popover>
      }
    >
      <Standing stands={stands} />
    </SettingsTable.Row>
  );
}
