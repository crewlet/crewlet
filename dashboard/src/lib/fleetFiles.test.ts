/** Where the company's files are, in the words of the one row that all their settings have. */

import { expect, test } from "vitest";
import type { FilesSaid } from "~/contract/nodeSettings.ts";
import { FILES_AT, filesStanding, ofFiles } from "./fleetFiles.ts";
import { fmtMinute } from "./format.ts";

const BUCKET = "s3:https://s3.example.com/acme/";
const INTO = "S3 bucket https://s3.example.com/acme/";
const INSIDE = "Inside the fleet, copied like the rest of its data";
const none = { count: 0, first: [] };
const left = { bytes: 12 * 1024 ** 3, from: "2026-12-25T12:00:00Z", waits: "" };

type Walk = NonNullable<FilesSaid["pass"]>;

const walk = (held: number, copied: number, over: Partial<Walk> = {}): Walk => ({
  held: { files: held, bytes: held },
  copied: { files: copied, bytes: copied },
  damaged: none,
  failed: none,
  lost: none,
  ended: null,
  ...over,
});

/** The files of a company of 3,400 that are where they are to be, but for what `over` says. */
const files = (over: Partial<FilesSaid> = {}): FilesSaid => ({
  in: "nats",
  also: [],
  next: "",
  given_up: [],
  count: { files: 3_400, bytes: 12, at: "2026-12-24T12:00:00Z" },
  met: true,
  since: null,
  waits: "",
  goes_by: false,
  pass: null,
  emptying: null,
  ...over,
});

const moving = (over: Partial<FilesSaid> = {}) =>
  files({ in: BUCKET, also: ["nats"], met: false, since: "2026-12-24T12:00:00Z", ...over });

// NOTHING IS SAID BESIDE THE STORE WHILE ALL IS WELL, and what somebody may have to see to is drawn
// as that.
// Mutations: name the store that they are to go to for the one that they are in; leave out what they
// wait for, or what was lost; count a damaged one as not looked at; say that more were looked at than
// there are; take what is over by itself for a trouble; say nothing of one that somebody gave up, or
// of what is still where they were; or say that while they aren't where they are to be yet.
test.each<[string, FilesSaid | null, string, string, boolean]>([
  ["not read", null, "Not known yet", "", false],
  ["nowhere yet", files({ in: "", met: false }), "Not known yet", "", false],
  ["on the broker", files(), INSIDE, "", false],
  ["in a bucket", files({ in: BUCKET }), INTO, "", false],
  [
    "to go to a bucket",
    files({ next: BUCKET, met: false }),
    INSIDE,
    `to go to ${INTO} once every node can use it`,
    false,
  ],
  [
    "to go back, kept by a node",
    files({ in: BUCKET, next: "nats", met: false, waits: "`node-c` is away" }),
    INTO,
    "to go to the fleet’s own store once every node can use it: `node-c` is away",
    true,
  ],
  [
    "taken up by nobody",
    files({ met: false, waits: "no node has taken this up yet", goes_by: true }),
    INSIDE,
    "no node has taken this up yet",
    false,
  ],
  ["on their way", moving(), INTO, "the older files are copied there", false],
  [
    "a third there",
    moving({ pass: walk(1_000, 130, { damaged: { count: 3, first: ["ENG/a"] } }) }),
    INTO,
    "the older files are copied there, and about 1,133 of 3,400 files looked at",
    false,
  ],
  [
    "all there, and more than were counted",
    moving({ pass: walk(3_400, 7), waits: "an upload is still going", goes_by: true }),
    INTO,
    "the older files are copied there, and about 3,407 of 3,407 files looked at: an upload is still going",
    false,
  ],
  [
    "going on without a store that is gone",
    moving({ given_up: ["nats"], pass: walk(1_000, 133) }),
    INTO,
    "the older files are copied there but for what the fleet’s own store doesn’t give back, and about 1,133 of 3,400 files looked at",
    false,
  ],
  [
    "there, but for one that no store had",
    files({ in: BUCKET, pass: walk(9, 0, { lost: { count: 1, first: ["ENG/a"] } }) }),
    INTO,
    "no store had 1 file any more",
    true,
  ],
  [
    "there, with what they left still where they were",
    files({ in: BUCKET, emptying: left }),
    INTO,
    `what they left in the fleet’s own store (12 GiB) is deleted after ${fmtMinute(left.from)}`,
    false,
  ],
  [
    "there but for one, and what they left stays",
    files({
      in: BUCKET,
      emptying: { ...left, waits: "1 upload into it hasn't ended yet" },
      pass: walk(9, 0, { lost: { count: 1, first: ["ENG/a"] } }),
    }),
    INTO,
    "no store had 1 file any more, and what they left in the fleet’s own store (12 GiB) stays for now: 1 upload into it hasn't ended yet",
    true,
  ],
  [
    "to go back to what they left",
    files({ in: BUCKET, met: false, emptying: left, waits: "it is emptied first", goes_by: true }),
    INTO,
    "it is emptied first",
    false,
  ],
])("files %s", (_, said, value, far, stuck) => {
  expect(filesStanding(said)).toEqual({ value, far, stuck });
});

// Mutation: take the room on the broker for one of them.
test("which settings say where the files are", () => {
  const paths = [FILES_AT, "store.objects.s3.bucket", "store.objects.nats_max_bytes", "store.path"];
  expect(paths.filter(ofFiles)).toEqual([FILES_AT, "store.objects.s3.bucket"]);
});
