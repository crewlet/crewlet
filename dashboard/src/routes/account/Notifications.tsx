/**
 * The Account page's Notifications card: whether this browser tells its reader
 * what waits for them while they are away from the dashboard, what it tells, and
 * every browser that does.
 *
 * # The switch is this browser's
 *
 * Notifications belong to a browser rather than to a person: each has its own
 * permission, its own push service and its own choice of what to be told, and only
 * the browser itself can be turned on. So the switch and the choice are this
 * browser's, and another is in the list, where it can only be removed.
 *
 * # One sentence says why it can't be turned on
 *
 * The first thing in the way is said and nothing after it: an engine without an
 * https address sends none to any browser, whatever this one is allowed.
 *
 * # What waited for is what is said
 *
 * The browser asks its reader, its push service answers for the address it
 * gave, the engine asks for a proof that has aged, and then the first message
 * goes out. Each can come to nothing on its own, and each is said as itself.
 */

import { useState } from "react";
import {
  Button,
  Callout,
  Card,
  Checkbox,
  CheckboxGroup,
  Switch,
  TableDateCell,
  TableTextCell,
  Tag,
  useToast,
} from "@crewlethq/ui";
import { BellGlyph } from "@crewlethq/icons/glyphs";
import { DataGrid } from "~/app/frame/DataGrid.tsx";
import { QueryState } from "~/components/common.tsx";
import { PUSH_GROUPS, type PushDevice } from "~/contract/push.ts";
import { ADMIN, holds } from "~/lib/access.ts";
import { useSectionArrival } from "~/lib/arrival.ts";
import { useNow } from "~/lib/clock.ts";
import { NOTIFICATIONS_SECTION, pushMarker, usePushMarker, type PushGroup } from "~/lib/push.ts";
import {
  choose,
  NoPushService,
  pushSupport,
  turnOff,
  turnOn,
  type PushSupport,
} from "~/lib/pushDevice.ts";
import { refusalText } from "~/lib/refusal.ts";
import { useRest } from "~/lib/useRest.ts";
import { useSlowRead } from "~/lib/useSlowRead.ts";
import { deviceOf } from "~/lib/userAgent.ts";
import { andList } from "~/lib/words.ts";
import { auth, type SessionAnswer } from "~/protocol/index.ts";

/** What each group is called, and what it tells. */
const GROUP_WORDS: Record<PushGroup, { label: string; tells: string }> = {
  needs_you: {
    label: "What needs you",
    tells: "Questions and approvals, work handed to you, and reviews asked of you.",
  },
  messages: {
    label: "Messages",
    tells: "Chat that waits for you, mentions, answers and replies.",
  },
  finished: {
    label: "Finished work",
    tells: "Work you asked for, own or wrote, once it ends.",
  },
};

/** What a browser starts with: what waits on its reader. Finished work asks nothing of them. */
const FIRST_GROUPS: readonly PushGroup[] = ["needs_you", "messages"];

/** What stands between this browser and its notifications, and what to do about it. */
const IN_THE_WAY: Record<Exclude<PushSupport, "ready">, string> = {
  app: "The Crewlet app’s own window gets no notifications. Open the dashboard in a browser to turn them on there.",
  insecure:
    "Browsers give notifications to https pages only. Open the dashboard at its https address.",
  home_screen:
    "An iPhone or iPad gives notifications to apps on its Home Screen. Choose Share, then Add to Home Screen, and open Crewlet from there.",
  unsupported:
    "This browser has no notifications for web pages. Open the dashboard in another one.",
  blocked:
    "Your browser blocks notifications from this page. Allow them in its settings for this site.",
};

/** What a press that turned nothing on came to. */
const CAME_TO = {
  blocked: IN_THE_WAY.blocked,
  unanswered: "Your browser needs your permission. Turn them on again and choose Allow.",
  refused: "This browser’s push service refused the first message, so nothing was turned on.",
  not_kept: "This browser wasn’t kept. Turn them on again.",
} as const;

/** What a changed choice came to in a browser its reader removed from another one. */
const REMOVED =
  "This browser was removed from your list. Turn notifications on again to get them here.";

/** On, with no first message to show for it: nothing says yet that one arrives here. */
const UNREACHED =
  "Notifications are on, but the first one didn’t go through. Turn them off and on again if none arrive.";

export function Notifications({
  session,
  onChanged,
}: {
  session: SessionAnswer;
  /** Turning them on may have asked for a proof, which gives this browser a new session. */
  onChanged: () => void;
}) {
  const now = useNow();
  const toast = useToast();
  const marker = usePushMarker();
  const { ref, arrived } = useSectionArrival(NOTIFICATIONS_SECTION);
  const read = useRest("/auth/push", (signal) => auth.pushDevices(signal), {
    refetchOnFocus: true,
  });
  // WHAT WAS ASKED FOR, drawn from the press to its answer. A press meanwhile is
  // ignored rather than the control disabled, which would drop its focus.
  const [asked, setAsked] = useState<readonly PushGroup[] | null>(null);
  const [removing, setRemoving] = useState("");

  const devices = read.data?.devices ?? [];
  const mine = marker?.person === session.person ? marker : null;
  const here = mine && !mine.ended && devices.some((d) => d.id === mine.device) ? mine : null;
  const groups = asked ?? here?.groups ?? [];
  const on = groups.length > 0;
  const first = mine?.groups ?? FIRST_GROUPS;
  // SAID ONCE IT TAKES LONG: the switch is drawn on from the press.
  const waiting = useSlowRead(asked !== null && asked.length > 0 && here === null);
  const support = pushSupport();
  // SAID WHETHER OR NOT IT IS ON: a browser that was turned on and is blocked
  // since shows nothing, and may still be turned off.
  const inTheWay =
    read.data && !read.data.available
      ? noAddress(holds(session.grants ?? [], ADMIN))
      : support === "ready"
        ? null
        : IN_THE_WAY[support];

  async function change(to: readonly PushGroup[], act: () => Promise<string | null>) {
    if (asked !== null) return;
    setAsked(to);
    try {
      const said = await act();
      if (said !== null) toast.failed(said);
    } catch (err) {
      toast.failed(
        err instanceof NoPushService
          ? "This browser’s push service didn’t answer. It may be turned off in the browser’s settings."
          : `Your notifications weren’t changed. ${refusalText(err)}`,
      );
    }
    await read.reload({ quiet: true });
    setAsked(null);
  }

  const turnedOn = async () => {
    try {
      const came = await turnOn(session.person, first);
      if (came.on) return came.reached ? null : UNREACHED;
      // THE NOTICE SAYS A REFUSAL THE BROWSER KEEPS; one it does not is said here.
      return came.off === "blocked" && pushSupport() === "blocked" ? null : CAME_TO[came.off];
    } finally {
      onChanged();
    }
  };
  const turnedOff = async () => {
    await turnOff();
    return null;
  };
  const turn = (to: boolean) => (to ? change(first, turnedOn) : change([], turnedOff));

  // THE LAST ONE UNTICKED TURNS THIS BROWSER OFF: one that is told nothing is off.
  const tell = (group: PushGroup, ticked: boolean) => {
    const to = PUSH_GROUPS.filter((g) => (g === group ? ticked : groups.includes(g)));
    if (to.length === 0) return turn(false);
    // AND SO DOES THE NOTICE one whose sign-in ended.
    return change(to, async () => ((await choose(to)) || pushMarker()?.ended ? null : REMOVED));
  };

  async function remove(device: PushDevice) {
    setRemoving(device.id);
    try {
      await auth.removePushDevice(device.id);
    } catch (err) {
      toast.failed(`That browser wasn’t removed. ${refusalText(err)}`);
    }
    await read.reload({ quiet: true });
    setRemoving("");
  }

  return (
    <div ref={ref} tabIndex={-1}>
      <Card as="section" padding="none" selected={arrived}>
        <Card.Header icon={<BellGlyph size="sm" />}>
          <Card.Title>Notifications</Card.Title>
        </Card.Header>
        <QueryState
          error={read.code}
          refusal={read.refusal}
          detail={read.error?.detail || undefined}
          loading={read.loading && !read.data}
        >
          <Card.Body padding="md" className="col gap-3">
            <Switch
              framed
              label="Notifications in this browser"
              description="Tells you here when something waits for you and you aren’t using Crewlet."
              checked={on}
              disabledReason={on ? undefined : (inTheWay ?? undefined)}
              onCheckedChange={(to) => void turn(to)}
            />
            {inTheWay !== null ? (
              <Callout variant={on ? "warning" : "info"}>{inTheWay}</Callout>
            ) : waiting ? (
              <Callout variant="info">
                They aren’t on yet. If your browser asks, choose Allow. Its push service can then
                take a minute.
              </Callout>
            ) : (
              mine?.ended &&
              !on && (
                <Callout variant="warning" title="Notifications stopped in this browser">
                  The sign-in they were turned on with has ended. Turn them on again.
                </Callout>
              )
            )}
            {here !== null && on && (
              <CheckboxGroup legend="What you’re told here">
                {PUSH_GROUPS.map((group) => (
                  <Checkbox
                    key={group}
                    label={GROUP_WORDS[group].label}
                    description={GROUP_WORDS[group].tells}
                    checked={groups.includes(group)}
                    onCheckedChange={(ticked) => void tell(group, ticked)}
                  />
                ))}
              </CheckboxGroup>
            )}
          </Card.Body>
          {devices.length > 0 && (
            <DataGrid<PushDevice>
              name="notified"
              aria-label="Browsers you get notifications in"
              rows={devices}
              rowKey={(d) => d.id}
              defaultSort="-seen"
              columns={[
                {
                  key: "browser",
                  header: "Browser",
                  sortValue: (d) => deviceOf(d.user_agent),
                  cell: (d) => (
                    <TableTextCell>{deviceOf(d.user_agent) || "Unknown browser"}</TableTextCell>
                  ),
                },
                {
                  key: "told",
                  header: "Tells you",
                  drop: 1,
                  cell: (d) => <TableTextCell>{tells(d)}</TableTextCell>,
                },
                {
                  key: "seen",
                  align: "right",
                  header: "Last opened",
                  shrink: true,
                  sortValue: (d) => d.seen_at,
                  cell: (d) => <TableDateCell value={d.seen_at} now={now} />,
                },
                {
                  key: "remove",
                  header: "",
                  action: true,
                  shrink: true,
                  cell: (d) =>
                    d.id === here?.device ? (
                      <Tag size="sm" variant="success">
                        This browser
                      </Tag>
                    ) : (
                      <Button
                        size="small"
                        variant="ghost"
                        disabled={removing === d.id}
                        aria-label={`Stop notifications in ${deviceOf(d.user_agent) || "that browser"}`}
                        onClick={() => void remove(d)}
                      >
                        {removing === d.id ? "Removing" : "Remove"}
                      </Button>
                    ),
                },
              ]}
            />
          )}
        </QueryState>
      </Card>
    </div>
  );
}

/** An engine that sends none, as the one who can change it is told, and as anybody else is. */
function noAddress(admin: boolean): string {
  return admin
    ? "This engine has no https address of its own, so it can’t send notifications. Its operator sets it as api.external_url."
    : "Crewlet can’t send notifications here until an admin gives it an https address.";
}

/** What a browser tells, in the order it is offered; all of it in one word, which a phone shows whole. */
function tells(device: PushDevice): string {
  const told = PUSH_GROUPS.filter((g) => device.groups.includes(g));
  if (told.length === PUSH_GROUPS.length) return "Everything";
  return andList(told.map((g) => GROUP_WORDS[g].label));
}
