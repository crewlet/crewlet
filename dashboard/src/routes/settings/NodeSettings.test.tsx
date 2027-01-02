/**
 * A node's settings on their page: what is shown of them, what can be changed and what says why it
 * can't, changes put together before any is made, and what became of the last one.
 */

import { act, cleanup, fireEvent, screen, waitFor, within } from "@testing-library/react";
import { afterEach, describe, expect, test, vi } from "vitest";
import type { NodeSettings } from "~/contract/nodeSettings.ts";
import { docsHref } from "~/lib/docsSite.ts";
import { fmtTime } from "~/lib/format.ts";
import { context, draftField, openFrame, setDraft } from "~/routes/artifacts/draftTesting.ts";
import { afterMicrotasks } from "~/test/settle.ts";
import { mountSettings } from "~/test/settingsScreen.tsx";
import { toastText } from "~/testing.tsx";
import { NodeSettingsScreen } from "./NodeSettings.tsx";
import {
  core1,
  fleetOf,
  lastChange,
  NODE,
  nodeEngine,
  restarting,
  SETTINGS,
  taken,
  told,
  type Reply,
} from "./nodeSettingsFixtures.ts";
import { UNDER_WAY_POLL_MS } from "./useFleet.ts";

afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.unstubAllGlobals();
  location.hash = "";
});

/** Opens core-1's settings over what it says each time it is asked. */
async function open(
  says: NodeSettings | Reply | (() => NodeSettings | Reply) = core1(),
  { replies = [], fleet = fleetOf, query = "" }: Partial<OpenOptions> = {},
) {
  const asked = nodeEngine(typeof says === "function" ? says : () => says, ...replies);
  mountSettings(
    <NodeSettingsScreen id={NODE} />,
    { fleet: () => fleet() },
    { hash: `#/settings/nodes/${NODE}/settings${query}` },
  );
  await afterMicrotasks();
  return asked;
}

interface OpenOptions {
  replies: Reply[];
  fleet: () => unknown;
  query: string;
}

const row = (label: string) => screen.getByRole("row", { name: new RegExp(`^${label}`) });
const rows = () => screen.getAllByRole("rowheader").map((cell) => cell.textContent);
const pencil = (label: string) =>
  within(row(label)).getByRole("button", { name: `Change ${label}` });

/** Presses `button`, and waits for what that sends for. */
async function press(button: HTMLElement) {
  fireEvent.click(button);
  await afterMicrotasks();
}

/** Types `value` for the setting called `label`, and adds that to the changes. */
async function type(label: string, value: string) {
  await press(pencil(label));
  const panel = screen.getByRole("dialog", { name: label });
  const field = within(panel).queryByRole("spinbutton") ?? within(panel).getByRole("textbox");
  fireEvent.change(field, { target: { value } });
  await press(within(panel).getByRole("button", { name: "Add change" }));
}

describe("the settings shown", () => {
  // Mutations: list every setting from the start, or leave one out that only a flag gives, or the
  // whole fleet.
  test("are those that somebody gave, and every one there is once that is asked for", async () => {
    await open();
    expect(rows()).toHaveLength(10);
    expect(screen.queryByRole("row", { name: /^Log to standard error/ })).toBeNull();
    expect(within(row("Log level")).getByText("Command line (-log-level)")).toBeDefined();
    expect(within(row("Copies of every stream")).getByText("Set for all nodes")).toBeDefined();
    await press(screen.getByRole("radio", { name: /^All settings/ }));
    expect(rows()).toHaveLength(SETTINGS.length);
    expect(within(row("Log to standard error")).getByText("Default")).toBeDefined();
  });

  // WHOEVER LOOKS FOR ONE doesn't know yet whether anybody gave it, or what it is called here.
  // Mutations: look among those shown alone, by the label alone, or for any of the words.
  test("are found among all of them, by name, by path and by what they do", async () => {
    await open();
    const search = screen.getByRole("searchbox");
    for (const [words, found] of [
      ["standard error", ["Log to standard error"]],
      ["backup.interval", ["Time between backups"]],
      ["runs one TIME", ["Turns at once"]],
    ] as const) {
      fireEvent.change(search, { target: { value: words } });
      await afterMicrotasks();
      expect(rows().map((name) => found.some((label) => name?.startsWith(label)))).toEqual([true]);
    }
    expect(screen.getByRole("radio", { name: /^All settings/ }).getAttribute("aria-checked")).toBe(
      "true",
    );
    fireEvent.change(search, { target: { value: "no such thing" } });
    await afterMicrotasks();
    expect(screen.getByText("No setting matches")).toBeDefined();
    await press(screen.getByRole("radio", { name: /^Set here/ }));
    expect(search).toHaveProperty("value", "");
    expect(rows()).toHaveLength(10);
  });

  // WHAT THE NODE RUNS WITH IS THE VALUE, and the name that the file has for it stands beside it. A
  // credential is never sent, so its name is all there is.
  // Mutations: show what the file says; say of a credential that it is hidden.
  test("say a variable by what it stands for, and a credential by its variable", async () => {
    await open();
    expect(within(row("API port")).getByText("8080")).toBeDefined();
    expect(within(row("API port")).getByText("${PORT}")).toBeDefined();
    expect(within(row("Mail hook’s key")).getByText("${MAIL_KEY}")).toBeDefined();
    expect(within(row("Mail hook’s key")).queryByText(/not shown/)).toBeNull();
  });

  // A NODE OF ANOTHER RELEASE may run with a setting that this one hasn't heard of.
  // Mutation: draw what the catalogue has alone.
  test("have those of a newer node on a card of their own, by path, with nothing to change them by", async () => {
    const says = core1();
    says.effective = [...says.effective, { path: "node.shoe_size", value: 43, from: "file" }];
    await open(says);
    const card = screen.getByRole("table", { name: "Other" });
    expect(within(card).getByText("43")).toBeDefined();
    expect(within(card).queryByRole("button", { name: /^Change/ })).toBeNull();
  });
});

describe("what can be changed", () => {
  // Mutations: let any of the four be typed; hold a pencil without a reason.
  test("is held with the reason where a change here would do nothing", async () => {
    await open();
    expect(pencil("Turns at once").getAttribute("aria-disabled")).not.toBe("true");
    for (const [label, reason] of [
      ["Log level", /-log-level on the command line .* wins over the file/],
      ["This node’s API tokens", /by command, or in the file itself/],
    ] as const) {
      const held = pencil(label);
      expect(held.getAttribute("aria-disabled"), label).toBe("true");
      fireEvent.focus(held);
      expect(
        document.getElementById(held.getAttribute("aria-describedby")!)?.textContent,
        label,
      ).toMatch(reason);
    }
    // ONE THAT TAKES MORE THAN A RESTART says how on a page of the docs, and one that all nodes have
    // one value of leads to where that is changed.
    for (const [label, link, to] of [
      [
        "Node id",
        /^How to change Node id/,
        docsHref("docs/guides/node-settings.md#giving-a-node-another-id"),
      ],
      [
        "Copies of every stream",
        "Change Copies of every stream for all nodes",
        "#/settings/nodes?view=settings&at=stream.replicas",
      ],
    ] as const) {
      const is = row(label);
      expect(within(is).queryByRole("button", { name: /^Change/ }), label).toBeNull();
      expect(within(is).getByRole("link", { name: link }).getAttribute("href"), label).toBe(to);
    }
  });

  // Mutations: say it where the file asks for the same; or where the file's is what is in force.
  test("says what the node's file asks for where all nodes have another value", async () => {
    const says = core1();
    says.settings = { ...says.settings, stream: { replicas: 1 } };
    await open(says);
    const asks = "this node’s file asks for 1";
    expect(within(row("Copies of every stream")).getByText(asks)).toBeDefined();
    cleanup();
    // NOT WHERE IT ASKS FOR WHAT THEY HAVE, and not where something of the node's own wins over it.
    for (const [from, value, replicas] of [
      ["fleet", 3, 3],
      ["file", 1, 1],
      ["flag", 3, 1],
    ] as const) {
      const other = core1();
      other.settings = { ...other.settings, stream: { replicas } };
      other.effective = other.effective.map((s) =>
        s.path === "stream.replicas" ? { path: s.path, value, from } : s,
      );
      await open(other);
      expect(within(row("Copies of every stream")).queryByText(/asks for/), from).toBeNull();
      cleanup();
    }
  });

  // WHERE ANOTHER TOOL WRITES THE FILE a change can still be put together, for a person to make there.
  // Where the node can't say what is in it, there is nothing to put together.
  // Mutations: hold the pencils for both; or for neither.
  test("is still put together where only a person can write the file, and not where it can't be read", async () => {
    const refusal = {
      error: "node_settings_managed",
      message: "Another tool writes that node's settings file.",
      detail: "Ansible writes the file, and would write over a change made here.",
      hint: "Make the change there.",
      by_hand: true,
    };
    await open(core1({ refusal }));
    expect(screen.getByText(/^Ansible writes the file.*Make the change there\.$/)).toBeDefined();
    expect(screen.getByText(/writes out what goes in the file/)).toBeDefined();
    await type("Turns at once", "8");
    expect(
      screen.getByRole("button", { name: "Review changes" }).getAttribute("aria-disabled"),
    ).not.toBe("true");
    cleanup();

    const unread = {
      ...refusal,
      detail: "The file isn't YAML.",
      hint: "Put that right.",
      by_hand: false,
    };
    await open(core1({ refusal: unread, settings: null }));
    expect(pencil("Turns at once").getAttribute("aria-disabled")).toBe("true");
    expect(screen.queryByText(/writes out what goes in the file/)).toBeNull();
  });

  // Mutations: hand the rows no reason from around them, and each repeats the note's; or hand it to
  // them whenever there is one, and nobody reads it where a change being tried takes the note away.
  test("is held for one reason said once: by the page's note, or by each row without one", async () => {
    const refusal = {
      error: "node_settings_unreadable",
      message: "That node's settings file can't be read.",
      detail: "The file isn't YAML.",
      hint: "Put that right.",
      by_hand: false,
    };
    const inRow = () => within(row("Turns at once")).getByRole("rowheader").textContent;
    await open(core1({ refusal, settings: null }));
    expect(screen.getByText(/^The file isn't YAML\. Put that right\.$/)).toBeDefined();
    expect(inRow()).not.toContain("YAML");
    cleanup();
    await open(core1({ refusal, settings: null, change: lastChange({ state: "trying" }) }));
    expect(screen.queryByText(/Put that right/)).toBeNull();
    expect(inRow()).toContain("The file isn't YAML.");
  });
});

/** The bar of the changes not made yet. */
const bar = () => within(screen.getByRole("toolbar", { name: "Changes not made yet" }));

/** What a screen reader was told last. */
const announced = () => screen.getByRole("status", { name: "Announcements" }).textContent;

describe("the changes put together", () => {
  // EACH ONE MADE RESTARTS THE NODE, so none is made as it is typed.
  // Mutations: ask the node as a change is added; keep one that was typed back.
  test("stand in their rows until somebody makes them, and one typed back is none", async () => {
    const asked = await open();
    await type("Turns at once", "8");
    await type("API port", "9090");
    expect(within(row("Turns at once")).getByText("8")).toBeDefined();
    expect(within(row("Turns at once")).getByText(/^was/).textContent).toBe("was 4");
    expect(within(row("Turns at once")).getByText("Not made yet")).toBeDefined();
    expect(bar().getByText("2 changes")).toBeDefined();

    await type("Turns at once", "4");
    expect(bar().getByText("1 change")).toBeDefined();
    await press(screen.getByRole("button", { name: "Undo the change of API port" }));
    expect(screen.queryByText(/not made yet/i)).toBeNull();
    expect(asked).toEqual([]);
  });

  // ONE THAT NOBODY GAVE comes to the settings set here as soon as it is to be, or it would be
  // changed out of sight.
  // Mutation: go by what the node runs with alone.
  test("are among the settings set here", async () => {
    await open(core1(), { query: "?show=all" });
    await type("Room for the broker", "20 GiB");
    await press(screen.getByRole("radio", { name: /^Set here/ }));
    expect(within(row("Room for the broker")).getByText("20 GiB")).toBeDefined();
    await press(screen.getByRole("button", { name: "Discard" }));
    expect(screen.queryByRole("row", { name: /^Room for the broker/ })).toBeNull();
    expect(announced()).toBe("No changes left to make");
  });

  // THEY ARE NOWHERE ELSE that Ask Crewlet could read them, or add to them.
  // Mutations: tell it nothing; tell it of every setting there is, whatever the page shows.
  test("are Ask Crewlet's to read, with what the page shows, and to add to", async () => {
    openFrame("node-settings");
    await open();
    await type("Turns at once", "8");
    expect(context().draft).toMatchObject({ kind: "client", id: NODE, revision: "t1" });
    expect(draftField("node.max_concurrent")).toMatchObject({ value: "8", editable: true });
    fireEvent.change(screen.getByRole("searchbox", { name: "Search every setting" }), {
      target: { value: "labels" },
    });
    await afterMicrotasks();
    expect(context().draft?.fields.map((f) => f.path)).toEqual([
      "node.max_concurrent",
      "node.labels",
    ]);
    expect(setDraft({ "node.labels": ["zone=us"] })).toMatchObject({ outcome: "applied" });
    expect(within(row("Labels")).getByText("zone=us")).toBeDefined();
    expect(bar().getByText("2 changes")).toBeDefined();
  });

  // WHOEVER MADE THEM IS LEFT AT AN ADDRESS that nothing answers at any more.
  // Mutation: say where the node is, with no way there.
  test("say where the page is from then on, where they move it", async () => {
    const says = core1();
    says.effective = says.effective.map((s) =>
      s.path === "api.external_url" ? { ...s, value: location.origin } : s,
    );
    const answer = taken({
      moves: [
        {
          path: "api.external_url",
          class: "person",
          person: true,
          after: "https://new.example.com/ops/",
        },
      ],
    });
    await open(says, {
      replies: [
        [200, answer],
        [202, { ...answer, away: restarting() }],
      ],
      fleet: () => fleetOf([], { this_node: NODE }),
    });
    await type("Address people open", "https://new.example.com/ops/");
    await press(screen.getByRole("button", { name: "Review changes" }));
    await press(
      within(screen.getByRole("dialog")).getByRole("button", { name: "Change and restart" }),
    );
    expect(screen.getByRole("link", { name: "Open the new address" }).getAttribute("href")).toBe(
      `https://new.example.com/ops/dashboard#/settings/nodes/${NODE}/settings`,
    );
  });

  // Mutation: let the page go, with all that was typed.
  test("are asked about before the page is left", async () => {
    await open();
    await type("Turns at once", "8");
    act(() => {
      location.hash = "#/settings/nodes";
    });
    const dialog = await screen.findByRole("alertdialog", {
      name: "Leave without making the changes?",
    });
    await press(within(dialog).getByRole("button", { name: "Stay" }));
    await waitFor(() => expect(screen.queryByRole("alertdialog")).toBeNull());
    expect(location.hash).toBe(`#/settings/nodes/${NODE}/settings`);
    expect(within(row("Turns at once")).getByText("Not made yet")).toBeDefined();
    act(() => {
      location.hash = "#/settings/nodes";
    });
    await press(
      within(await screen.findByRole("alertdialog")).getByRole("button", {
        name: "Discard and leave",
      }),
    );
    await waitFor(() => expect(location.hash).toBe("#/settings/nodes"));
  });

  // Mutations: keep them after they were made, which makes them again; tell a screen reader that they
  // were discarded; or say nothing of what the node does until the fleet is read again.
  test("are gone from the page once the node took them", async () => {
    let says = core1();
    let reads = 0;
    const asked = await open(() => says, {
      replies: [
        [200, taken()],
        [202, taken({ away: restarting() })],
      ],
      fleet: () => (reads++ === 0 ? fleetOf() : new Promise(() => {})),
    });
    await type("Turns at once", "8");
    await press(screen.getByRole("button", { name: "Review changes" }));
    says = core1({ tag: "t2", change: lastChange({ state: "trying" }) });
    await press(
      within(screen.getByRole("dialog")).getByRole("button", { name: "Change and restart" }),
    );
    expect(asked.map((call) => told(call).with)).toEqual([
      { confirm: NODE, dry_run: "true" },
      { confirm: NODE },
    ]);
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(screen.queryByRole("toolbar", { name: "Changes not made yet" })).toBeNull();
    expect(announced()).toBe("No changes left to make");
    expect(screen.getByText("Being tried")).toBeDefined();
    expect(screen.getByText(/^Asked by ada/)).toBeDefined();
  });
});

describe("what became of the last change", () => {
  const until = "2026-12-24T12:20:00Z";
  const waits = () =>
    core1({
      change: lastChange({
        state: "trying",
        needs_keeping: true,
        keep_by: until,
        settings: ["api.port"],
      }),
    });

  // IT MAY HAVE SHUT EVERYBODY OUT, and goes back by itself unless somebody who still gets in says
  // otherwise.
  // Mutations: ask for it before the node is at work with the change; say nothing once it is kept.
  test("is asked about where somebody has to keep it, and said once somebody did", async () => {
    let says = waits();
    const asked = await open(() => says, {
      replies: [[200, { node: NODE, change: lastChange() }]],
    });
    const note = screen.getByText(/it goes back to the file it had/);
    expect(note.textContent).toContain(`API port. At ${fmtTime(until)} it`);
    says = core1({ change: lastChange({ settings: ["api.port"] }) });
    await press(screen.getByRole("button", { name: "Keep them" }));
    expect(asked.map(told)).toEqual([
      { to: `POST /fleet/settings/${NODE}/keep`, with: {}, from: null, body: undefined },
    ]);
    expect(screen.queryByText("Keep these settings?")).toBeNull();
    expect(toastText()).toContain("core-1 keeps its changed settings");

    cleanup();
    await open(core1({ change: lastChange({ state: "trying", needs_keeping: true }) }));
    expect(screen.queryByText("Keep these settings?")).toBeNull();
  });

  // Mutation: leave the question on screen with no word of why it is still there.
  test("says why it couldn't be kept", async () => {
    await open(waits(), {
      replies: [
        [409, { error: "node_restarting", detail: "core-1 is restarting", hint: "ask again" }],
      ],
    });
    await press(screen.getByRole("button", { name: "Keep them" }));
    expect(screen.getByText(/core-1 is restarting/).closest("[role=alert]")).not.toBeNull();
  });

  // WHOEVER COMES TO THE PAGE LATER hears what kept the node from it too.
  // Mutations: say it only to whoever has the page open as it goes back; leave out why.
  test("is said where the node took it back, with what kept it from the change", async () => {
    await open(core1({ change: lastChange({ state: "put_back", why: "the port is taken" }) }));
    const note = screen.getByText(/The file is as it was before/);
    expect(note.textContent).toContain("Turns at once");
    expect(note.textContent).toContain("the port is taken");
  });

  // Mutation: say it of a change that was kept before the page was opened.
  test("is not news where the node kept it long ago", async () => {
    await open(core1({ change: lastChange() }));
    expect(screen.getByText("Kept")).toBeDefined();
    expect(toastText()).toBe("");
  });
});

describe("a node that can't be asked", () => {
  const gone: Reply = [
    404,
    {
      error: "node_not_running",
      detail: "engine: the node isn't running: core-1 restarts, and is down now.",
      hint: "Name a node that runs, or ask again once this one is back.",
    },
  ];

  // IT CAN'T BE for a moment after every change, and a page that went blank would lose what was put
  // together on it.
  // Mutations: draw the refusal in place of the settings; or say nothing of it.
  test("leaves what it last said on screen, and says that it is that", async () => {
    vi.useFakeTimers({ toFake: ["setInterval", "clearInterval"] });
    let says: NodeSettings | Reply = core1({ change: lastChange({ state: "trying" }) });
    await open(() => says);
    await type("Turns at once", "8");
    says = gone;
    await act(() => vi.advanceTimersByTimeAsync(UNDER_WAY_POLL_MS));
    await afterMicrotasks();
    expect(screen.getByText(/core-1 restarts.*as the node last gave them/)).toBeDefined();
    expect(within(row("Turns at once")).getByText("Not made yet")).toBeDefined();
  });

  // Mutation: say "Not found", which names nothing.
  test("is said in the engine's words where it never answered", async () => {
    await open(gone);
    expect(screen.getByText(/core-1 restarts.*once this one is back/)).toBeDefined();
    expect(screen.queryByRole("table")).toBeNull();
  });
});
