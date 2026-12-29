/**
 * Changes of a node's settings, looked at before they are made: what the node is asked, what it says
 * they do, and what is left to do where it doesn't take them.
 */

import { cleanup, fireEvent, screen, within } from "@testing-library/react";
import { useCallback, useState } from "react";
import { afterEach, describe, expect, test, vi } from "vitest";
import type { NodeSettings, NodeSettingsChanged } from "~/contract/nodeSettings.ts";
import type { AddressAfter, Staged } from "~/lib/nodeSettingChange.ts";
import { docsHref } from "~/lib/docsSite.ts";
import type { FleetAnswer } from "~/protocol/index.ts";
import { afterMicrotasks } from "~/test/settle.ts";
import { mountSettings } from "~/test/settingsScreen.tsx";
import { toastText } from "~/testing.tsx";
import {
  core1,
  fleetOf,
  NODE,
  nodeEngine,
  restarting,
  taken,
  told,
  type Reply,
} from "./nodeSettingsFixtures.ts";
import { NodeSettingsReview } from "./NodeSettingsReview.tsx";

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  location.hash = "";
});

const TURNS: Staged = { "node.max_concurrent": 8 };

/** What the page heard once the changes were made. */
const made = vi.fn<(answer: NodeSettingsChanged, after: AddressAfter) => void>();

/** Looks at `staged`, made from what the node said first; it says the next of `later` each time it is read again. */
async function look(
  replies: Reply[],
  {
    staged = TURNS,
    fleet = fleetOf(),
    says = core1(),
    later = [],
  }: { staged?: Staged; fleet?: FleetAnswer; says?: NodeSettings; later?: NodeSettings[] } = {},
) {
  made.mockReset();
  const asked = nodeEngine(() => says, ...replies);
  const readings = [...later];
  function Page() {
    const [now, setNow] = useState(says);
    const reread = useCallback(async () => {
      setNow((was) => readings.shift() ?? was);
    }, []);
    return (
      <NodeSettingsReview
        says={now}
        staged={staged}
        fleet={fleet}
        reread={reread}
        onMade={made}
        onClose={() => {}}
      />
    );
  }
  mountSettings(<Page />, {});
  await afterMicrotasks();
  return asked;
}

const dialog = () => screen.getByRole("dialog");
const button = (name: string | RegExp) => within(dialog()).getByRole("button", { name });
const held = (name: string) => button(name).getAttribute("aria-disabled") === "true";

async function press(name: string) {
  fireEvent.click(button(name));
  await afterMicrotasks();
}

async function tick(label: string) {
  fireEvent.click(within(dialog()).getByRole("checkbox", { name: new RegExp(`^${label}`) }));
  await afterMicrotasks();
}

describe("a change that the node takes", () => {
  // WHAT IS MADE IS WHAT WAS LOOKED AT: one patch, of the settings as they were read, checked first.
  // Mutations: make it without a check; name no settings that it was made from; send what isn't moved.
  test("is checked first, and made as it was checked", async () => {
    const asked = await look([
      [200, taken()],
      [202, taken({ away: restarting() })],
    ]);
    const patch = {
      to: `PATCH /fleet/settings/${NODE}`,
      from: '"t1"',
      body: { settings: { node: { max_concurrent: 8 } } },
    };
    expect(asked.map(told)).toEqual([{ ...patch, with: { confirm: NODE, dry_run: "true" } }]);
    expect(asked[0]!.headers.get("Content-Type")).toBe("application/merge-patch+json");
    expect(dialog().textContent).toContain("Turns at once");
    expect(dialog().textContent).toMatch(/hands its seats to the other nodes/);
    expect(dialog().textContent).toMatch(
      /isn.t at work within 10 minutes .* goes back to the file it had/,
    );
    expect(made).not.toHaveBeenCalled();

    await press("Change and restart");
    expect(told(asked[1]!)).toEqual({ ...patch, with: { confirm: NODE } });
    expect(made.mock.calls[0]![1]).toEqual({ kind: "same" });
    expect(toastText()).toContain("core-1 restarts with the change");
  });

  // Mutation: say of every node that it restarts.
  test("says what the node does with it: it restarts, is started, or waits for its start", async () => {
    for (const [by, verb, words] of [
      ["restart", "Change and restart", /finishes the turns it runs/],
      ["start", "Change and start", /engine can.t run, and is started with the change now/],
      ["next_start", "Change", /stopped, and stays so.* once somebody starts it/],
    ] as const) {
      await look([[200, taken({ tried_by: by })]]);
      expect(dialog().textContent).toMatch(words);
      expect(held(verb)).toBe(false);
      cleanup();
    }
  });

  // Mutations: offer it where nothing runs; send it whether it is ticked or not.
  test("ends the node's turns only where somebody says so", async () => {
    const asked = await look([
      [200, taken()],
      [202, taken({ away: restarting() })],
    ]);
    await tick("Don’t wait for its turns");
    await press("Change and restart");
    expect(told(asked[1]!).with).toEqual({ confirm: NODE, now: "true" });
    cleanup();
    await look([[200, taken({ tried_by: "start" })]]);
    expect(within(dialog()).queryByRole("checkbox")).toBeNull();
  });

  // THE SAME SETTING READS AS ON THE PAGE, and one that nobody gave moves from its default.
  // Mutations: show the path; say of a default that it wasn't set; or of one taken out that it is empty.
  test("shows each setting from what it was to what it is to be", async () => {
    await look([
      [
        200,
        taken({
          moves: [
            { path: "node.max_concurrent", class: "open", person: false, before: 4 },
            { path: "stream.store_max_bytes", class: "open", person: false, after: 20 * 1024 ** 3 },
            { path: "logging.level", class: "open", person: false, after: "debug" },
          ],
        }),
      ],
    ]);
    const line = (label: string) =>
      within(dialog()).getByText(label).closest("li, [role=row], div")!.textContent;
    expect(line("Turns at once")).toMatch(/4.*Default/);
    expect(line("Room for the broker")).toMatch(/10 GiB.*20 GiB/);
    expect(line("Log level")).toMatch(/debug/);
    expect(dialog().textContent).not.toContain("node.max_concurrent");
  });

  // Mutation: hold the warnings that the file has had all along against this change.
  test("says what the change brings with it, and no more", async () => {
    const warning = (message: string, introduced: boolean) => ({
      kind: "dangling_reference",
      ref: "",
      path: "node.roles",
      segments: ["node", "roles"],
      message,
      introduced,
    });
    await look([
      [
        200,
        taken({
          warnings: [warning("nothing runs the seats", true), warning("an old one", false)],
        }),
      ],
    ]);
    expect(dialog().textContent).toMatch(/nothing runs the seats/i);
    expect(dialog().textContent).not.toMatch(/an old one/i);
  });

  // WHOEVER MAKES IT MAY BE SHUT OUT BY IT, together with everybody else.
  // Mutations: leave out that it has to be kept; go by the node's address where another one serves the page.
  test("says that it has to be kept, and where the page is found then", async () => {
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
      needs_keeping: true,
    });
    const own = fleetOf([], { this_node: NODE });
    await look(
      [
        [200, answer],
        [202, { ...answer, away: restarting() }],
      ],
      { says, fleet: own },
    );
    expect(dialog().textContent).toMatch(/sign in and keep it within 10 minutes/);
    expect(dialog().textContent).toContain("comes back at https://new.example.com/ops.");
    await press("Change and restart");
    expect(made.mock.calls[0]![1]).toEqual({
      kind: "moved",
      address: "https://new.example.com/ops",
    });
    cleanup();
    await look([[200, answer]], { says });
    expect(dialog().textContent).not.toMatch(/serves this page/);
  });

  // Mutation: let it be made, which restarts the node for nothing.
  test("isn't made where the file holds all of it already", async () => {
    await look([[200, taken({ changed: false, moves: [], tried_by: undefined })]]);
    expect(dialog().textContent).toContain("The file holds all of this already.");
    expect(held("Change and restart")).toBe(true);
  });
});

describe("a change that the node doesn't take", () => {
  // THE ENGINE NAMES A SETTING BY ITS PATH, and a page of the docs by its file; a reader of this page
  // knows neither.
  // Mutations: leave either as it came; let the change be made all the same.
  test("says why, by the names on the page and with a link to the steps it takes", async () => {
    await look([
      [
        400,
        {
          error: "validation_error",
          detail: "node.max_concurrent: at least 1\nnode.labels: a label needs a name",
          problems: [],
        },
      ],
    ]);
    expect(dialog().textContent).toContain("Turns at once: at least 1");
    expect(dialog().textContent).toContain("Labels: a label needs a name");
    expect(held("Change and restart")).toBe(true);
    cleanup();

    const page = "docs/guides/node-settings.md#moving-a-nodes-files";
    await look([
      [
        409,
        {
          error: "node_settings_procedure",
          detail: `node.roles takes more than a new value and a restart of this node: ${page} says how it is changed`,
          settings: ["node.roles"],
        },
      ],
    ]);
    expect(dialog().textContent).toMatch(/Roles takes more than .*: its page says how/);
    expect(within(dialog()).getByRole("link", { name: "its page" }).getAttribute("href")).toBe(
      docsHref(page),
    );
  });

  // Mutation: say of a check that nobody answered, which does nothing whatever became of it, what is
  // true of the change alone.
  test("may have been made where nobody answered, and never by a check of it", async () => {
    const maybe = () => within(dialog()).queryByText(/^The node may be doing it/);
    await look([]);
    expect(within(dialog()).getByRole("alert")).toBeDefined();
    expect(maybe()).toBeNull();
    cleanup();
    await look([[200, taken()]]);
    await press("Change and restart");
    expect(maybe()).not.toBeNull();
    expect(made).not.toHaveBeenCalled();
  });

  // THE NODE JUDGES IT ANEW, since what forcing gets past is one of several things that can be in the way.
  // Mutations: offer forcing after any refusal; force without another check; keep it ticked for the next one.
  test("is forced only where the node says that gets past it, and is checked again", async () => {
    const away = {
      error: "nodes_away",
      detail: "core-2 is restarting",
      hint: "wait for it, or force core-1 to go all the same",
      actions: ["wait", "force"],
    };
    const asked = await look([
      [409, away],
      [200, taken()],
      [409, { error: "node_restarting", detail: "core-1 is restarting", hint: "ask again" }],
      [200, taken()],
    ]);
    expect(dialog().textContent).toContain("core-2 is restarting");
    expect(held("Change and restart")).toBe(true);
    await tick("Change it all the same");
    expect(held("Change and restart")).toBe(false);
    await press("Change and restart");
    expect(asked.slice(0, 3).map((call) => told(call).with)).toEqual([
      { confirm: NODE, dry_run: "true" },
      { confirm: NODE, dry_run: "true", force: "true" },
      { confirm: NODE, force: "true" },
    ]);
    expect(dialog().textContent).toContain("core-1 is restarting");
    expect(within(dialog()).queryByRole("checkbox", { name: /all the same/ })).toBeNull();
    expect(told(asked[3]!).with).toEqual({ confirm: NODE, dry_run: "true" });
    expect(made).not.toHaveBeenCalled();
  });
});

describe("settings that moved since they were read", () => {
  const moved: Reply = [
    412,
    {
      error: "version_moved",
      detail: "the settings changed since they were read",
      hint: "read them again",
    },
  ];

  // NOBODY HAS LOOKED AT WHAT IT WOULD COME TO BY NOW, so it is never made by itself.
  // Mutations: make it on the settings as they are now, without a look; or go on with the old ones.
  test("are read again and checked again, and nothing is made by itself", async () => {
    const asked = await look(
      [moved, [200, taken()], moved, [200, taken()], [202, taken({ away: restarting() })]],
      {
        later: [core1({ tag: "t2" }), core1({ tag: "t3" })],
      },
    );
    expect(asked.map((call) => told(call).from)).toEqual(['"t1"', '"t2"']);
    expect(dialog().textContent).toContain("changed since you opened this");
    await press("Change and restart");
    expect(asked.map((call) => told(call).from)).toEqual(['"t1"', '"t2"', '"t2"', '"t3"']);
    expect(told(asked[3]!).with).toEqual({ confirm: NODE, dry_run: "true" });
    expect(made).not.toHaveBeenCalled();
    await press("Change and restart");
    expect(told(asked[4]!)).toMatchObject({ from: '"t3"', with: { confirm: NODE } });
    expect(made).toHaveBeenCalledOnce();
  });

  // Mutations: ask again for as long as the answer is the same; or say nothing of it.
  test("are said to have where reading them again brings the same", async () => {
    let asked = await look([moved]);
    expect(asked).toHaveLength(1);
    expect(dialog().textContent).toContain("the settings changed since they were read");
    cleanup();
    asked = await look([[200, taken()], moved]);
    await press("Change and restart");
    expect(asked).toHaveLength(2);
    expect(dialog().textContent).toContain("the settings changed since they were read");
  });
});

describe("a file that Crewlet can't write", () => {
  const refusal = {
    error: "node_settings_managed",
    message: "Another tool writes that node's settings file.",
    detail: "Ansible writes the file, and would write over a change made here.",
    hint: "Make the change there.",
    by_hand: true,
  };

  // Mutations: leave out what is to go from the file; offer to make the change.
  test("leaves the change to a person, with what to put in the file and what to take out", async () => {
    const change = { give: "node:\n  max_concurrent: 8\n", remove: ["logging.level"] };
    await look([[409, { ...refusal, change }]], { says: core1({ refusal }) });
    expect(dialog().textContent).toContain("Ansible writes the file");
    expect(dialog().textContent).toContain("Put this in /etc/crewlet/crewlet.yaml:");
    expect(dialog().textContent).toContain("max_concurrent: 8");
    expect(within(dialog()).getByText("logging.level")).toBeDefined();
    expect(within(dialog()).queryByRole("button", { name: /^Change/ })).toBeNull();
    expect(button("Done")).toBeDefined();
  });

  // Mutation: write out a change that no node would start with.
  test("is told of no change that the node wouldn't start with", async () => {
    await look(
      [
        [
          400,
          { error: "validation_error", detail: "node.max_concurrent: at least 1", problems: [] },
        ],
      ],
      { says: core1({ refusal }) },
    );
    expect(dialog().textContent).toContain("Turns at once: at least 1");
    expect(dialog().textContent).not.toContain("Put this in");
  });
});
