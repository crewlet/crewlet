/**
 * An artifact's page frame: one slim bar and the artifact, the panels at its
 * side opened from the bar and by their keys, each in the address so a link
 * opens on it and Back closes it, the addresses the old tabs had still
 * opening what they became, a kind's own controls drawn in the bar, and Open
 * in new tab, which the standalone page it opens does not offer again.
 *
 * WHAT IS HELD HERE IS THE FRAME: the kind's view, the room, the datastore and
 * each panel's own body are stood in for, since each has suites of its own.
 */

import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { LayerHost, ToastProvider } from "@crewlethq/ui";

import { ArtifactPage } from "./ArtifactPage.tsx";
import { useKindControls } from "~/lib/artifacts/kindControls.ts";
import { Router } from "~/app/router.tsx";
import { useQuery } from "~/lib/useQuery.ts";
import { useDataStore } from "~/lib/artifacts/useDataStore.ts";
import type { ArtifactDetail, ArtifactVersionSummary } from "~/protocol/index.ts";

const ID = "0192f2c4-3333-7000-8000-000000000003";
/** The artifact's link as the engine answers it (ADR-0200). */
const LINK = "https://crewlet.example.com/artifact/0j5vg7a3xgc1nbzj4rt0y1h9x8";

let detail: ArtifactDetail;
const versions = [3, 2, 1].map(
  (n) =>
    ({
      artifact: ID,
      number: n,
      author: { name: "ada", kind: "human" },
      created_at: "2026-10-18T10:00:00Z",
    }) as unknown as ArtifactVersionSummary,
);
const refetch = vi.fn();
/** The reader's folder tree, as `artifact_folders` answers it. */
let folders: unknown[] = [];
/** The threads on the version on show, as `artifact_comments` answers them. */
let threads: unknown = null;

vi.mock("~/lib/useQuery.ts", () => ({ useQuery: vi.fn() }));
vi.mock("~/lib/artifacts/useDataStore.ts", () => ({ useDataStore: vi.fn(() => null) }));
const roomOthers = vi.hoisted(() => [] as unknown[]);
/** Where the page stands in the artifact's room. */
const room = vi.hoisted(() => ({ state: { kind: "joined" } as Record<string, unknown> }));
vi.mock("~/lib/artifacts/room.ts", () => ({
  useArtifactRoom: () => ({
    state: room.state,
    others: roomOthers,
    roster: { members: [] },
  }),
}));
vi.mock("./presence.ts", () => ({ useArtifactPresence: () => ({ at: () => {} }) }));
vi.mock("~/lib/artifacts/people.ts", async () => {
  const actual = await vi.importActual<typeof import("~/lib/artifacts/people.ts")>(
    "~/lib/artifacts/people.ts",
  );
  const people = {
    index: { seats: [], units: [] },
    company: "Acme",
    seatName: (s: string) => s,
    unitName: (s: string) => s,
    seatPrincipal: (s: string) => ({ id: s, name: s, kind: "person" }),
    unitPrincipal: (s: string) => ({ id: s, name: s, kind: "team" }),
    sheetPeople: [],
    pagePerson: () => ({}),
    pagePeople: [],
  };
  return { ...actual, useArtifactPeople: () => people };
});
const reader = vi.hoisted(() => ({ handle: "", login: "", owner: "" }));
vi.mock("~/lib/viewer.ts", async () => {
  const actual = await vi.importActual<typeof import("~/lib/viewer.ts")>("~/lib/viewer.ts");
  return { ...actual, useViewer: () => reader };
});
/** The threads' later pages, in order: the comments panel asks the socket for each. */
const laterThreads = vi.hoisted(() => [] as unknown[]);
/** One client for every render, as the app's provider holds one. */
const client = vi.hoisted(() => ({
  socket: {
    query: async (what: string) => (what === "artifact_comments" ? laterThreads.shift() : null),
  },
}));
vi.mock("~/lib/store-hooks.ts", async () => {
  const actual =
    await vi.importActual<typeof import("~/lib/store-hooks.ts")>("~/lib/store-hooks.ts");
  return {
    ...actual,
    useClient: () => client,
    useConnection: () => ({ connected: true, accessRefused: null }),
    // THE COMPANY'S NAME, which Move… says who sees a folder in.
    useOrg: () => null,
  };
});
/** The roles a change needs that this reader is refused. */
const denied = vi.hoisted(() => new Set<string>());
vi.mock("~/lib/artifacts/access.ts", async () => {
  const actual = await vi.importActual<typeof import("~/lib/artifacts/access.ts")>(
    "~/lib/artifacts/access.ts",
  );
  return {
    ...actual,
    useArtifactAccess: (need: { role?: string }) =>
      need.role && denied.has(need.role)
        ? { can: false, block: "not_served", reason: "Held for this reader." }
        : { can: true, as: "ada", acts: [] },
  };
});
vi.mock("~/lib/artifacts/pins.ts", () => ({
  usePins: () => ({ data: { items: [] } }),
}));
vi.mock("~/lib/artifacts/pinToggle.ts", () => ({
  usePinToggle: () => ({ label: "Pin", toggle: vi.fn(), pinned: false, busy: false }),
}));
// THE PANELS' OWN BODIES, stood in for by their names.
vi.mock("./HistoryTab.tsx", () => ({ HistoryTab: () => <p>The versions</p> }));
vi.mock("./DataTab.tsx", () => ({ DataTab: () => <p>The rows</p> }));
vi.mock("./SettingsTab.tsx", () => ({
  SettingsTab: () => <p>The settings</p>,
  TrashDialog: () => null,
  PurgeControl: () => null,
}));
vi.mock("./Share.tsx", () => ({
  ArtifactShare: ({ open }: { open: boolean }) => (open ? <p>The share dialog</p> : null),
}));
// THE KIND'S VIEW: a deck's, publishing its views to the bar as SlidesView does.
const onMode = vi.fn();
vi.mock("./ViewTab.tsx", () => ({
  ViewTab: ({ detail: d }: { detail: ArtifactDetail }) => <KindStandIn kind={d.kind} />,
}));
function KindStandIn({ kind }: { kind: string }) {
  useKindControls(
    kind === "slides"
      ? {
          modes: {
            label: "View",
            value: "",
            options: [
              { value: "", label: "Edit" },
              { value: "grid", label: "Grid" },
            ],
            onValueChange: onMode,
          },
          menu: [{ key: "print", label: "Print or save as PDF", onSelect: () => {} }],
        }
      : null,
  );
  return <p>The artifact itself</p>;
}

function mount(hash: string, standalone = false) {
  location.hash = hash;
  return render(
    <Router>
      <LayerHost>
        <ToastProvider>
          <ArtifactPage id={ID} standalone={standalone} />
        </ToastProvider>
      </LayerHost>
    </Router>,
  );
}

/** The rows of the bar's More, in one of its two arrangements, opened. */
function moreRows(arrangement: "wide" | "narrow"): string[] {
  const bar = screen.getByRole("banner");
  const more = [...bar.querySelectorAll(`.crewlet-artifact-bar__${arrangement}`)]
    .map((el) => within(el as HTMLElement).queryByRole("button", { name: /^More for/ }))
    .find(Boolean)!;
  fireEvent.click(more);
  const rows = within(screen.getByRole("menu"))
    .getAllByRole("menuitem")
    .map((row) => row.textContent ?? "");
  fireEvent.keyDown(screen.getByRole("menu"), { key: "Escape" });
  return rows;
}

/** The bar's control by name: the wide one (the narrow bar folds it into More). */
function tool(name: string): HTMLElement {
  const bar = screen.getByRole("banner");
  return within(bar.querySelector(".crewlet-artifact-bar__end") as HTMLElement).getAllByRole(
    "button",
    { name },
  )[0]!;
}

function press(key: string) {
  act(() => {
    window.dispatchEvent(new KeyboardEvent("keydown", { key, bubbles: true, cancelable: true }));
  });
}

beforeEach(() => {
  detail = {
    id: ID,
    kind: "slides",
    title: "Q4 roadmap",
    description: "The quarter's plan.",
    owner: "ada",
    head_number: 3,
    role: "owner",
    status: "live",
    capabilities: [],
    share_count: 2,
    link: LINK,
    created_by: { name: "ada", kind: "human" },
    updated_by: { name: "ada", kind: "human" },
    created_at: "2026-10-17T10:00:00Z",
    updated_at: "2026-10-18T10:00:00Z",
  } as unknown as ArtifactDetail;
  vi.mocked(useQuery).mockImplementation(((what: string) => {
    const data =
      what === "artifact"
        ? detail
        : what === "artifact_versions"
          ? { versions }
          : what === "artifact_folders"
            ? { folders }
            : what === "artifact_comments"
              ? threads
              : null;
    return { data, loading: false, error: null, refusal: null, refetch };
  }) as never);
  vi.mocked(useDataStore).mockReturnValue(null);
  onMode.mockClear();
  reader.handle = "";
  reader.login = "";
  reader.owner = "";
  roomOthers.length = 0;
  room.state = { kind: "joined" };
  folders = [];
  threads = null;
  laterThreads.length = 0;
  denied.clear();
});

afterEach(() => {
  cleanup();
  location.hash = "";
});

test("draws one bar over the artifact: the title as the heading, and no tab strip", () => {
  mount(`#/artifacts/${ID}`);
  const bar = screen.getByRole("banner");
  expect(within(bar).getByRole("heading", { level: 1, name: "Q4 roadmap" })).toBeTruthy();
  expect(within(bar).getByRole("link", { name: "Back to artifacts" }).getAttribute("href")).toBe(
    "#/artifacts",
  );
  expect(within(bar).getByRole("button", { name: "Versions: v3" })).toBeTruthy();
  expect(screen.queryByRole("tablist")).toBeNull();
  expect(screen.getByText("The artifact itself")).toBeTruthy();
  expect(screen.queryByRole("complementary")).toBeNull();
});

// COPY LINK COPIES THE ARTIFACT'S LINK (ADR-0200), from the bar's More and
// from Details alike: the link the engine answered, never the dashboard's own
// fragment address. Mutation: copy `#/artifacts/<id>` on this origin and
// neither write is the link.
test("Copy link, in More and in Details, copies the artifact's link the engine answered", async () => {
  const writeText = vi.fn().mockResolvedValue(undefined);
  const had = Object.getOwnPropertyDescriptor(navigator, "clipboard");
  Object.defineProperty(navigator, "clipboard", { configurable: true, value: { writeText } });
  try {
    mount(`#/artifacts/${ID}?panel=details`);
    const more = [...screen.getByRole("banner").querySelectorAll(".crewlet-artifact-bar__wide")]
      .map((el) => within(el as HTMLElement).queryByRole("button", { name: /^More for/ }))
      .find(Boolean)!;
    fireEvent.click(more);
    fireEvent.click(within(screen.getByRole("menu")).getByRole("menuitem", { name: "Copy link" }));
    expect(await screen.findByText("Link copied")).toBeTruthy();
    const details = screen.getByRole("complementary", { name: "Details" });
    fireEvent.click(within(details).getByRole("button", { name: "Copy link" }));
    await waitFor(() => expect(writeText).toHaveBeenCalledTimes(2));
    expect(writeText.mock.calls).toEqual([[LINK], [LINK]]);
  } finally {
    if (had) Object.defineProperty(navigator, "clipboard", had);
    else delete (navigator as unknown as Record<string, unknown>).clipboard;
  }
});

// A ROOM NOTHING ASKS AGAIN IS A PAUSE, SAID AS THE ZERO RULE ASKS: a node no
// wait clears in its words for what does, or that waiting won't where it wrote
// none; any other refusal says the pause alone, and a join still being asked
// again is no pause at all. Mutation: leave the refusal's words out and the
// first two rows lose their sentence.
test.each([
  [
    "a node no wait clears, in its words",
    {
      kind: "refused",
      code: "unavailable",
      detail: "This node is shutting down. Ask another node.",
    },
    "This node is shutting down. Ask another node.",
  ],
  [
    "a node no wait clears, naming nothing",
    { kind: "refused", code: "unavailable", detail: null },
    "Waiting won't change that.",
  ],
  ["a tab in too many rooms", { kind: "refused", code: "bad_params", detail: null }, null],
])("a room refused by %s pauses live changes, saying so", (_what, state, said) => {
  room.state = state;
  mount(`#/artifacts/${ID}`);
  expect(screen.getByText("Live changes are paused")).toBeTruthy();
  const words =
    "This page could not join the artifact's room, so others' changes and who is here are not shown live.";
  expect(screen.getByText(said === null ? words : `${words} ${said}`)).toBeTruthy();
});

test("a room still being joined pauses nothing", () => {
  room.state = { kind: "joining" };
  mount(`#/artifacts/${ID}`);
  expect(screen.queryByText("Live changes are paused")).toBeNull();
});

test("a control opens its panel beside the artifact, in the address, and pressing it again closes it", () => {
  mount(`#/artifacts/${ID}`);
  const details = tool("Details");
  details.focus();
  fireEvent.click(details);
  const panel = screen.getByRole("complementary", { name: "Details" });
  expect(location.hash).toBe(`#/artifacts/${ID}?panel=details`);
  expect(tool("Details").getAttribute("aria-pressed")).toBe("true");
  // THE FACTS THE HEADER USED TO STACK, now in the panel.
  expect(within(panel).getByText("The quarter's plan.")).toBeTruthy();
  expect(within(panel).getByText("3, the latest")).toBeTruthy();
  // Focus is on the panel's heading, so a screen reader says what opened.
  expect(document.activeElement).toBe(within(panel).getByRole("heading", { name: "Details" }));
  fireEvent.click(tool("Details"));
  expect(screen.queryByRole("complementary")).toBeNull();
  expect(location.hash).toBe(`#/artifacts/${ID}`);
});

test("a link opens on its panel, and leaves focus where the page put it", () => {
  mount(`#/artifacts/${ID}?panel=history`);
  const panel = screen.getByRole("complementary", { name: "Versions and history" });
  expect(within(panel).getByText("The versions")).toBeTruthy();
  expect(panel.contains(document.activeElement)).toBe(false);
});

test("the address an old tab or the people rail had opens the panel it became", async () => {
  mount(`#/artifacts/${ID}?tab=settings`);
  expect(screen.getByRole("complementary", { name: "Settings" })).toBeTruthy();
  await waitFor(() => expect(location.hash).toBe(`#/artifacts/${ID}?panel=settings`));
  cleanup();
  mount(`#/artifacts/${ID}?rail=people`);
  expect(screen.getByRole("complementary", { name: "People here" })).toBeTruthy();
  await waitFor(() => expect(location.hash).toBe(`#/artifacts/${ID}?panel=people`));
});

test("each panel has its key, and the key closes what it opened", () => {
  mount(`#/artifacts/${ID}`);
  press("i");
  expect(screen.getByRole("complementary", { name: "Details" })).toBeTruthy();
  press("h");
  expect(screen.getByRole("complementary", { name: "Versions and history" })).toBeTruthy();
  press("p");
  expect(screen.getByRole("complementary", { name: "People here" })).toBeTruthy();
  press("p");
  expect(screen.queryByRole("complementary")).toBeNull();
  press("s");
  expect(screen.getByText("The share dialog")).toBeTruthy();
});

// AN OLDER VERSION WAS ONLY A TINTED CHIP: nothing said why a deck's Edit
// had gone, or offered the way back.
test("an older version says so, with the way back to the latest", () => {
  mount(`#/artifacts/${ID}?version=1`);
  expect(screen.getByText(/You are looking at version 1, an older version/)).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: "Show the latest" }));
  expect(location.hash).toBe(`#/artifacts/${ID}`);
  expect(screen.queryByText(/an older version/)).toBeNull();
});

// SHOW LATEST beside an older version's chip, and none beside the latest.
test("an older version has Show latest beside its chip, which shows the latest", () => {
  mount(`#/artifacts/${ID}?version=1`);
  fireEvent.click(screen.getByRole("button", { name: "Show latest" }));
  expect(location.hash).toBe(`#/artifacts/${ID}`);
  expect(screen.queryByRole("button", { name: "Show latest" })).toBeNull();
});

// THE COMMENT TOOL IS DRAWN AS THE PIN IT PLACES, not as a chat bubble.
test("the Comment tool carries the comment pin's glyph", () => {
  detail = { ...detail, kind: "html" } as ArtifactDetail;
  mount(`#/artifacts/${ID}`);
  const paths = [...tool("Comment").querySelectorAll("svg path")].map((p) => p.getAttribute("d"));
  expect(paths).toEqual(["M3 21V12a9 9 0 1 1 9 9Z", "M12 8v8M8 12h8"]);
});

// A READER SIGNED IN WITH NO SEAT saw a People panel of everybody but
// themselves: "You" was drawn only from a seat.
test("the People panel starts with the reader, seat or none", () => {
  reader.login = "token:review";
  mount(`#/artifacts/${ID}?panel=people`);
  const panel = screen.getByRole("complementary", { name: "People here" });
  expect(within(panel).getByText("You")).toBeTruthy();
});

// THE ROOM NAMES A SEATLESS READER BY THEIR LOGIN, so their own second tab is
// theirs: compared against the seat alone, it was drawn as somebody else
// they could follow.
test("a seatless reader's own other tab is counted beside You", () => {
  reader.login = "token:review";
  reader.owner = "token:review";
  roomOthers.push({
    session: "s-2",
    seat: "token:review",
    kind: "operator",
    activity: "viewing",
    focus: {},
    at: "2026-10-18T10:00:00Z",
  });
  mount(`#/artifacts/${ID}?panel=people`);
  const panel = screen.getByRole("complementary", { name: "People here" });
  expect(within(panel).getByText("You, 2 tabs")).toBeTruthy();
  expect(within(panel).queryByText("token:review")).toBeNull();
});

test("Data is a control and a key only where the artifact keeps data", () => {
  mount(`#/artifacts/${ID}`);
  expect(within(screen.getByRole("banner")).queryByRole("button", { name: "Data" })).toBeNull();
  press("d");
  expect(screen.queryByRole("complementary")).toBeNull();
  cleanup();
  detail = { ...detail, kind: "sheet" } as ArtifactDetail;
  vi.mocked(useDataStore).mockReturnValue({ schema: null, docsOf: () => [] } as never);
  mount(`#/artifacts/${ID}`);
  press("d");
  const panel = screen.getByRole("complementary", { name: "Data" });
  expect(within(panel).getByText("The rows")).toBeTruthy();
  // A table the side cannot hold is expanded to the whole workspace, in the address.
  fireEvent.click(within(panel).getByRole("button", { name: "Expand to the full view" }));
  expect(location.hash).toBe(`#/artifacts/${ID}?panel=data&expand=1`);
});

// THE SHEET AND THE DATA PANEL OFFER A RETRY of a write nobody could confirm,
// so the store they draw keeps such a write for it.
test("the store the sheet and the Data panel draw offers their Retry", () => {
  detail = { ...detail, kind: "sheet" } as ArtifactDetail;
  mount(`#/artifacts/${ID}`);
  expect(useDataStore).toHaveBeenCalledWith(ID, { via: "dashboard" }, true, { offersRetry: true });
});

test("a sheet's version names nothing a reader sees change, so it draws no chip", () => {
  detail = { ...detail, kind: "sheet" } as ArtifactDetail;
  mount(`#/artifacts/${ID}`);
  expect(screen.queryByRole("button", { name: /^Versions:/ })).toBeNull();
  // AND ITS PANEL PROMISES NO VERSIONS: it is the sheet's History.
  fireEvent.click(tool("History"));
  expect(screen.getByRole("complementary", { name: "History" })).toBeTruthy();
});

test("Escape from inside a panel closes it and hands focus back to its control", () => {
  mount(`#/artifacts/${ID}`);
  const details = tool("Details");
  details.focus();
  fireEvent.click(details);
  const heading = screen.getByRole("heading", { name: "Details" });
  fireEvent.keyDown(heading, { key: "Escape" });
  expect(screen.queryByRole("complementary")).toBeNull();
  expect(document.activeElement).toBe(tool("Details"));
});

test("a kind's views are drawn in the bar and its rows in More", () => {
  mount(`#/artifacts/${ID}`);
  const bar = screen.getByRole("banner");
  const views = within(bar.querySelector(".crewlet-artifact-bar__modes") as HTMLElement);
  fireEvent.click(views.getByRole("radio", { name: "Grid" }));
  expect(onMode).toHaveBeenCalledWith("grid");
  const wideMore = [...bar.querySelectorAll(".crewlet-artifact-bar__wide")]
    .map((el) => within(el as HTMLElement).queryByRole("button", { name: /^More for/ }))
    .find(Boolean)!;
  fireEvent.click(wideMore);
  const menu = screen.getByRole("menu");
  expect(within(menu).getByRole("menuitem", { name: "Print or save as PDF" })).toBeTruthy();
  expect(within(menu).getByRole("menuitem", { name: "Rename" })).toBeTruthy();
  expect(within(menu).getByRole("menuitem", { name: "Move to the trash" })).toBeTruthy();
});

// THE SAME ACTIONS ON THE CARD AND THE PAGE: the card's menu files an
// artifact with Move to…, and its own More did not, so where it was kept
// could be changed from the gallery and never from the artifact.
test("More files the artifact with Move to…, as its card's menu does", () => {
  mount(`#/artifacts/${ID}`);
  expect(moreRows("wide")).toContain("Move to…");
  const bar = screen.getByRole("banner");
  const wideMore = [...bar.querySelectorAll(".crewlet-artifact-bar__wide")]
    .map((el) => within(el as HTMLElement).queryByRole("button", { name: /^More for/ }))
    .find(Boolean)!;
  fireEvent.click(wideMore);
  fireEvent.click(within(screen.getByRole("menu")).getByRole("menuitem", { name: "Move to…" }));
  expect(screen.getByRole("dialog", { name: /^Move “/ })).toBeTruthy();
});

test("the title is renamed in place, through the same route Settings renames by", async () => {
  const sent: { method: string; path: string; body: unknown }[] = [];
  Object.defineProperty(globalThis, "fetch", {
    writable: true,
    value: vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      sent.push({
        method: init?.method ?? "GET",
        path: new URL(String(input), "http://engine.test").pathname,
        body: typeof init?.body === "string" ? JSON.parse(init.body) : null,
      });
      return new Response("{}", { status: 200, headers: { "Content-Type": "application/json" } });
    }),
  });
  mount(`#/artifacts/${ID}`);
  const heading = screen.getByRole("heading", { level: 1 });
  fireEvent.click(within(heading).getByRole("button", { name: "Q4 roadmap" }));
  const field = screen.getByRole("textbox", { name: "Title" });
  fireEvent.change(field, { target: { value: "Q4 plan" } });
  await act(async () => {
    fireEvent.keyDown(field, { key: "Enter" });
  });
  expect(sent).toContainEqual({
    method: "PATCH",
    path: `/artifacts/${ID}`,
    body: { title: "Q4 plan" },
  });
  expect(refetch).toHaveBeenCalled();
});

test("Open in new tab opens the standalone page at the version on show, with no opener", () => {
  const open = vi.spyOn(window, "open").mockReturnValue(null);
  mount(`#/artifacts/${ID}?version=2`);
  fireEvent.click(tool("Open in new tab"));
  const standalone = `${location.origin}${location.pathname}#/artifacts/${ID}/standalone?version=2`;
  expect(open).toHaveBeenCalledWith(standalone, "_blank", "noopener");
  // THE SAME ACTION IN MORE, once in each arrangement: folded, the button is that row.
  expect(moreRows("wide").filter((row) => row === "Open in new tab")).toHaveLength(1);
  expect(moreRows("narrow").filter((row) => row === "Open in new tab")).toHaveLength(1);
  open.mockRestore();
});

test("the standalone page leads back to the gallery and offers no second new tab", () => {
  const folder = "0192f2c4-5555-7000-8000-000000000005";
  folders = [{ id: folder, root: folder, name: "Marketing", depth: 0, status: "live" }];
  detail = { ...detail, folder } as ArtifactDetail;
  // IN THE FRAME the way back is the folder it is kept in; on its own page, the gallery.
  mount(`#/artifacts/${ID}`);
  expect(screen.getByRole("link", { name: "Back to Marketing" })).toBeTruthy();
  cleanup();
  mount(`#/artifacts/${ID}/standalone`, true);
  const bar = screen.getByRole("banner");
  expect(within(bar).getByRole("heading", { level: 1, name: "Q4 roadmap" })).toBeTruthy();
  expect(within(bar).getByRole("link", { name: "Back to artifacts" }).getAttribute("href")).toBe(
    "#/artifacts",
  );
  expect(within(bar).queryByRole("button", { name: "Open in new tab" })).toBeNull();
  expect(moreRows("wide")).not.toContain("Open in new tab");
  expect(moreRows("narrow")).not.toContain("Open in new tab");
  // EVERYTHING ELSE IS THE SAME PAGE: its panels open over the artifact as they do in the frame.
  fireEvent.click(tool("Details"));
  expect(location.hash).toBe(`#/artifacts/${ID}/standalone?panel=details`);
  expect(screen.getByRole("complementary", { name: "Details" })).toBeTruthy();
  expect(screen.getByText("The artifact itself")).toBeTruthy();
});

// COMMENTS: a panel and its key like every other, and Comment mode a tool of
// the bar on the kinds whose parts take a comment.
test("Comments is a panel with its key, and the bar's control says how many threads are open", () => {
  threads = {
    artifact: ID,
    version: 3,
    head: 3,
    counts: { open: 2, resolved: 1, outdated: 0 },
    can_comment: true,
    role: "owner",
    threads: [],
  };
  mount(`#/artifacts/${ID}`);
  expect(tool("Comments, 2 open").getAttribute("aria-keyshortcuts")).toBe("C");
  press("c");
  expect(screen.getByRole("complementary", { name: "Comments" })).toBeTruthy();
  expect(location.hash).toBe(`#/artifacts/${ID}?panel=comments`);
  press("c");
  expect(screen.queryByRole("complementary")).toBeNull();
});

// THE THREADS COME A PAGE AT A TIME: the panel reads every later page and
// counts them all, so a long discussion is never shown cut at its first page.
// Mutations, each red: the panel stops after the first page; a later page's
// counts are not added.
test("the threads' later pages are read and counted with the first", async () => {
  const page = {
    artifact: ID,
    version: 3,
    head: 3,
    can_comment: true,
    role: "owner",
    threads: [],
  };
  threads = { ...page, counts: { open: 2, resolved: 0, outdated: 0 }, next: "c1" };
  laterThreads.push({ ...page, counts: { open: 1, resolved: 0, outdated: 0 } });
  mount(`#/artifacts/${ID}`);
  await waitFor(() => expect(tool("Comments, 3 open")).toBeTruthy());
});

test("Comment mode starts from Shift+C on a page, says so above it, and Escape or Done ends it", () => {
  detail = { ...detail, kind: "html" } as ArtifactDetail;
  mount(`#/artifacts/${ID}`);
  expect(tool("Comment").getAttribute("aria-pressed")).toBe("false");
  act(() => {
    window.dispatchEvent(
      new KeyboardEvent("keydown", { key: "C", shiftKey: true, bubbles: true, cancelable: true }),
    );
  });
  expect(screen.getByText(/Click a section or a point of the page/)).toBeTruthy();
  expect(tool("Stop commenting").getAttribute("aria-pressed")).toBe("true");
  act(() => {
    document.body.dispatchEvent(
      new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }),
    );
  });
  expect(screen.queryByText(/Click a section or a point of the page/)).toBeNull();
  fireEvent.click(tool("Comment"));
  fireEvent.click(screen.getByRole("button", { name: "Done" }));
  expect(screen.queryByText(/Click a section or a point of the page/)).toBeNull();
});

test("a kind with no parts to place on has no Comment tool, and its comments are the panel's", () => {
  mount(`#/artifacts/${ID}`);
  detail = { ...detail, kind: "doc" } as ArtifactDetail;
  cleanup();
  mount(`#/artifacts/${ID}`);
  const bar = screen.getByRole("banner");
  expect(within(bar).queryByRole("button", { name: "Comment" })).toBeNull();
  expect(tool("Comments")).toBeTruthy();
});

test("a reader below commenter has the Comment tool held, saying why, and its key does nothing", () => {
  detail = { ...detail, kind: "design", role: "viewer" } as ArtifactDetail;
  denied.add("commenter");
  mount(`#/artifacts/${ID}`);
  const comment = tool("Comment");
  expect(comment.getAttribute("aria-disabled")).toBe("true");
  expect(document.body.textContent).toContain("Commenting needs the “Can comment” role");
  act(() => {
    window.dispatchEvent(
      new KeyboardEvent("keydown", { key: "C", shiftKey: true, bubbles: true, cancelable: true }),
    );
  });
  expect(screen.queryByText(/Click a point on a board/)).toBeNull();
});
