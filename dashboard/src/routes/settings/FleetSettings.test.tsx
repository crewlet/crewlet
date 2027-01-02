/**
 * What all nodes have one value of, on its page: how each stands, one change at a time, looked at
 * before it is made, and what is left on screen while the engine can't say.
 */

import { act, cleanup, fireEvent, screen, within } from "@testing-library/react";
import { afterEach, describe, expect, test, vi } from "vitest";
import type { FleetSettings } from "~/contract/nodeSettings.ts";
import { SessionReading } from "~/lib/frameSession.ts";
import { afterMicrotasks } from "~/test/settle.ts";
import { mountSettings, type EngineCall } from "~/test/settingsScreen.tsx";
import { toastText } from "~/testing.tsx";
import { Fleet } from "./Fleet.tsx";
import {
  allNodes,
  changed,
  COPIES,
  DOCLET,
  EVENTS,
  FILES,
  filesIn,
  fleetEngine,
} from "./fleetSettingsFixtures.ts";
import { fleetOf, NODE, told, type Reply } from "./nodeSettingsFixtures.ts";
import { FLEET_POLL_MS, UNDER_WAY_POLL_MS } from "./useFleet.ts";

afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  delete (Element.prototype as { scrollIntoView?: unknown }).scrollIntoView;
  location.hash = "";
});

/** Opens the page over what the engine says of the settings each time it is asked. */
async function open(
  says: FleetSettings | Reply | (() => FleetSettings | Reply) = allNodes(),
  { replies = [], at = "", fleet = fleetOf() }: Partial<OpenOptions> = {},
) {
  const calls = fleetEngine(typeof says === "function" ? says : () => says, ...replies);
  await mount(`#/settings/nodes?view=settings${at && `&at=${at}`}`, fleet);
  return calls;
}

/** The nodes' page at `hash`, with the frame's session: some of its rows are for whoever may open them. */
async function mount(hash: string, fleet: unknown = fleetOf()) {
  const page = (
    <SessionReading>
      <Fleet />
    </SessionReading>
  );
  mountSettings(page, { fleet }, { hash });
  await afterMicrotasks();
}

interface OpenOptions {
  replies: Reply[];
  /** The setting that the address names. */
  at: string;
  fleet: unknown;
}

const row = (label: string) => screen.getByRole("row", { name: new RegExp(`^${label}`) });
const pencil = (label: string) =>
  within(row(label)).getByRole("button", { name: `Change ${label}` });
const held = (control: HTMLElement) => control.getAttribute("aria-disabled") === "true";

async function press(button: HTMLElement) {
  fireEvent.click(button);
  await afterMicrotasks();
}

/** Types `value` for the setting called `label`, and goes on to look at that change. */
async function type(label: string, value: string) {
  await press(pencil(label));
  const panel = screen.getByRole("dialog", { name: label });
  const field = within(panel).queryByRole("spinbutton") ?? within(panel).getByRole("textbox");
  fireEvent.change(field, { target: { value } });
  await press(within(panel).getByRole("button", { name: "Review change" }));
}

const REVIEW = { name: "Change this for all nodes?" };
const review = () => screen.getByRole("dialog", REVIEW);
const confirm = (name = "Change for all nodes") =>
  within(screen.queryByRole("alertdialog") ?? review()).getByRole("button", { name });

const asked = (calls: EngineCall[]) => calls.filter((call) => call.method !== "GET").map(told);
const read = (calls: EngineCall[]) => calls.filter((call) => call.method === "GET").length;

/** Lets `ms` go by for whatever reads again. */
async function goesBy(ms: number) {
  await act(() => vi.advanceTimersByTimeAsync(ms));
  await afterMicrotasks();
}

describe("each setting", () => {
  // Mutations: draw what is asked for alone; say of one that nobody set that it is set, or of one that
  // waits to hold less that something is wrong; leave the engine's marks in what it says.
  test("stands on its card with what it is to be and what keeps the fleet from it", async () => {
    await open(
      allNodes({
        [COPIES]: {
          is: 1,
          done: 4,
          met: false,
          since: "2026-12-24T12:00:00Z",
          waits: "`core-2` is not connected",
        },
        [FILES]: {
          value: 1024 ** 3,
          met: false,
          since: "2026-12-24T12:00:00Z",
          waits: "it holds too much",
          holds_more: true,
        },
      }),
    );
    const cell = (label: string) =>
      within(row(label))
        .getAllByRole("cell")
        .map((at) => at.textContent);
    expect(cell("Copies of every stream").slice(0, 2)).toEqual([
      "34 of 17 streams have it: core-2 is not connected",
      "Set for all nodes",
    ]);
    expect(cell("Room for files on the broker")[0]).toBe("1 GiBstill 8 GiB: it holds too much");
    expect(cell("Events are kept for").slice(0, 2)).toEqual(["7 days", "Not set"]);
    expect(cell("Doclet’s log").slice(0, 2)).toEqual(["12.8 GiB", "Not set"]);
    const stuck = [...document.querySelectorAll(".setting-value-stuck")];
    expect(stuck.map((el) => el.textContent)).toEqual([
      "4 of 17 streams have it: core-2 is not connected",
    ]);
    expect(screen.getAllByRole("table").map((t) => t.getAttribute("aria-labelledby"))).toEqual([
      "fleet-settings-objects",
      "fleet-settings-broker",
      "fleet-settings-logs",
    ]);
    expect(screen.getByText(/last changed these/).textContent).toMatch(
      /^ada last changed these .*\. The Audit log has every change\.$/,
    );
  });

  // SEVERAL SETTINGS SAY WHERE THE FILES ARE, and none of them moves a file by itself.
  // Mutations: a row for each of them; the setting's own value in it; open the pencil's panel for one
  // of them.
  test("that says where the files are is one row with the others of its kind", async () => {
    const files = filesIn({ in: "s3:/acme/", also: ["nats"], met: false, waits: "node-c is away" });
    await open(allNodes({ "store.objects.backend": { value: "s3" } }, { files }));
    const cells = within(row("Where files are kept")).getAllByRole("cell");
    expect(cells.map((at) => at.textContent).slice(0, 2)).toEqual([
      "S3 bucket /acme/the older files are copied there: node-c is away",
      "Set for all nodes",
    ]);
    expect(screen.queryByRole("row", { name: /^Files: S3 bucket/ })).toBeNull();
    expect(row("Room for files on the broker")).toBeDefined();
    await press(pencil("Where files are kept"));
    const form = screen.getByRole("dialog", { name: "Where files are kept" });
    expect(within(form).getByRole("radio", { name: "In an S3 bucket" })).toBeDefined();
  });

  // A NODE OF ANOTHER VIEW is what the page opens on, and the address says which it is.
  // Mutation: draw the nodes whatever the address says.
  test("is on a view of the nodes' page that the address names", async () => {
    await open();
    expect(row("Copies of every stream")).toBeDefined();
    expect(screen.queryByRole("link", { name: NODE })).toBeNull();
    cleanup();
    fleetEngine(() => allNodes());
    await mount("#/settings/nodes");
    expect(screen.queryByRole("table", { name: "Log sizes" })).toBeNull();
    expect(screen.getAllByText(NODE).length).toBeGreaterThan(0);
  });

  // WHOEVER COMES BY A LINK came for that one, which may be further down than the window goes.
  // Mutation: leave the page at its top.
  test("is brought into view by a link that names it", async () => {
    const shown: string[] = [];
    Object.defineProperty(Element.prototype, "scrollIntoView", {
      configurable: true,
      value(this: Element) {
        shown.push(this.id);
      },
    });
    vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (
      this: HTMLElement,
    ) {
      const y = this.id.startsWith("fleet-setting-") ? 2_000 : 0;
      const at = { x: 0, y, top: y, bottom: y + 40, left: 0, right: 40, width: 40, height: 40 };
      return at as DOMRect;
    });
    await open(allNodes(), { at: DOCLET });
    const wanted = pencil("Doclet’s log").id;
    expect(shown).toEqual([wanted]);
    expect(document.activeElement?.id).toBe(wanted);
  });

  // Mutations: ask as often while nothing moves; or as seldom while something does.
  test("is read again soon while one is on its way, and seldom otherwise", async () => {
    vi.useFakeTimers({ toFake: ["setInterval", "clearInterval"] });
    let says = allNodes({
      [COPIES]: { is: 1, done: 4, met: false, since: "2026-12-24T12:00:00Z" },
    });
    const calls = await open(() => says);
    expect(within(row("Copies of every stream")).getByText(/^on its way: 4 of 17/)).toBeDefined();
    const before = read(calls);
    says = allNodes();
    await goesBy(UNDER_WAY_POLL_MS);
    expect(read(calls)).toBe(before + 1);
    expect(within(row("Copies of every stream")).queryByText(/on its way/)).toBeNull();
    await goesBy(FLEET_POLL_MS - UNDER_WAY_POLL_MS);
    expect(read(calls)).toBe(before + 1);
    await goesBy(UNDER_WAY_POLL_MS);
    expect(read(calls)).toBe(before + 2);
  });
});

describe("a change of one", () => {
  const patch = (value: unknown) => ({
    to: "PATCH /fleet/settings",
    from: '"t1"',
    body: { settings: { stream: { replicas: value } } },
  });

  // Mutations: make it without a look at it; name no settings that it was made from; keep the page as
  // it was read before.
  test("is checked first, made as it was checked, and read back", async () => {
    let says = allNodes();
    const calls = await open(() => says, {
      replies: [
        [
          200,
          changed({ warnings: [{ path: COPIES, message: "3 servers run", introduced: true }] }),
        ],
        [202, changed()],
      ],
    });
    await type("Copies of every stream", "5");
    expect(asked(calls)).toEqual([{ ...patch(5), with: { dry_run: "true" } }]);
    expect(review().textContent).toMatch(/Copies of every stream.*3.*5/);
    expect(review().textContent).toContain("None restarts");
    expect(review().textContent).toContain("3 servers run");
    expect(toastText()).toBe("");

    says = allNodes({ [COPIES]: { value: 5, done: 0, met: false } });
    await press(confirm());
    expect(asked(calls)[1]).toEqual({ ...patch(5), with: {} });
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(toastText()).toContain("Changed for all nodes");
    expect(within(row("Copies of every stream")).getByText("5")).toBeDefined();
  });

  // WHAT IS GONE IS GONE, so it is said first and the button says it too.
  // Mutations: leave the deletion out, or draw it as any other change.
  test("that deletes for good says so, and its button does", async () => {
    const deletes = "Events older than 24 hours are deleted at once, and nothing brings them back.";
    await open(allNodes(), {
      replies: [
        [
          200,
          changed({ deletes, moves: [{ path: EVENTS, class: "fleet", person: false, after: 24 }] }),
        ],
      ],
    });
    await type("Events are kept for", "24");
    const asks = screen.getByRole("alertdialog", REVIEW);
    expect(asks.textContent).toContain(deletes);
    // NOBODY SET IT, so it moves from what the streams have.
    expect(asks.textContent).toMatch(/Events are kept for.*7 days.*1 day/);
    expect(held(confirm("Change and delete"))).toBe(false);
  });

  // Mutations: send the empty field as a nought or an empty text; say that the nodes come to it.
  test("takes the setting out where its field is emptied, and says that all stays as it is", async () => {
    const calls = await open(allNodes(), {
      replies: [
        [200, changed({ moves: [{ path: COPIES, class: "fleet", person: false, before: 3 }] })],
      ],
    });
    await type("Copies of every stream", "");
    expect(asked(calls)).toEqual([{ ...patch(null), with: { dry_run: "true" } }]);
    expect(review().textContent).toMatch(/Copies of every stream.*3.*Not set/);
    expect(review().textContent).toContain("everything stays as it is now");
  });

  // NOBODY HAS LOOKED AT WHAT IT WOULD COME TO BY NOW, so it is never made by itself.
  // Mutations: go on with the settings as they were; or make it without another look.
  test("is looked at again where somebody else changed them in between", async () => {
    let says = allNodes();
    const calls = await open(() => says, {
      replies: [
        [200, changed()],
        [412, { error: "version_moved", message: "They changed.", hint: "Read them again." }],
        [200, changed({ tag: "t3" })],
      ],
    });
    await type("Copies of every stream", "5");
    says = allNodes({}, { fleet: { tag: "t2", by: "bob", at: "2026-12-24T12:05:00Z" } });
    await press(confirm());
    expect(asked(calls).map((call) => [call.from, call.with])).toEqual([
      ['"t1"', { dry_run: "true" }],
      ['"t1"', {}],
      ['"t2"', { dry_run: "true" }],
    ]);
    expect(review().textContent).toContain("Somebody changed these settings since you opened this");
    expect(held(confirm())).toBe(false);
  });

  // Mutations: let it be made all the same; say why in the path that the engine has for it; draw what
  // to do about a node for it.
  test("that the engine refuses says why, by the setting's name", async () => {
    await open(allNodes(), {
      replies: [
        [
          409,
          {
            error: "fleet_settings_needed",
            message: "A node rests on more copies than that.",
            detail: `${COPIES}: core-1 needs three of every stream`,
            hint: "Change its file first.",
          },
        ],
      ],
    });
    await type("Copies of every stream", "1");
    expect(review().textContent).toContain("Copies of every stream: core-1 needs three");
    expect(review().textContent).toContain("Change its file first.");
    expect(held(confirm())).toBe(true);
  });

  // Mutation: say of a check that nobody answered, which does nothing whatever became of it, what is
  // true of the change alone.
  test("may have been made where nobody answered, and never by a check of it", async () => {
    const maybe = () => within(review()).queryByText(/^The change may have been made/);
    await open();
    await type("Copies of every stream", "5");
    expect(within(review()).getByRole("alert")).toBeDefined();
    expect(maybe()).toBeNull();
    cleanup();
    await open(allNodes(), { replies: [[200, changed()]] });
    await type("Copies of every stream", "5");
    await press(confirm());
    expect(maybe()).not.toBeNull();
  });

  // SOMEBODY ELSE MAY HAVE SET IT since the page was read.
  // Mutation: offer to make what changes nothing.
  test("that comes to nothing isn't made", async () => {
    await open(allNodes(), { replies: [[200, changed({ changed: false, moves: [] })]] });
    await type("Copies of every stream", "5");
    expect(review().textContent).toContain("The fleet has that set already.");
    expect(held(confirm())).toBe(true);
  });
});

describe("what can't be read just now", () => {
  const unread: FleetSettings = {
    settings: allNodes().settings.map(({ fleet: _, ...one }) => one),
    files: null,
    fleet: null,
    fleet_error: "the coordination store has no leader",
  };

  // Mutations: draw the page without what it had; or let a change be made of what may be old.
  test("leaves what was read last on screen, and holds its pencils with the reason", async () => {
    vi.useFakeTimers({ toFake: ["setInterval", "clearInterval"] });
    let says: FleetSettings | Reply = allNodes();
    await open(() => says);
    for (const now of [
      unread,
      [500, { error: "internal", message: "Not now.", detail: "no answer" }],
    ] as const) {
      says = now;
      await goesBy(FLEET_POLL_MS);
      expect(screen.getByText(/These are the settings as they were last read/)).toBeDefined();
      expect(within(row("Copies of every stream")).getByText("3")).toBeDefined();
      for (const label of ["Copies of every stream", "Where files are kept"]) {
        expect(held(pencil(label))).toBe(true);
      }
      says = allNodes();
      await goesBy(FLEET_POLL_MS);
      expect(screen.queryByText(/last read/)).toBeNull();
      expect(held(pencil("Copies of every stream"))).toBe(false);
      expect(held(pencil("Where files are kept"))).toBe(false);
    }
  });

  // Mutation: say that the settings are as they were last read, which they never were.
  test("is said in the engine's words where it never was read", async () => {
    await open(unread);
    expect(screen.getByRole("status", { name: "" }).textContent).toContain("has no leader");
    expect(screen.queryByText(/last read/)).toBeNull();
    expect(screen.queryByRole("table")).toBeNull();
  });
});

describe("an alarm over them", () => {
  // WHOSE FILE IT IS says where to go; which node brings the settings about says nothing.
  // Mutations: draw it nowhere; name the node for both; draw every alarm a node raises.
  test("stands over the settings, and names the node whose file it is about", async () => {
    const fleet = fleetOf();
    const since = "2026-12-24T11:00:00Z";
    fleet.nodes[0]!.alarms = [
      { kind: "fleet_setting_not_set", title: "A setting isn't set", person: "Set it.", since },
      { kind: "wal_large", title: "WAL is large", person: "Look at it.", since },
    ];
    fleet.nodes[1]!.alarms = [
      { kind: "fleet_setting_waits", title: "A setting waits", person: "Look at it.", since },
    ];
    await open(allNodes(), { fleet });
    const titles = [...document.querySelectorAll(".alarm-title")];
    expect(titles.map((el) => el.textContent)).toEqual([
      `A setting isn't set: ${NODE}`,
      "A setting waits",
    ]);
    expect(
      within(titles[0] as HTMLElement)
        .getByRole("link")
        .getAttribute("href"),
    ).toBe(`#/settings/nodes/${NODE}/settings`);
  });
});
