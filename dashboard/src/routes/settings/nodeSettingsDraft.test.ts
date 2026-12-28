/** The changes of a node's settings as Ask Crewlet reads them, and what it can add to them. */

import { expect, test } from "vitest";
import { draftSnapshot, parseDraftChange } from "~/app/assistant/draft.ts";
import { ASSISTANT_PAGE_KEY_PATTERN } from "~/contract/assistant.ts";
import type { Staged } from "~/lib/nodeSettingChange.ts";
import { SETTING_GROUPS } from "~/lib/nodeSettings.ts";
import { heldWrite } from "~/test/drafts.ts";
import { NODE_SETTINGS_HELP, nodeSettingsDraft } from "./nodeSettingsDraft.ts";
import { core1, NODE, SETTINGS } from "./nodeSettingsFixtures.ts";

/** What core-1's page tells of `staged`, over a file that can't be changed where `closed` says why. */
function draftOf(staged: Staged = {}, closed = "") {
  const says = core1();
  return nodeSettingsDraft(staged, heldWrite(), {
    says,
    settings: new Map(SETTINGS.map((s) => [s.path, s])),
    inForce: new Map(says.effective.map((s) => [s.path, s])),
    paths: SETTINGS.map((s) => s.path),
    closed,
  });
}

const field = (path: string, staged?: Staged, closed?: string) =>
  draftSnapshot(draftOf(staged, closed)).fields.find((f) => f.path === path);

/** The changes once Ask Crewlet has set `values`, or why it can't. */
function set(values: Record<string, unknown>, staged?: Staged): Staged | string {
  const change = parseDraftChange(draftOf(staged), { values });
  return change.ok ? change.value.next : change.reason;
}

// Mutations: leave out the default, or what the setting takes; read a list as one text.
test("each setting is read as its panel has it typed, with what the node runs with", () => {
  expect(draftSnapshot(draftOf())).toMatchObject({
    kind: "client",
    id: NODE,
    revision: "t1",
    help: NODE_SETTINGS_HELP,
    more: 0,
  });
  expect(field("node.max_concurrent")).toEqual({
    path: "node.max_concurrent",
    label: "Turns at once",
    kind: "text",
    value: "4",
    hint: "Now 4. A number: 1 to 100.",
    editable: true,
  });
  for (const [path, value, hint] of [
    ["node.roles", "data\nseats", "Now data, seats. Each is one of data, ingress, seats."],
    ["node.labels", "zone=eu", "Now zone=eu. Each is written as name=value."],
    ["logging.stderr", "", "Now On, the default. true or false."],
    ["backup.interval", "", "Now 6 hours, the default. A length of time, such as 90s, 30m or 12h."],
    [
      "stream.store_max_bytes",
      "",
      "Now 10 GiB, the default. A size, such as 10 GiB: 6 GiB or more.",
    ],
  ] as const) {
    expect(field(path), path).toMatchObject({ value, hint, editable: true });
  }
});

// WHAT THE PAGE CONTEXT HAS NO ROOM FOR IS LEFT OUT FROM THE END.
// Mutations: keep the page's order, in which a change can come last; read a size in bytes.
test("the changes not made yet come first, and say that they are", () => {
  const staged: Staged = { "stream.store_max_bytes": 20 * 1024 ** 3, "node.labels": null };
  const { fields } = draftSnapshot(draftOf(staged));
  expect(fields.map((f) => f.path).slice(0, 3)).toEqual([...Object.keys(staged), "node.id"]);
  expect(fields).toHaveLength(SETTINGS.length);
  expect(field("stream.store_max_bytes", staged)).toMatchObject({
    value: "20 GiB",
    hint: expect.stringMatching(/^Not made yet. Now 10 GiB, the default/),
  });
  expect(field("node.labels", staged)).toMatchObject({
    value: "",
    hint: expect.stringMatching(/^Not made yet. Now zone=eu/),
  });
});

// Mutations: take a value as the text it is; keep a change back to what the file has.
test("a value is taken as its panel takes one, and nothing for one takes it out of the file", () => {
  expect(
    set({
      "node.max_concurrent": "8",
      "node.roles": ["data"],
      "node.labels": ["zone=us", "disk=fast"],
      "logging.stderr": "false",
      "stream.store_max_bytes": "20 GiB",
      "backup.interval": "90m",
    }),
  ).toEqual({
    "node.max_concurrent": 8,
    "node.roles": ["data"],
    "node.labels": { zone: "us", disk: "fast" },
    "logging.stderr": false,
    "stream.store_max_bytes": 20 * 1024 ** 3,
    "backup.interval": "90m",
  });
  expect(set({ "node.max_concurrent": "" })).toEqual({ "node.max_concurrent": null });
  expect(set({ "node.max_concurrent": "4" }, { "node.max_concurrent": 8 })).toStrictEqual({});
});

test("a change is shown from what the setting is to what it is to be, and a default by what that is", () => {
  const change = parseDraftChange(draftOf(), {
    values: { "node.max_concurrent": "", "node.roles": ["data"], "backup.interval": "12h" },
  });
  expect(change.ok && change.value.rows).toEqual([
    { field: "Turns at once", current: "4", next: "Default" },
    {
      field: "Roles",
      current: "data; seats",
      next: "data",
      currentItems: ["data", "seats"],
      items: ["data"],
    },
    { field: "Time between backups", current: "Default (6 hours)", next: "12h" },
  ]);
});

test("a value that its panel would refuse is refused, by the setting's name", () => {
  for (const [path, value, reason] of [
    ["node.max_concurrent", "0", "Turns at once: It takes 1 to 100."],
    ["node.roles", ["cook"], "Roles: cook is none of data, ingress, seats."],
    ["node.labels", ["zone"], "Labels: Write zone as name=value."],
  ] as const) {
    expect(set({ [path]: value }), path).toBe(reason);
  }
});

// A CHANGE PUT ON THE PAGE is made in the name of the person who has the page open.
// Mutation: let it set whatever the page has a pencil for.
test("nothing is set that Ask Crewlet may not propose", () => {
  for (const [path, why] of [
    ["api.external_url", /Only a person changes it\.$/],
    ["node.id", /isn't changed in this file: docs\/.*#giving-a-node-another-id says how\.$/],
    ["stream.replicas", /isn't changed in this file: docs\/.*#settings-of-the-whole-fleet says/],
    ["platform_mail.key", /^Now set\. Only a person/],
    ["logging.level", /^Now debug, given by -log-level\. .*wins over the file\.$/],
  ] as const) {
    expect(field(path)?.hint, path).toMatch(why);
    expect(field(path)?.editable, path).toBeUndefined();
    expect(set({ [path]: "x" }), path).toMatch(/is not something Ask Crewlet can set here/);
  }
});

// Mutation: say what a credential's variable is called, or what stands for its value.
test("a credential is said to be set, and no more", () => {
  expect(field("platform_mail.key")).toMatchObject({ value: "", redacted: true });
  expect(JSON.stringify(draftSnapshot(draftOf()))).not.toMatch(/MAIL_KEY|__redacted__/);
});

// WHAT A VARIABLE HOLDS shows wherever the setting does, in a log or an address.
// Mutations: take one; refuse it where the person has it there already.
test("a variable is the person's to name", () => {
  const no = "naming a variable is the person's to do.";
  expect(set({ "backup.interval": "${EVERY}" })).toBe(`Time between backups: ${no}`);
  expect(set({ "node.labels": ["zone=${ZONE}"] })).toBe(`Labels: ${no}`);
  const theirs: Staged = { "node.labels": { zone: "${ZONE}" } };
  expect(set({ "node.labels": ["zone=${ZONE}", "disk=fast"] }, theirs)).toEqual({
    "node.labels": { zone: "${ZONE}", disk: "fast" },
  });
});

// Mutation: say it beside each of them, which the page context would then hold forty times.
test("a file that can't be changed is said once, and nothing in it is set", () => {
  const why = "The file isn't YAML.";
  const draft = draftSnapshot(draftOf({}, why));
  expect(draft.help).toMatch(/None can be changed now: The file isn't YAML\.$/);
  expect(draft.fields.filter((f) => f.editable || f.hint?.includes(why))).toEqual([]);
});

// ONE THAT THE PAGE CONTEXT HAS NO NAME FOR is left out of it without a word.
test("every setting has a path that the page context takes", () => {
  const paths = SETTING_GROUPS.flatMap((group) => Object.keys(group.labels));
  const taken = new RegExp(ASSISTANT_PAGE_KEY_PATTERN);
  expect(paths.filter((path) => !taken.test(path))).toEqual([]);
});
