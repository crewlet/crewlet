/** How a setting that all nodes have one value of stands, in the words of its row. */

import { expect, test } from "vitest";
import type { FleetSettingSaid } from "~/contract/nodeSettings.ts";
import { fleetSettingStanding, onItsWay } from "./fleetSettings.ts";
import { fleetSettingsLink } from "./fleetSettingsLink.ts";

const GIB = 1024 ** 3;
const COPIES = "stream.replicas";
const SIZE = "stream.pages_log_max_bytes";

/** Three copies, set and there in all seventeen streams, but for what `over` says. */
const stands = (over: Partial<FleetSettingSaid> = {}): FleetSettingSaid => ({
  value: 3,
  looked: true,
  is: 3,
  streams: 17,
  done: 17,
  met: true,
  since: null,
  waits: "",
  holds_more: false,
  ...over,
});

/** The same on its way from one copy, four streams along. */
const moving = (over: Partial<FleetSettingSaid> = {}) =>
  stands({ is: 1, done: 4, met: false, since: "2026-12-24T12:00:00Z", ...over });

const WAITS = "node-b is not connected";
const FULL = '"CREWLET_PAGES_LOG" holds too much';

// NOTHING IS SAID OF ONE THAT IS AS IT SHOULD BE, and it is a trouble only while somebody may have to
// do something: not while a node has yet to begin with it, or a log to hold less.
// Mutations: say of one that nobody set that it is set; leave out that streams differ, or what one
// waits for; take either of those two for a trouble.
test.each<[string, string, FleetSettingSaid, string, string, boolean]>([
  ["set and there", COPIES, stands(), "3", "", false],
  [
    "set, and no stream has it",
    COPIES,
    stands({ is: null, streams: 0, done: 0 }),
    "3",
    "no stream has it yet",
    false,
  ],
  ["set by nobody", COPIES, stands({ value: null }), "3", "", false],
  [
    "set by nobody, and the streams differ",
    COPIES,
    stands({ value: null, is: 1, done: 3 }),
    "1",
    "in 3 of 17 streams, more in the others",
    false,
  ],
  [
    "set by nobody, for no stream",
    SIZE,
    stands({ value: null, is: null, streams: 0, done: 0 }),
    "No stream has it",
    "",
    false,
  ],
  [
    "set by nobody, and not looked at",
    COPIES,
    stands({ value: null, looked: false, is: null, streams: 0, done: 0 }),
    "Not known yet",
    "",
    false,
  ],
  ["set, and no node has begun", COPIES, moving({ since: null }), "3", "on its way", false],
  [
    "set, and no node takes it up",
    COPIES,
    moving({ since: null, waits: WAITS }),
    "3",
    WAITS,
    false,
  ],
  ["on its way", COPIES, moving(), "3", "on its way: 4 of 17 streams have it", false],
  [
    "on its way, one along",
    COPIES,
    moving({ done: 1 }),
    "3",
    "on its way: 1 of 17 streams has it",
    false,
  ],
  [
    "on its way in its one stream",
    SIZE,
    moving({ value: 16 * GIB, is: 8 * GIB, streams: 1, done: 0 }),
    "16 GiB",
    "on its way from 8 GiB",
    false,
  ],
  [
    "on its way in a stream nobody has read",
    SIZE,
    moving({ value: 16 * GIB, is: null, streams: 1, done: 0 }),
    "16 GiB",
    "on its way",
    false,
  ],
  [
    "kept from some",
    COPIES,
    moving({ waits: WAITS }),
    "3",
    `4 of 17 streams have it: ${WAITS}`,
    true,
  ],
  [
    "kept from its one stream",
    SIZE,
    moving({ value: 16 * GIB, is: 8 * GIB, streams: 1, done: 0, waits: WAITS }),
    "16 GiB",
    `still 8 GiB: ${WAITS}`,
    true,
  ],
  [
    "kept from a stream nobody has read",
    SIZE,
    moving({ value: 16 * GIB, is: null, streams: 1, done: 0, waits: WAITS }),
    "16 GiB",
    `not yet: ${WAITS}`,
    true,
  ],
  [
    "waiting to hold less",
    SIZE,
    moving({ value: 2 * GIB, is: 8 * GIB, streams: 1, done: 0, waits: FULL, holds_more: true }),
    "2 GiB",
    `still 8 GiB: ${FULL}`,
    false,
  ],
])("one %s", (_, path, said, value, far, stuck) => {
  expect(fleetSettingStanding(path, said)).toEqual({ value, far, stuck });
});

// ONE THAT WAITS FOR SOMETHING isn't looked at every second for that.
// Mutations: take one that waits for moving; or one that no node has begun with for standing still.
test("one is worth looking at again soon while it moves by itself", () => {
  expect(
    [
      stands(),
      moving(),
      moving({ waits: WAITS }),
      moving({ since: null }),
      moving({ since: null, waits: WAITS }),
    ].map(onItsWay),
  ).toEqual([false, true, false, true, true]);
});

test("a link leads to the view of all of them, or to one there", () => {
  const path = ["settings", "nodes"];
  expect(fleetSettingsLink()).toEqual({ path, query: { view: "settings" } });
  expect(fleetSettingsLink(SIZE)).toEqual({ path, query: { view: "settings", at: SIZE } });
});
