/**
 * The Artifacts gallery: its three sections and the earlier sections'
 * addresses, the Make row, the grid by default and the list remembered, who a
 * card and a row name, which columns a section draws, what a row in the trash
 * offers, and where the listing's controls stand.
 *
 * WHAT IS HELD HERE IS THE GALLERY: the engine's answers are stood in for by
 * `useQuery`, and every live preview draws its stand-in, since jsdom has no
 * IntersectionObserver and `GalleryPreview` has its own suite.
 */

import { cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { LayerHost, ToastProvider } from "@crewlethq/ui";

import { ArtifactGallery } from "./Gallery.tsx";
import { noMatch } from "./listing.tsx";
import { AppAnnouncer } from "~/app/announcer.tsx";
import { Router } from "~/app/router.tsx";
import type { ArtifactSection } from "~/app/routes.ts";
import { useQuery } from "~/lib/useQuery.ts";
import type { ArtifactListItem } from "~/protocol/index.ts";
import { STORAGE_KEYS } from "~/lib/storage.ts";

vi.mock("~/lib/useQuery.ts", () => ({ useQuery: vi.fn() }));
vi.mock("~/lib/useRest.ts", () => ({ useRest: () => ({ data: null }) }));
vi.mock("~/lib/store-hooks.ts", async () => {
  const actual =
    await vi.importActual<typeof import("~/lib/store-hooks.ts")>("~/lib/store-hooks.ts");
  return { ...actual, useClient: () => ({ socket: { query: vi.fn() } }), useOrg: () => null };
});
vi.mock("~/lib/viewer.ts", async () => {
  const actual = await vi.importActual<typeof import("~/lib/viewer.ts")>("~/lib/viewer.ts");
  return {
    ...actual,
    useViewer: () => ({ owner: "token:review", admin: viewerAdmin, handle: "" }),
    // THE GRANTS A GATED LINK WOULD ASK WITH, the same reader's.
    useHeldReading: () => ({ login: "token:review", grants: viewerAdmin ? ["admin"] : [] }),
    useHeldGrants: () => (viewerAdmin ? ["admin"] : []),
  };
});
vi.mock("~/lib/artifacts/access.ts", async () => {
  const actual = await vi.importActual<typeof import("~/lib/artifacts/access.ts")>(
    "~/lib/artifacts/access.ts",
  );
  return {
    ...actual,
    useArtifactAccess: () =>
      authoring
        ? { can: true, as: "token:review", acts: [] }
        : {
            can: false,
            block: "no_access",
            reason: "This change needs Artifacts access. An admin can give it to you.",
          },
  };
});
vi.mock("~/lib/artifacts/pinToggle.ts", () => ({
  usePinToggle: () => ({ label: "Pin to your sidebar", toggle: vi.fn(), pinned: false }),
}));

function row(over: Partial<ArtifactListItem>): ArtifactListItem {
  return {
    id: "a1",
    kind: "doc",
    title: "Architecture notes",
    owner: "token:review",
    owner_kind: "operator",
    head_number: 1,
    role: "owner",
    status: "live",
    capabilities: [],
    share_count: 0,
    created_by: { name: "token:review", kind: "operator" },
    updated_by: { name: "token:review", kind: "operator" },
    created_at: "2026-10-18T10:00:00Z",
    updated_at: "2026-10-18T10:00:00Z",
    trashed_at: "0001-01-01T00:00:00Z",
    opened_at: "0001-01-01T00:00:00Z",
    ...over,
  } as ArtifactListItem;
}

let items: ArtifactListItem[];
/** Whether the reader may make an artifact (`useArtifactAccess`'s `can`). */
let authoring = true;
/** The reader is an administrator, the one a storage pointer would be for. */
let viewerAdmin = false;

beforeEach(() => {
  items = [
    row({}),
    row({ id: "a2", title: "Vendor scorecard", kind: "sheet", owner: "maya", role: "editor" }),
  ];
  vi.mocked(useQuery).mockImplementation(((what: string, params?: { pinned?: boolean }) => {
    const data =
      what === "artifacts" ? { contents: params?.pinned ? [] : items, total: items.length } : null;
    return { data, loading: false, error: null, refusal: null, refetch: vi.fn() };
  }) as never);
});

afterEach(() => {
  cleanup();
  localStorage.clear();
  authoring = true;
  viewerAdmin = false;
});

/** The list shape, as a reader who chose it on this browser before. */
function asList() {
  localStorage.setItem(STORAGE_KEYS.artifactsShape, "list");
}

function mount(section: ArtifactSection, hash = "#/artifacts") {
  location.hash = hash;
  return render(
    <Router>
      <LayerHost>
        <ToastProvider>
          <ArtifactGallery section={section} />
        </ToastProvider>
      </LayerHost>
      <AppAnnouncer />
    </Router>,
  );
}

function headers(): string[] {
  return screen.getAllByRole("columnheader").map((h) => h.textContent ?? "");
}

test("the reader's own artifact is owned by You, and anybody else's by their name", () => {
  asList();
  mount("all");
  const grid = document.body;
  // It said "token:review", the credential's spelling, on every row.
  expect(within(grid).queryByText("token:review")).toBeNull();
  const own = within(grid)
    .getByText("Architecture notes")
    .closest(".crewlet-data-grid__row") as HTMLElement;
  expect(within(own).getByText("You")).toBeTruthy();
  const theirs = within(grid)
    .getByText("Vendor scorecard")
    .closest(".crewlet-data-grid__row") as HTMLElement;
  expect(within(theirs).getByText("maya")).toBeTruthy();
  expect(within(theirs).getByText("Can edit")).toBeTruthy();
});

// A ROW READS AS THE GRID'S CARD DOES: the kind's mark on its tint, the
// title over the kind's word and the description, who can open it in words,
// and the owner's badge beside their name. The kind is printed under the
// title, so there is no Type column to repeat it.
test("a list row draws the kind's mark, the kind and description under the title, its access and its owner's badge", () => {
  asList();
  items = [
    row({ description: "How the engine replicates its estate" }),
    row({
      id: "a2",
      title: "Vendor scorecard",
      kind: "sheet",
      owner: "maya",
      role: "editor",
      share_count: 2,
      shares: [{ audience: { kind: "company" } }] as never,
    }),
  ];
  mount("all");
  expect(headers()).toEqual([
    "Name",
    "Access",
    "Owner",
    "Folder",
    "Your role",
    "Edited",
    "Actions",
  ]);
  const own = screen
    .getByText("Architecture notes")
    .closest(".crewlet-data-grid__row") as HTMLElement;
  expect(own.querySelector(".crewlet-artifact-name__mark.crewlet-kind--doc")).not.toBeNull();
  expect(own.querySelector(".crewlet-artifact-name__detail")?.textContent).toBe(
    "Doc·, How the engine replicates its estate",
  );
  expect(within(own).getByText("Private")).toBeTruthy();
  const theirs = screen
    .getByText("Vendor scorecard")
    .closest(".crewlet-data-grid__row") as HTMLElement;
  expect(theirs.querySelector(".crewlet-artifact-name__mark.crewlet-kind--sheet")).not.toBeNull();
  expect(theirs.querySelector(".crewlet-artifact-name__detail")?.textContent).toBe("Sheet");
  expect(within(theirs).getByText("Company")).toBeTruthy();
  expect(theirs.querySelector(".crewlet-table-cell__entity .crewlet-avatar")).not.toBeNull();
});

// WHERE IT IS KEPT, as the reader sees the tree: a folder's path in words,
// or the top level for one in no folder they can see.
test("a list row names the folder it is kept in, or the top level", () => {
  asList();
  items = [row({ folder_path: "Marketing/Q4 review/" }), row({ id: "a2", title: "Loose notes" })];
  mount("all");
  const filed = screen
    .getByText("Architecture notes")
    .closest(".crewlet-data-grid__row") as HTMLElement;
  expect(within(filed).getByText("Marketing › Q4 review")).toBeTruthy();
  const loose = screen.getByText("Loose notes").closest(".crewlet-data-grid__row") as HTMLElement;
  expect(within(loose).getByText("Top level")).toBeTruthy();
});

// PICKING IS A MODE: Select puts a box on every card, a card's body then
// picks rather than opens, and the bar says how many with Move to….
test("Select draws a box on every card and a bar to move what is picked; the trash offers none", () => {
  mount("all");
  expect(screen.getByRole("link", { name: "Architecture notes" })).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: "Select" }));
  // WHILE CHOOSING, A CARD PICKS rather than opens: its body is no link.
  expect(screen.queryByRole("link", { name: "Architecture notes" })).toBeNull();
  fireEvent.click(screen.getByRole("checkbox", { name: "Select Architecture notes" }));
  const bar = screen.getByRole("toolbar", { name: "Selection" });
  expect(bar.textContent).toContain("1 selected");
  expect(within(bar).getByRole("button", { name: "Move to…" })).toBeTruthy();
  fireEvent.click(within(bar).getByRole("button", { name: "Clear" }));
  expect(screen.queryByRole("toolbar", { name: "Selection" })).toBeNull();
  cleanup();
  mount("yours", "#/artifacts/yours?status=trashed");
  expect(screen.queryByRole("button", { name: "Select" })).toBeNull();
});

test("Yours draws no owner and no role, which would say You and Owner on every row", () => {
  asList();
  mount("yours", "#/artifacts/yours");
  expect(headers()).toEqual(["Name", "Access", "Folder", "Edited", "Actions"]);
});

test("the trash says when each went in and when it goes for good, and offers a restore and no pin", () => {
  asList();
  items = [row({ status: "trashed", trashed_at: "2026-10-18T10:00:00Z", title: "Old draft" })];
  mount("yours", "#/artifacts/yours?status=trashed");
  expect(headers()).toEqual(["Name", "Trashed", "Deleted for good", "Actions"]);
  expect(screen.getByText(/Only you see your trash/)).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: "More for “Old draft”" }));
  expect(screen.queryByRole("menuitem", { name: "Pin to your sidebar" })).toBeNull();
  expect(screen.getByRole("menuitem", { name: "Restore" })).toBeTruthy();
  expect(screen.getByRole("menuitem", { name: "Copy link" })).toBeTruthy();
});

// WHAT A MISSING ACCESS HOLDS BACK IS SAID ON THE PAGE, as Doclet and Gitlet
// say theirs: the gallery stays open to a reader without Artifacts access (a
// share alone admits them), and New held with a pointer's title alone was the
// only sign that making one needs access.
test("a reader without Artifacts access is told on the page that making one needs it", () => {
  authoring = false;
  mount("all");
  expect(
    screen.getByText(
      /^Making an artifact needs Artifacts access\. An admin can give it to you\. What is shared with you opens here all the same\.$/,
    ),
  ).toBeTruthy();
  cleanup();
  authoring = true;
  mount("all");
  expect(screen.queryByText(/^Making an artifact needs/)).toBeNull();
});

// SAID ONCE: the line over the trash says who sees it and how long an
// artifact stays, and the empty state under it does not repeat it.
test("an empty trash says how long an artifact stays once, and how one gets there", () => {
  items = [];
  mount("yours", "#/artifacts/yours?status=trashed");
  expect(screen.getByText("Nothing in the trash")).toBeTruthy();
  expect(screen.getAllByText(/30 days/)).toHaveLength(1);
  expect(screen.getByText(/from its More menu waits here/)).toBeTruthy();
});

// A ROW OPENS ON A PAGE OF ITS OWN in a new tab, with no opener; the trash's rows do not.
test("a row's More opens the artifact's standalone page in a new tab", () => {
  asList();
  const id = "0192f2c4-7777-7000-8000-000000000007";
  items = [row({ id, title: "Launch plan" })];
  const open = vi.spyOn(window, "open").mockReturnValue(null);
  mount("all");
  fireEvent.click(screen.getByRole("button", { name: "More for “Launch plan”" }));
  fireEvent.click(screen.getByRole("menuitem", { name: "Open in new tab" }));
  expect(open).toHaveBeenCalledWith(
    `${location.origin}${location.pathname}#/artifacts/${id}/standalone`,
    "_blank",
    "noopener",
  );
  open.mockRestore();
  cleanup();
  items = [
    row({ id, title: "Launch plan", status: "trashed", trashed_at: "2026-10-18T10:00:00Z" }),
  ];
  mount("yours", "#/artifacts/yours?status=trashed");
  fireEvent.click(screen.getByRole("button", { name: "More for “Launch plan”" }));
  expect(screen.queryByRole("menuitem", { name: "Open in new tab" })).toBeNull();
});

// THE TOGGLE SAYS IT IS ONE: the kit's Button takes `pressed`, and an
// `aria-pressed` passed beside it was overwritten with nothing.
test("the type, the order, the trash and the shape are the toolbar's, and the bar keeps the field and New", () => {
  mount("yours", "#/artifacts/yours");
  const toolbar = document.querySelector(".toolbar") as HTMLElement;
  expect(within(toolbar).getByRole("button", { name: "Trash" }).getAttribute("aria-pressed")).toBe(
    "false",
  );
  expect(within(toolbar).getByRole("radio", { name: "Grid" })).toBeTruthy();
  expect(within(toolbar).getByRole("radio", { name: "List" })).toBeTruthy();
  expect(within(toolbar).queryByRole("searchbox")).toBeNull();
  expect(screen.getByRole("searchbox", { name: "Search artifacts" })).toBeTruthy();
});

// THE HEADS ASK THE ENGINE, which orders the whole listing: sorted here, a head
// would order the page loaded under an arrow that reads as the whole. The engine
// reads each order one way, so a second press goes back to the default rather
// than asking for a reverse nobody can answer. Mutation: drop `onSortChange`
// from the grid, or pass the kit's ask straight on.
test("a list's Name and Edited heads ask the engine for its order, and write the one sort= the menu reads", () => {
  asList();
  items = [row({}), row({ id: "a2", title: "Vendor scorecard" })];
  mount("all");
  const asked = () =>
    vi
      .mocked(useQuery)
      .mock.calls.filter(([what, params]) => what === "artifacts" && !params?.pinned)
      .at(-1)?.[1];
  const head = (name: string) => screen.getByRole("button", { name: new RegExp(`^${name}`) });
  const column = (name: string) => head(name).closest("[role=columnheader]") as HTMLElement;

  expect(asked()).toMatchObject({ sort: "updated" });
  expect(column("Edited").getAttribute("aria-sort")).toBe("descending");

  fireEvent.click(head("Name"));
  expect(location.hash).toContain("sort=title");
  expect(asked()).toMatchObject({ sort: "title" });
  expect(column("Name").getAttribute("aria-sort")).toBe("ascending");
  expect(column("Edited").getAttribute("aria-sort")).toBeNull();

  fireEvent.click(head("Name"));
  expect(location.hash).not.toContain("sort=");
  expect(asked()).toMatchObject({ sort: "updated" });

  // A COLUMN THE ENGINE HAS NO ORDER FOR IS NO BUTTON (Access, Owner, Your role).
  expect(screen.queryByRole("button", { name: /^Owner/ })).toBeNull();
  expect(screen.queryByRole("button", { name: /^Access/ })).toBeNull();
});

// AN ORDER WITH NO COLUMN stays the menu's: no head may claim it.
test("under an order no column draws, no head is marked", () => {
  asList();
  mount("all", "#/artifacts?sort=created");
  for (const head of screen.getAllByRole("columnheader")) {
    expect(head.getAttribute("aria-sort")).toBeNull();
  }
});

// ONE GRID, ONE HEAD: two grids stood a column at two places. The pins are read
// in the reader's order and are not counted as rows missing from the rest.
// Mutation: draw two grids, or leave the pins in the total.
test("a list's pins and the rest are bands of one grid, in the order the reader chose", () => {
  asList();
  vi.mocked(useQuery).mockImplementation(((what: string, params?: { pinned?: boolean }) => {
    const data =
      what === "artifacts"
        ? {
            contents: params?.pinned ? [items[1]!] : items,
            total: items.length,
          }
        : null;
    return { data, loading: false, error: null, refusal: null, refetch: vi.fn() };
  }) as never);
  mount("all", "#/artifacts?sort=title");
  const table = screen.getByRole("table");
  const bands = within(table)
    .getAllByRole("rowheader")
    .map((b) => b.textContent ?? "");
  expect(bands[0]).toMatch(/^Pinned/);
  expect(bands[1]).toMatch(/^Recent/);
  const pinnedAsk = vi
    .mocked(useQuery)
    .mock.calls.find(([what, params]) => what === "artifacts" && params?.pinned)?.[1];
  expect(pinnedAsk).toMatchObject({ sort: "title" });
  expect(table.textContent).not.toMatch(/\d of \d/);
});

test("the trash is Yours alone", () => {
  mount("all");
  expect(screen.queryByRole("button", { name: "Trash" })).toBeNull();
  cleanup();
  mount("shared", "#/artifacts/shared");
  expect(screen.queryByRole("button", { name: "Trash" })).toBeNull();
});

// THE GRID IS THE DEFAULT, and the list a choice this browser remembers: the
// address does not carry it, so a pasted link opens in the reader's own shape.
test("the gallery opens as a grid, and a reader's choice of the list is remembered here", () => {
  mount("all");
  expect(screen.getByRole("radio", { name: "Grid" }).getAttribute("aria-checked")).toBe("true");
  expect(
    screen.getByRole("link", { name: "Architecture notes" }).closest(".artifacts-cards"),
  ).not.toBeNull();
  fireEvent.click(screen.getByRole("radio", { name: "List" }));
  expect(localStorage.getItem(STORAGE_KEYS.artifactsShape)).toBe("list");
  expect(location.hash).not.toContain("shape");
  cleanup();
  mount("all");
  expect(screen.getByRole("radio", { name: "List" }).getAttribute("aria-checked")).toBe("true");
  expect(headers()[0]).toBe("Name");
  fireEvent.click(screen.getByRole("radio", { name: "Grid" }));
  expect(localStorage.getItem(STORAGE_KEYS.artifactsShape)).toBeNull();
});

test("the Make row offers every kind on All and Yours, each opening its kind's own page", () => {
  mount("all");
  const make = screen.getByRole("region", { name: "Start a new artifact" });
  const tiles = within(make).getAllByRole("link");
  // NAMED BY THE TITLE EACH SHOWS, in its own words rather than a label laid
  // over them (axe label-content-name-mismatch), in the row's order. ONE NAME
  // PER KIND, the New menu's: a doc is a "Doc" on both.
  const kinds = ["Doc", "Slides", "Design", "Dashboard", "HTML", "Sheet"];
  expect(kinds.map((kind) => within(make).getByRole("link", { name: kind }))).toEqual(tiles);
  for (const tile of tiles) expect(tile.hasAttribute("aria-label")).toBe(false);
  // WHAT EACH IS FOR is read as the link's description, never run into its name.
  const described = (t: HTMLElement) =>
    document.getElementById(t.getAttribute("aria-describedby") ?? "")?.textContent;
  expect(described(tiles[3]!)).toBe("Live figures");
  expect(tiles[0]!.getAttribute("href")).toBe("#/artifacts/new/doc");
  expect(tiles[5]!.getAttribute("href")).toBe("#/artifacts/new/sheet");
  cleanup();
  mount("yours", "#/artifacts/yours");
  expect(screen.getByRole("region", { name: "Start a new artifact" })).toBeTruthy();
});

// NEW IS A MENU OF THE KINDS, in the Make row's order, each row opening that
// kind's page: there is no generic page that asks for the type first. A
// folder comes first, set apart, as on a folder's page: the gallery is where
// a reader with no folder yet looks for the first one.
test("New opens a menu of every kind, each going to its own create page", () => {
  mount("all");
  fireEvent.click(screen.getByRole("button", { name: "New artifact" }));
  const rows = screen.getAllByRole("menuitem");
  expect(rows.map((r) => r.textContent)).toEqual([
    "Folder",
    "Doc",
    "Slides",
    "Design",
    "Dashboard",
    "HTML",
    "Sheet",
  ]);
  fireEvent.click(screen.getByRole("menuitem", { name: "Slides" }));
  expect(location.hash).toBe("#/artifacts/new/slides");
});

// Mutation: drop `onNewFolder` from the gallery's New and the menu holds the
// kinds alone, so a folder can be made only from the Folders section or by
// typing a name into Move to….
test("New's Folder opens New folder at the top level, asking who sees it", () => {
  mount("all");
  fireEvent.click(screen.getByRole("button", { name: "New artifact" }));
  fireEvent.click(screen.getByRole("menuitem", { name: "Folder" }));
  const dialog = screen.getByRole("dialog", { name: "New folder" });
  expect(within(dialog).getByRole("textbox", { name: "Name" })).toBeTruthy();
  expect(within(dialog).getByRole("radiogroup", { name: "Who can see this folder" })).toBeTruthy();
});

test("the Make row steps aside on Shared with you, in the trash and for a search", () => {
  mount("shared", "#/artifacts/shared");
  expect(screen.queryByRole("region", { name: "Start a new artifact" })).toBeNull();
  cleanup();
  mount("yours", "#/artifacts/yours?status=trashed");
  expect(screen.queryByRole("region", { name: "Start a new artifact" })).toBeNull();
  cleanup();
  mount("all", "#/artifacts?q=vendor");
  expect(screen.queryByRole("region", { name: "Start a new artifact" })).toBeNull();
});

test("an earlier gallery's address is rewritten in place to the section it became", () => {
  mount("yours", "#/artifacts/mine?kind=sheet");
  expect(location.hash).toBe("#/artifacts/yours?kind=sheet");
  cleanup();
  mount("all", "#/artifacts/company");
  expect(location.hash).toBe("#/artifacts");
});

test("pins stand above the rest on All, as a group of their own", () => {
  vi.mocked(useQuery).mockImplementation(((what: string, params?: { pinned?: boolean }) => {
    const data =
      what === "artifacts"
        ? { contents: params?.pinned ? [items[1]!] : items, total: items.length }
        : null;
    return { data, loading: false, error: null, refusal: null, refetch: vi.fn() };
  }) as never);
  mount("all");
  const pinned = screen.getByRole("region", { name: "Pinned" });
  expect(within(pinned).getByRole("link", { name: "Vendor scorecard" })).toBeTruthy();
  const recent = screen.getByRole("region", { name: "Recent" });
  expect(within(recent).queryByRole("link", { name: "Vendor scorecard" })).toBeNull();
  expect(within(recent).getByRole("link", { name: "Architecture notes" })).toBeTruthy();
});

test("a card names no owner on the reader's own, and its changer only when that is somebody else", () => {
  items = [
    row({}),
    row({
      id: "a2",
      title: "Vendor scorecard",
      owner: "maya",
      updated_by: { name: "token:review", kind: "operator" },
    }),
  ];
  mount("all");
  const own = screen.getByRole("link", { name: "Architecture notes" });
  expect(own.textContent).not.toContain("token:review");
  expect(own.textContent).not.toContain(" by ");
  const theirs = screen.getByRole("link", { name: "Vendor scorecard" });
  expect(theirs.textContent).toContain("maya");
  expect(theirs.textContent).toContain("by you");
});

test("a card says who can open it, and its menu stands beside its link", () => {
  items = [
    row({}),
    row({
      id: "a2",
      title: "Company handbook",
      share_count: 1,
      shares: [
        {
          audience: { kind: "company" },
          role: "viewer",
          granted_by: { name: "token:review", kind: "operator" },
          granted_at: "2026-10-18T10:00:00Z",
        },
      ],
    }),
    row({ id: "a3", title: "Team plan", share_count: 2 }),
  ];
  mount("all");
  expect(screen.getByRole("link", { name: "Architecture notes" }).textContent).toContain("Private");
  expect(screen.getByRole("link", { name: "Company handbook" }).textContent).toContain(
    "Shared with the company",
  );
  expect(screen.getByRole("link", { name: "Team plan" }).textContent).toContain("Shared");
  const link = screen.getByRole("link", { name: "Architecture notes" });
  const more = screen.getByRole("button", { name: "More for “Architecture notes”" });
  expect(link.contains(more)).toBe(false);
  fireEvent.click(more);
  for (const name of [
    "Pin to your sidebar",
    "Copy link",
    "Rename",
    "Move to…",
    "Move to the trash",
  ]) {
    expect(screen.getByRole("menuitem", { name })).toBeTruthy();
  }
});

// COPY LINK COPIES THE ARTIFACT'S LINK (ADR-0200) as the engine answered it,
// never the dashboard's own fragment address, which no server sees and which
// ties every shared link to how the dashboard routes its screens. Mutation:
// copy `#/artifacts/<id>` on this origin and the written text is not the link.
test("a card's Copy link copies the artifact's link the engine answered", async () => {
  const link = "https://crewlet.example.com/artifact/0j5vg7a3xgc1nbzj4rt0y1h9x8";
  items = [row({ link })];
  const writeText = vi.fn().mockResolvedValue(undefined);
  const had = Object.getOwnPropertyDescriptor(navigator, "clipboard");
  Object.defineProperty(navigator, "clipboard", { configurable: true, value: { writeText } });
  try {
    mount("all");
    fireEvent.click(screen.getByRole("button", { name: "More for “Architecture notes”" }));
    fireEvent.click(screen.getByRole("menuitem", { name: "Copy link" }));
    expect(await screen.findByText("Link copied")).toBeTruthy();
    expect(writeText.mock.calls).toEqual([[link]]);
  } finally {
    if (had) Object.defineProperty(navigator, "clipboard", had);
    else delete (navigator as unknown as Record<string, unknown>).clipboard;
  }
});

test("the grid's placeholder is the card's own shape while the first page loads", () => {
  vi.mocked(useQuery).mockImplementation((() => ({
    data: null,
    loading: true,
    error: null,
    refusal: null,
    refetch: vi.fn(),
  })) as never);
  mount("all");
  expect(document.querySelectorAll(".crewlet-artifact-card--skeleton").length).toBeGreaterThan(0);
  expect(
    screen.getAllByRole("status").filter((s) => s.textContent === "Loading artifacts"),
  ).toHaveLength(1);
});

test("an empty section says what fills it, and a search that found nothing says what it looked for", () => {
  items = [];
  mount("shared", "#/artifacts/shared");
  expect(screen.getByText("Nothing is shared with you")).toBeTruthy();
  cleanup();
  mount("all", "#/artifacts?q=zzz");
  expect(screen.getByText("Nothing matches “zzz”")).toBeTruthy();
});

// IT SAID "Change the phrase or the type" with no type chosen.
test("a search that found nothing names the phrase, and only the change that could find more", () => {
  expect(noMatch("zzz", "")).toEqual({
    title: "Nothing matches “zzz”",
    hint: "Try another phrase.",
  });
  expect(noMatch("zzz", "sheet").hint).toBe(
    "Only Sheet artifacts were searched. Try another phrase, or choose Every type.",
  );
  expect(noMatch("", "design")).toEqual({
    title: "No Design artifacts here",
    hint: "Choose Every type to see the rest.",
  });
});

// THE EMPTY COPY FOLLOWS THE MAKE ROW: a reader who cannot make an artifact is
// drawn no row, and "Start one above" pointed at nothing. Mutation: choose the
// copy without the access check and the sentence is back.
test("a reader who cannot make an artifact is not told to start one above", () => {
  authoring = false;
  items = [];
  mount("all");
  expect(screen.queryByRole("region", { name: "Start a new artifact" })).toBeNull();
  expect(
    screen.getByText("Artifacts shared with you, your team or the company appear here."),
  ).toBeTruthy();
  expect(screen.queryByText(/Start one above/)).toBeNull();
});

// AN EMPTY ALL SAYS WHAT IT COVERS, never that nothing exists: the listing is
// what the reader owns or is shared with, so it is empty for an administrator
// who acts as no seat while the company holds artifacts. Mutation: say
// "Nothing here yet" again and the first case goes red; drop the
// administrator's way on and the second does.
test("an empty All names what the list covers", () => {
  items = [];
  mount("all");
  expect(screen.getByText("Nothing is yours or shared with you yet")).toBeTruthy();
  expect(screen.queryByText("Nothing here yet")).toBeNull();
  expect(screen.queryByRole("link", { name: /audit log/ })).toBeNull();
});

test("an empty All sends an administrator on to every artifact's history", () => {
  viewerAdmin = true;
  items = [];
  mount("all");
  expect(screen.getByText("Nothing is yours or shared with you yet")).toBeTruthy();
  expect(screen.getByText(/the engine records each one you open/)).toBeTruthy();
  const link = screen.getByRole("link", { name: "See every artifact in the audit log" });
  expect(link.getAttribute("href")).toBe("#/settings/audit?kind=artifacts");
  cleanup();
  // ONLY ALL, and only while it is empty: Yours is about what the reader made.
  mount("yours", "#/artifacts/yours");
  expect(screen.queryByRole("link", { name: /audit log/ })).toBeNull();
  cleanup();
  items = [row({})];
  mount("all");
  expect(screen.queryByRole("link", { name: /audit log/ })).toBeNull();
});

// THE GALLERY ENDS ON ITS ARTIFACTS: the company's storage quotas are
// Settings › File storage's, and All points nowhere at them, not even for the
// administrator that page is for. Mutation: draw the related row back and an
// administrator's All carries a link out of the gallery again.
test("All ends on its artifacts, with no pointer to the company's storage", () => {
  viewerAdmin = true;
  mount("all");
  expect(screen.queryByRole("navigation", { name: "Related" })).toBeNull();
  expect(screen.queryByText("Company storage")).toBeNull();
  expect(document.querySelector('a[href="#/settings/storage"]')).toBeNull();
});
