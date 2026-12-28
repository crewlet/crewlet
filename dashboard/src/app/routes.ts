/**
 * The route table, as ONE pure function from a path to what it addresses.
 *
 * # Why a resolver rather than a switch in the component tree
 *
 * Five things need to know whether a path is a page and which one: the screen
 * dispatch, the breadcrumb, the recents and stars a reader keeps (a stored
 * path that stopped resolving must be dropped rather than drawn as a row that
 * leads to Not Found), the palette's "Go to", and the tests that hold the
 * design doc's route table against the code. The dispatch used to be a nested
 * `switch` in `App.tsx`, which meant the other four each carried an
 * approximation of it — the breadcrumb had its own idea of which tails were
 * valid, and the doc gate had to give up and read three other tables instead,
 * because the switch spelled a route three different ways.
 *
 * So the table is data here, `App.tsx` maps a resolved screen to a component,
 * and everything else asks this function. It imports nothing but `nav.ts`
 * and the artifacts' kind words `nav.ts` already reads, which is what lets
 * `lib/` and a Node test call it.
 *
 * # The sign-in screens resolve too, and to no workspace
 *
 * Signing in, redeeming an invitation, spending a password reset link and
 * enrolling a second factor are drawn OUTSIDE the frame (`FRAMELESS` in `nav.ts`), and they are resolved FIRST,
 * before any workspace is asked: their heads are reserved for them, and a
 * `#/login?next=…` link is a link to a page like any other, which the link
 * gates hold. What they lack is a workspace — `workspace` is `""` — because
 * nothing in the frame draws them, so a recent, a star or a breadcrumb never
 * names one.
 *
 * # What decides a segment
 *
 * Its POSITION and its SHAPE, never a lookup: a route resolves before any
 * answer arrives. Lowercase words are reserved (`nav.ts` `RESERVED_SEGMENTS`);
 * a project or container key is uppercase ([KEY_SHAPE], [CONTAINER_SHAPE]); an
 * item is its key, `KEY-n`, or its id, a uuid ([ID_SHAPE]) — and a segment
 * that is neither is Not Found rather than an item nobody minted. Where two
 * shapes share a segment — a tool page and a tool origin filter — the tail's
 * LENGTH discriminates rather than the word, because a tool name is a third
 * party's string and `servers` is a legal one.
 */

import { OBJECT_ID_HEX_DIGITS } from "~/contract/objectids.ts";
import { isMakeKind, type MakeKind } from "~/lib/artifacts/words.ts";
import {
  framelessOf,
  RESERVED_SEGMENTS,
  workspaceOf,
  type FramelessRoute,
  type Workspace,
} from "./nav.ts";

/**
 * A project or container key IN AN ADDRESS: uppercase. Looser than the grammar
 * a key is written in (`CONTAINER_KEY_PATTERN`) on purpose, because a route
 * only has to tell a key from a lowercase segment, and an address naming no
 * project is answered as none; a key a person types is held to the grammar
 * itself.
 */
export const KEY_SHAPE = /^[A-Z][A-Z0-9_]*$/;
/** An item key: a project key, a dash, a number. */
export const ITEM_KEY_SHAPE = /^[A-Z][A-Z0-9_]*-\d+$/;
/**
 * An id the engine minted: a uuid, as `uuid.UUID` prints it. Every object the
 * engine names by id is one, so a segment in an id's position that is not is
 * nothing the engine could answer for.
 */
export const ID_SHAPE = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;
/**
 * An id in the one spelling the engine mints it in: a uuid ([ID_SHAPE]) in
 * lower case, however the address was typed, and anything else as written.
 * An address admits either case, but what a screen sends back under the id
 * must be the engine's own: a chat room's read state takes no other.
 */
export function mintedID(id: string): string {
  return ID_SHAPE.test(id) ? id.toLowerCase() : id;
}
/**
 * The places under `#/chatlet` that are not a room, each a reserved word. A
 * room is addressed by its uuid ([ID_SHAPE]), so no word here can ever be
 * read as a room, and no room can be shadowed by one.
 */
export const CHAT_VIEWS = [
  "activity",
  "dms",
  "threads",
  "drafts",
  "saved",
  "search",
  "browse",
  "new",
] as const;
export type ChatView = (typeof CHAT_VIEWS)[number];

/**
 * A view's screen: the chat row's section, named `chatlet-{view}` as every
 * other section's screen is named after its row, so the assistant's page
 * context and link table, the lazy chunks and the trail name it one way.
 */
export type ChatViewScreen = `chatlet-${ChatView}`;

/** The screen a view is drawn as. */
export function chatViewScreen(view: ChatView): ChatViewScreen {
  return `chatlet-${view}`;
}

/** The view a screen draws, or null for a screen that is no Chatlet view. */
export function chatViewOf(screen: string): ChatView | null {
  return CHAT_VIEWS.find((view) => screen === `chatlet-${view}`) ?? null;
}
/**
 * A Doclet container key: whatever the engine keeps, which is UPPERCASED on
 * every path that writes one (`doclet.Store` uppercases the key a page is
 * created in and the key `EnsureContainer` makes), so it never holds a
 * lowercase letter. Looser than [KEY_SHAPE] on purpose — a unit's `space:` may
 * carry a dash or start with a digit — and exactly as strict where it matters:
 * every reserved segment is lowercase, so `#/doclet/skills` can never be
 * read as a container called `skills`.
 */
export const CONTAINER_SHAPE = /^[^a-z]+$/;
/**
 * A change's number on its repository: a whole number from 1, as the engine
 * numbers them (`code_repos.next_change`), with no leading zero — `web!042`
 * is no change's reference, so `…/changes/042` is no change's page.
 */
export const CHANGE_NUMBER_SHAPE = /^[1-9][0-9]{0,15}$/;
/**
 * A commit's WHOLE id, as a commit's page names it: forty hex digits, the
 * engine's repositories being object-format sha1 (`gitref.OIDHexLen`). An
 * abbreviation is no page, because the engine's `code_commit` takes none —
 * the object an abbreviation finds can change as objects arrive, and a page
 * is an address that says the same thing tomorrow.
 */
export const COMMIT_ID_SHAPE = new RegExp(`^[0-9a-f]{${OBJECT_ID_HEX_DIGITS}}$`);

/** My work's sections below its queue. */
export type MeSection =
  | "queue"
  | "asked-of-me"
  | "asked-by-me"
  | "unblocked"
  | "holding-up"
  | "collaborating"
  | "watching"
  | "checklist"
  | "reviews";

const ME_SECTIONS: readonly MeSection[] = [
  "asked-of-me",
  "asked-by-me",
  "unblocked",
  "holding-up",
  "collaborating",
  "watching",
  "checklist",
  "reviews",
];

/**
 * The Artifacts gallery's sections: All (its landing, everything the reader
 * can open), Yours and Shared with you, each one of the scopes the engine's
 * listing answers by (`artifactsdomain.ListScope`).
 */
export type ArtifactSection = "all" | "yours" | "shared";

const ARTIFACT_SECTIONS: readonly ArtifactSection[] = ["yours", "shared"];

/**
 * The sections an earlier gallery had, and the section each now lands on: its
 * own artifacts are Yours, and what the whole company or an agent shared is
 * among All. The gallery rewrites such an address in place
 * (`Navigator.replace`), so a link pasted before the change still opens the
 * nearest list and the address bar says the current one.
 */
export const LEGACY_ARTIFACT_SECTIONS: Readonly<Record<string, ArtifactSection>> = {
  mine: "yours",
  company: "all",
  agents: "all",
};

/** A gallery section's address. */
export function artifactSectionPath(section: ArtifactSection): string[] {
  return section === "all" ? ["artifacts"] : ["artifacts", section];
}

/**
 * An artifact's own address in the dashboard, the one `artifactsRoute` reads.
 * It lives here rather than beside the artifacts' REST calls
 * (`lib/artifacts/api.ts`) because the frame draws it (a pinned artifact in
 * the sidebar, a palette hit): a bundler places a module whole, so the frame
 * importing one function from that module carried every artifact write and
 * read into the entry.
 */
export function artifactPath(id: string): string[] {
  return ["artifacts", id];
}

/** The word that opens an artifact on a page of its own, after its id. */
export const ARTIFACT_STANDALONE = "standalone";

/**
 * An artifact on a page of its own: its bar and the artifact, with no sidebar,
 * for a tab opened beside the dashboard. Here for the reason [artifactPath] is.
 */
export function artifactStandalonePath(id: string): string[] {
  return ["artifacts", id, ARTIFACT_STANDALONE];
}

/**
 * The page an address opens: an artifact's standalone page is its artifact's
 * page, so a recent or a star kept from either is the one artifact, and an
 * Inbox item's address is the Inbox.
 */
export function pagePath(path: readonly string[]): string[] {
  const where = resolve([...path]);
  if (where.resolved && where.screen === "inbox") return ["inbox"];
  return where.resolved && where.screen === "artifact" ? artifactPath(where.id) : [...path];
}

/** The kinds of item the Inbox lists, each its row key's prefix and its address's first segment. */
export const INBOX_ITEM_KINDS = [
  "ask",
  "run",
  "seat",
  "condition",
  "notice",
  "change",
  "artifact",
] as const;

export type InboxItemKind = (typeof INBOX_ITEM_KINDS)[number];

/** An Inbox row's key, `<kind>:<id>`: typed so a row of a kind with no address fails the typecheck. */
export type InboxRowKey = `${InboxItemKind}:${string}`;

/** The row key of an Inbox item of `kind`, the one way a row key is built. */
export function inboxRowKey(kind: InboxItemKind, id: string): InboxRowKey {
  return `${kind}:${id}`;
}

/**
 * An Inbox item's address from its row key (`<kind>:<id>`): `#/inbox/<kind>/<id>`, a `/` in an id
 * a segment break. An executor's open question is `run/<turn>` whichever it asks now, an answered
 * one `run/<turn>/<launch>`. Here for the reason [artifactPath] is: Home links to an item.
 */
export function inboxItemPath(key: string): string[] {
  const cut = key.indexOf(":");
  const kind = key.slice(0, cut);
  const id = key.slice(cut + 1);
  if (cut <= 0 || !id || !INBOX_ITEM_KINDS.includes(kind as InboxItemKind)) return ["inbox"];
  if (kind !== "run") return ["inbox", kind, ...id.split("/")];
  const at = id.indexOf(":");
  const turn = at < 0 ? id : id.slice(0, at);
  const launch = at < 0 ? "" : id.slice(at + 1);
  return ["inbox", "run", turn, ...(launch ? launch.split("/") : [])];
}

/** The row key an Inbox address's tail (after `inbox`) names, or null where it names none. */
export function inboxItemKey(tail: readonly string[]): string | null {
  const [kind, ...id] = tail;
  if (!kind || id.length === 0 || !INBOX_ITEM_KINDS.includes(kind as InboxItemKind)) return null;
  if (kind === "run")
    return id.length === 1 ? `run:${id[0]}` : `run:${id[0]}:${id.slice(1).join("/")}`;
  return `${kind}:${id.join("/")}`;
}

/**
 * The Folders section's address: the company's top-level folders the reader
 * can see, then what is in none of them. Here for the reason [artifactPath]
 * is: an artifact's page and its Details link to it.
 */
export function artifactFoldersPath(): string[] {
  return ["artifacts", "folders"];
}

/**
 * A folder's page, by its id, never by its path: the id the engine minted
 * survives a rename and a move, so a link pasted in chat still opens it.
 * Here for the reason [artifactPath] is.
 */
export function artifactFolderPath(id: string): string[] {
  return ["artifacts", "folders", id];
}

/**
 * Company › Structure, its two tabs: the Org chart (the row's own address) and
 * the Table. Both are the org builder, so they are where the chart and the
 * seats are written, which every page that reads them offers as its way to
 * change them. Here for the reason [artifactPath] is: the frame's pages link
 * to them.
 */
export const STRUCTURE_PATH: readonly string[] = ["company", "org"];
export const STRUCTURE_TABLE_PATH: readonly string[] = ["company", "org", "table"];

/** Structure's tabs: the Org chart (`structure`) and the Table (`structure-table`). */
export type StructureTab = "chart" | "table";

/** Which of Structure's tabs a screen is, or null for any other screen. */
export function structureTabOf(screen: string): StructureTab | null {
  return screen === "structure" ? "chart" : screen === "structure-table" ? "table" : null;
}

/**
 * An org page an earlier dashboard drew, which Structure now holds: Edit org,
 * the Roster, the Teams list and a team's page.
 */
export type MovedOrgPage = "edit" | "roster" | "teams";

/**
 * The query a seat's or a unit's editor opens under: `seat=` or `unit=`
 * selects the node, and `editor=open` says its editor is open. The selection
 * alone never opens an editor, so a return to a place keeps it closed.
 */
export const EDITOR_OPEN = { editor: "open" } as const;

/**
 * A seat's editor opened on one of its tabs (`editor=model`, `editor=advanced`):
 * for a page that sends its reader to the one field it names.
 */
export const EDITOR_TABS = ["model", "advanced"] as const;
export type EditorTab = (typeof EDITOR_TABS)[number];
export const editorOpenAt = (tab: EditorTab) => ({ editor: tab }) as const;

/**
 * Company › Principles, where the mission, the vision and the standing
 * policies are read and, by an administrator, written in place
 * (`routes/settings/principles/edit/address.ts` builds its edit address). Here
 * for the reason [artifactPath] is: the org builder links to it.
 */
export const PRINCIPLES_PATH: readonly string[] = ["company", "principles"];

/** Settings › Models & Fleets, where a model is added, signed in and tested: the page a screen sends a reader to give the company a model. */
export const MODELS_PATH: readonly string[] = ["settings", "models"];

/**
 * An integration's page's tabs, its `tab=` (an object tab): every one a read
 * view, so a written link may carry one ([SHAREABLE_TABS], `lib/appRoute.ts`).
 */
export const INTEGRATION_TABS = ["agents", "products", "activity", "settings"] as const;
export type IntegrationTab = (typeof INTEGRATION_TABS)[number];

/** The Google page's tabs, and the products its `product=` may name. */
export const GOOGLE_TABS = ["products", "settings"] as const;
export type GoogleTab = (typeof GOOGLE_TABS)[number];
export const GOOGLE_PRODUCTS = [
  "google_cloud",
  "google_analytics",
  "search_console",
  "google_ads",
  "admob",
  "adsense",
  "google_play",
] as const;
export type GoogleProduct = (typeof GOOGLE_PRODUCTS)[number];

/**
 * Where a new artifact of a kind is made: each kind has its own page
 * (`routes/artifacts/new/`), because writing a doc, laying out a deck and
 * asking an agent for a dashboard are three different gestures. Here for the
 * reason [artifactPath] is: the frame links to it.
 */
export function newArtifactPath(kind: MakeKind): string[] {
  return ["artifacts", "new", kind];
}

/**
 * The screens drawn outside the frame. An invitation's and a reset link's one
 * segment is `<id>.<secret>`, kept whole: the screen itself says when that is
 * not a whole link — a link cut short by a mail client is the ordinary way it
 * arrives wrong, and "no such screen" would send the person looking for a
 * different page rather than for the rest of this one.
 */
export type SignInScreen =
  | { screen: "login" }
  | { screen: "enrol" }
  | { screen: "invite"; link: string }
  | { screen: "reset"; link: string };

/** The Advisor page's tabs: what is open now, the weekly reports, and what closed. */
export const ADVISOR_SECTIONS = ["findings", "reports", "history"] as const;

/** An ISO week as the Advisor names a report: `2026-W47`. */
const WEEK_SHAPE = /^\d{4}-W(0[1-9]|[1-4]\d|5[0-3])$/;
export type AdvisorSection = (typeof ADVISOR_SECTIONS)[number];

/** Every screen the frame draws, with what its path names. */
export type FramedScreen =
  | { screen: "home" }
  /** `item` is the open item's row key ([inboxItemKey]). */
  | { screen: "inbox"; item?: string }
  | { screen: "me"; section: MeSection }
  /** Ask Crewlet's page, on one of the reader's conversations by id, or on the one this tab was on. */
  | { screen: "ask"; conversation?: string }
  /** The Advisor's page, on one of its tabs. */
  | { screen: "advisor"; section: AdvisorSection }
  /** One finding, by its episode's id. */
  | { screen: "advisor-finding"; id: string }
  /** One weekly report, by its ISO week. */
  | { screen: "advisor-report"; week: string }
  | { screen: "worklet-projects" }
  | { screen: "worklet-tasks" }
  | { screen: "worklet-views"; id?: string }
  | { screen: "worklet-history" }
  | { screen: "worklet-search" }
  | { screen: "project"; key: string }
  | { screen: "item"; id: string }
  | { screen: "code-changes" }
  | { screen: "code-change"; repo: string; number: number }
  | { screen: "code-repos" }
  | { screen: "code-search" }
  | { screen: "code-repo"; repo: string }
  | { screen: "code-commit"; repo: string; sha: string }
  | { screen: "code-compare"; repo: string }
  | { screen: "code-pushes" }
  | { screen: "code-queue" }
  | { screen: "code-checks" }
  | { screen: "principles" }
  | { screen: "brand" }
  | { screen: "brand-setup" }
  /** Structure's tabs: the Org chart, and the Table. */
  | { screen: "structure" }
  | { screen: "structure-table" }
  /** An earlier org page's address, which the screen says again as the Structure tab holding it. */
  | { screen: "structure-moved"; was: MovedOrgPage; unit?: string }
  | { screen: "seat"; handle: string }
  | { screen: "schedules"; scope: string[] }
  /** An integration by its kind, or the store and one module in it. */
  | { screen: "integrations"; kind?: string; module?: string }
  /** The atlas, its map over its catalogue, and one entry's page by its id. */
  | { screen: "atlas" }
  | { screen: "atlas-changes" }
  | { screen: "atlas-review" }
  | { screen: "atlas-sources" }
  | { screen: "atlas-entry"; id: string }
  | { screen: "budgets" }
  /**
   * A room by its id, or neither: the bare `#/chatlet`, which the screen
   * replaces with the place it means (Activity, its landing).
   */
  | { screen: "chatlet"; id?: string }
  /** One of the views beside the rooms. */
  | { screen: ChatViewScreen }
  | { screen: "live" }
  | { screen: "turns" }
  | { screen: "turn"; id: string }
  | { screen: "executors"; id?: string }
  | { screen: "meets"; id?: string }
  | { screen: "trace"; id: string }
  | { screen: "events" }
  | { screen: "event"; id: string }
  | { screen: "doclet" }
  | { screen: "container"; key: string }
  | { screen: "page"; id: string }
  | { screen: "new-page" }
  | { screen: "skills" }
  | { screen: "artifacts"; section: ArtifactSection }
  | { screen: "artifact-folders" }
  | { screen: "artifact-folder"; id: string }
  /** One artifact: in the frame, or on a page of its own with no sidebar (`standalone`). */
  | { screen: "artifact"; id: string; standalone: boolean }
  /** A kind's own create page, or, with no kind, the address that redirects to one. */
  | { screen: "new-artifact"; kind: MakeKind | null }
  | { screen: "general" }
  | { screen: "ask-crewlet" }
  | { screen: "advisor-settings" }
  | { screen: "models"; id?: string }
  | { screen: "mcp-tools"; server?: string; tool?: string }
  | { screen: "secrets"; name?: string }
  | { screen: "limits" }
  | { screen: "spend" }
  | { screen: "spend-tasks" }
  | { screen: "people" }
  | { screen: "service-accounts" }
  | { screen: "tokens" }
  | { screen: "sign-in" }
  | { screen: "audit" }
  | { screen: "delegated-decisions" }
  | { screen: "repo-configs" }
  | { screen: "nodes"; node?: string }
  | { screen: "node-settings"; node: string }
  | { screen: "config"; revisions: boolean; revision?: string }
  | { screen: "backups"; domain?: string }
  | { screen: "storage" }
  | { screen: "code-settings" }
  | { screen: "diagnostics" }
  | { screen: "account" };

/** Every screen the dashboard draws. */
export type Screen = FramedScreen | SignInScreen;

export type ScreenName = Screen["screen"];

/**
 * A path that addresses a page. The discriminant is `resolved`, deliberately
 * not `kind`: a screen's own parameters are spread beside it, and one of them
 * IS a `kind` (an integration's), which a `kind` discriminant would silently
 * overwrite, `#/company/integrations/atlassian` would resolve to an
 * integration called "screen".
 */
export type Resolved =
  | (FramedScreen & { resolved: true; workspace: Workspace })
  | (SignInScreen & { resolved: true; workspace: "" });

/** A path the product has no page for, and a sentence saying which. */
export interface Unresolved {
  resolved: false;
  /** The workspace the head names, or "" when it names none. */
  workspace: Workspace | "";
  /** What was asked for, in words: `“views/x/y” under Worklet`. */
  what: string;
  /** Why there is nothing here, where the product knows. */
  hint?: string;
}

export type Route = Resolved | Unresolved;

function missing(workspace: Workspace | "", what: string, hint?: string): Unresolved {
  return hint ? { resolved: false, workspace, what, hint } : { resolved: false, workspace, what };
}

const reserved = (segment: string): boolean => RESERVED_SEGMENTS.includes(segment);

/** Whether a path addresses a page. */
export function resolves(path: string[]): boolean {
  return resolve(path).resolved;
}

/** What a path addresses. */
export function resolve(path: string[]): Route {
  const [head, ...rest] = path;
  // THE EMPTY FRAGMENT IS HOME, which is the landing screen: what a person
  // opening this wants to know first is whether anything needs them, and Home
  // answers that for the company as well as for them.
  if (head === undefined) return { resolved: true, workspace: "home", screen: "home" };
  const outside = framelessOf(path);
  if (outside !== null) return signIn(outside, rest);
  const screen = (s: FramedScreen): Resolved => ({
    ...s,
    resolved: true,
    workspace: workspaceOf(path) as Workspace,
  });
  // THE ROW THE ADDRESS IS IN, by the longest prefix it owns (`nav.ts`), so a
  // page nothing resolves under Company is Not Found under the row a reader
  // was in: `#/company/org/x` under the Org chart, not under Principles.
  const under = (label: string) => `“${rest.join("/")}” under ${label}`;
  switch (head) {
    case "home":
      return rest.length ? missing("home", under("Home")) : screen({ screen: "home" });
    case "inbox": {
      if (rest.length === 0) return screen({ screen: "inbox" });
      const item = inboxItemKey(rest);
      return item ? screen({ screen: "inbox", item }) : missing("inbox", under("Inbox"));
    }
    case "ask": {
      // ONE CONVERSATION BY ITS ID, or none: the page opens on the one this
      // tab was on, or on a new one.
      if (rest.length === 0) return screen({ screen: "ask" });
      const [id] = rest;
      if (rest.length === 1 && id && ID_SHAPE.test(id))
        return screen({ screen: "ask", conversation: id });
      return missing("ask", under("Ask Crewlet"), "A conversation is named by its id");
    }
    case "advisor": {
      const [first, second] = rest;
      if (first === undefined) return screen({ screen: "advisor", section: "findings" });
      if (rest.length === 1 && (first === "reports" || first === "history")) {
        return screen({ screen: "advisor", section: first });
      }
      if (rest.length === 2 && first === "reports" && second && WEEK_SHAPE.test(second)) {
        return screen({ screen: "advisor-report", week: second });
      }
      if (rest.length === 2 && first === "findings" && second && ID_SHAPE.test(second)) {
        return screen({ screen: "advisor-finding", id: second });
      }
      return missing("advisor", under("Advisor"));
    }
    case "me": {
      if (rest.length === 0) return screen({ screen: "me", section: "queue" });
      const [section] = rest;
      if (rest.length === 1 && ME_SECTIONS.includes(section as MeSection)) {
        return screen({ screen: "me", section: section as MeSection });
      }
      return missing("me", under("My work"));
    }
    case "company":
      return company(rest, screen, under);
    case "worklet":
      return worklet(rest, screen, under);
    case "gitlet":
      return gitlet(rest, screen, under);
    case "chatlet":
      return chatlet(rest, screen, under);
    case "live":
      return live(rest, screen, under);
    case "doclet":
      return doclet(rest, screen, under);
    case "artifacts":
      return artifactsRoute(rest, screen, under);
    case "settings":
      return settings(rest, screen, under);
    case "account":
      return rest.length ? missing("account", under("Account")) : screen({ screen: "account" });
    default:
      return missing("", `the screen “${head}”`);
  }
}

type Make = (s: FramedScreen) => Resolved;

/**
 * A sign-in screen: exactly the tail its address has, and anything longer is
 * an address the product does not have — except an invitation and a reset
 * link, whose screens answer a link that is not whole.
 */
function signIn(route: FramelessRoute, rest: string[]): Route {
  const make = (s: SignInScreen): Resolved => ({ ...s, resolved: true, workspace: "" });
  switch (route) {
    case "login":
      return rest.length
        ? missing("", `“${rest.join("/")}” under sign-in`)
        : make({ screen: "login" });
    case "enrol":
      return rest.length
        ? missing("", `“${rest.join("/")}” under enrolment`)
        : make({ screen: "enrol" });
    case "invite":
    case "reset":
      return make({ screen: route, link: rest.length === 1 ? (rest[0] ?? "") : "" });
  }
}
type Under = (label: string) => string;

function worklet(rest: string[], screen: Make, under: Under): Route {
  const [first, second] = rest;
  // WORKLET OPENS ON ITS PROJECTS: the landing is All projects' first lens,
  // and the company's task list is the lens beside it.
  if (first === undefined) return screen({ screen: "worklet-projects" });
  if (first === "views") {
    if (rest.length > 2) return missing("worklet", under("Worklet"));
    return screen(second ? { screen: "worklet-views", id: second } : { screen: "worklet-views" });
  }
  // THE WORKSPACE-LEVEL LISTS TAKE NO TAIL. Each answers a question about the
  // whole company, so there is nothing under them to address: a project has
  // its own route, and a change is a record on the item it changed.
  if (first === "tasks" || first === "history" || first === "search") {
    if (rest.length > 1) return missing("worklet", under("Worklet"));
    return screen({
      screen:
        first === "tasks"
          ? "worklet-tasks"
          : first === "history"
            ? "worklet-history"
            : "worklet-search",
    });
  }
  if (rest.length > 1) return missing("worklet", under("Worklet"));
  // A PROJECT OR AN ITEM, decided by the SHAPE of the key rather than by a
  // lookup, so the route resolves before any answer arrives. A key or an id
  // BOTH resolve to an item, because the reader has whichever they were shown.
  if (KEY_SHAPE.test(first)) return screen({ screen: "project", key: first });
  if (ITEM_KEY_SHAPE.test(first) || ID_SHAPE.test(first)) {
    return screen({ screen: "item", id: first });
  }
  // AND ANYTHING ELSE IS NOTHING HERE. Read as an item id, a word (a reserved
  // one for a section Worklet does not have, `turns`, or one for a section
  // still to come) asked Worklet for an item called that and drew its refusal
  // under a trail naming a page that does not exist.
  return missing("worklet", under("Worklet"));
}

/**
 * Gitlet's sections, each a list that takes no tail: the company's changes, at
 * the bare `#/gitlet` — the row's landing, as Worklet's projects are at `#/worklet` —
 * the repositories the engine hosts, one repository's pushes, which
 * `repo=` names rather than a segment, since a section is a path and the
 * repository is what it is narrowed to, the merge queues (narrowed the same
 * way) and every repository's checks over a window. Under Repositories, each repository's
 * own page, `repos/{name}`, and the objects under it.
 */
function gitlet(rest: string[], screen: Make, under: Under): Route {
  const [first, ...tail] = rest;
  if (first === undefined) return screen({ screen: "code-changes" });
  // A REPOSITORY'S OWN PAGE, by its name: the page holds the name to the
  // engine's grammar and says in place what one no repository can have is,
  // as a change's page does.
  if (first === "repos" && tail.length === 1 && tail[0]) {
    return screen({ screen: "code-repo", repo: tail[0] });
  }
  // A COMPARISON OF TWO OF ITS REVISIONS, which `base=` and `head=` name.
  if (first === "repos" && tail.length === 2 && tail[0] && tail[1] === "compare") {
    return screen({ screen: "code-compare", repo: tail[0] });
  }
  // A COMMIT'S OWN PAGE, by its whole id: see [COMMIT_ID_SHAPE].
  if (first === "repos" && tail.length === 3 && tail[1] === "commits") {
    const [repo, , sha] = tail;
    if (repo && sha && COMMIT_ID_SHAPE.test(sha)) {
      return screen({ screen: "code-commit", repo, sha });
    }
    return missing("gitlet", under("Gitlet"), "A commit's page names its commit by its whole id");
  }
  // A CHANGE'S OWN PAGE, under its repository: `repos/{name}/changes/{n}`,
  // the path its reference (web!42) is the short form of — and the engine's
  // own REST path for it. The number is a whole number from 1, decided by its
  // shape; the name is the page's to hold to the engine's grammar, which it
  // says in place.
  if (first === "repos" && tail.length === 3 && tail[1] === "changes") {
    const [repo, , n] = tail;
    if (repo && n && CHANGE_NUMBER_SHAPE.test(n)) {
      return screen({ screen: "code-change", repo, number: Number(n) });
    }
    return missing("gitlet", under("Gitlet"), "A change is numbered from 1 on its repository");
  }
  if (tail.length > 0) return missing("gitlet", under("Gitlet"));
  switch (first) {
    case "repos":
      return screen({ screen: "code-repos" });
    case "search":
      return screen({ screen: "code-search" });
    case "pushes":
      return screen({ screen: "code-pushes" });
    case "queue":
      return screen({ screen: "code-queue" });
    case "checks":
      return screen({ screen: "code-checks" });
    default:
      return missing("gitlet", under("Gitlet"));
  }
}

/**
 * Company's rows, each under `#/company`: Principles, at its own address and
 * at the bare one, which is the Company landing, then Brand, the Org chart,
 * Schedules, Integrations, Atlas and Budgets.
 */
function company(rest: string[], screen: Make, under: Under): Route {
  const [first, ...tail] = rest;
  if (first === undefined) return screen({ screen: "principles" });
  const none = (row: Workspace, label: string) => missing(row, under(label));
  switch (first) {
    case "principles":
      return tail.length ? none("company", "Principles") : screen({ screen: "principles" });
    case "brand":
      // ONE PAGE UNDER IT, the brand's setup: a full page of its own, never a
      // dialog over the Brand page.
      if (tail.length === 0) return screen({ screen: "brand" });
      if (tail.length === 1 && tail[0] === "setup") return screen({ screen: "brand-setup" });
      return none("brand", "Brand");
    case "org":
      return org(tail, screen, under);
    case "schedules":
      // NONE OR ALL THREE: `{scope_type}/{scope_id}/{name}` names one
      // schedule, and a partial tail names nothing.
      if (tail.length !== 0 && tail.length !== 3) return none("schedules", "Schedules");
      return screen({ screen: "schedules", scope: tail });
    case "integrations":
      // ONE SEGMENT UNDER IT, an integration's kind: its own page. The store
      // has one more, a module's name.
      if (tail.length === 2 && tail[0] === "store" && tail[1]) {
        return screen({ screen: "integrations", kind: "store", module: tail[1] });
      }
      if (tail.length > 1) return none("integrations", "Integrations");
      return screen(
        tail[0] ? { screen: "integrations", kind: tail[0] } : { screen: "integrations" },
      );
    case "atlas":
      // AN ENTRY BY ITS ID, the one segment under it: a uuid, which no word
      // the atlas may reserve later can be.
      if (tail.length === 0) return screen({ screen: "atlas" });
      // ITS PAGES BY NAME, read before an id: no entry's id is a word.
      if (tail.length === 1 && tail[0] === "changes") return screen({ screen: "atlas-changes" });
      if (tail.length === 1 && tail[0] === "review") return screen({ screen: "atlas-review" });
      if (tail.length === 1 && tail[0] === "sources") return screen({ screen: "atlas-sources" });
      if (tail.length === 1 && ID_SHAPE.test(tail[0]!)) {
        return screen({ screen: "atlas-entry", id: tail[0]! });
      }
      return missing("atlas", under("Atlas"), "an entry is opened from the atlas");
    case "budgets":
      return tail.length ? none("budgets", "Budgets") : screen({ screen: "budgets" });
    default:
      return none("company", "Company");
  }
}

/**
 * Structure's two tabs, every seat's page, and the org pages Structure took
 * over, which resolve so their screen can move a reader on to the tab.
 */
function org(rest: string[], screen: Make, under: Under): Route {
  const [first, ...tail] = rest;
  const none = (hint?: string) => missing("org", under("Structure"), hint);
  if (first === undefined) return screen({ screen: "structure" });
  switch (first) {
    case "table":
      return tail.length ? none() : screen({ screen: "structure-table" });
    case "edit":
    case "roster":
      return tail.length ? none() : screen({ screen: "structure-moved", was: first });
    case "teams":
      if (tail.length > 1) return none();
      return screen(
        tail[0]
          ? { screen: "structure-moved", was: "teams", unit: tail[0] }
          : { screen: "structure-moved", was: "teams" },
      );
    case "seats":
      // HANDLES LIVE ONLY HERE, which is what lets a handle equal a reserved
      // word: `#/company/org/seats/table` is a seat called table.
      if (tail.length !== 1 || !tail[0]) {
        return none("a seat is opened from Structure");
      }
      return screen({ screen: "seat", handle: tail[0] });
    default:
      return none();
  }
}

function chatlet(rest: string[], screen: Make, under: Under): Route {
  const [first, ...tail] = rest;
  // THE BARE ADDRESS RESOLVES, and the screen says it again as the place it
  // means, by replace: Activity, or New message to the seat a `dm=` names.
  if (first === undefined) return screen({ screen: "chatlet" });
  // THE VIEWS THAT ARE NOT A ROOM are reserved words ([CHAT_VIEWS]), and a
  // tail under one is nothing: no view has an object of its own to address.
  const view = CHAT_VIEWS.find((name) => name === first);
  if (view) {
    if (tail.length) return missing("chatlet", under("Chatlet"));
    return screen({ screen: chatViewScreen(view) });
  }
  // THE ROOM IS THE ONLY THING UNDER `chatlet` WITH AN ID — the uuid the engine
  // minted for it, a direct conversation's derived from who is in it — and
  // never its NAME. A name is what a person types, so `#/chatlet/general` is the
  // address somebody guesses, and read as a room it would ask the engine for
  // one under an id nobody minted. The thread is deliberately NOT a segment
  // either: it is `?thread=` on the room you are already in, because a thread
  // is one level deep and has no life away from its room. Both guesses get the
  // sentence that says how a room and a thread are reached.
  if (tail.length || !ID_SHAPE.test(first)) {
    return missing(
      "chatlet",
      under("Chatlet"),
      "a room is opened from your rooms, a mention or a search, and a thread from its room",
    );
  }
  return screen({ screen: "chatlet", id: mintedID(first) });
}

function live(rest: string[], screen: Make, under: Under): Route {
  const [first, ...tail] = rest;
  if (first === undefined) return screen({ screen: "live" });
  if (tail.length > 1) return missing("live", under("Live"));
  const id = tail[0];
  switch (first) {
    case "turns":
      return screen(id ? { screen: "turn", id } : { screen: "turns" });
    case "executors":
      return screen(id ? { screen: "executors", id } : { screen: "executors" });
    case "meets":
      return screen(id ? { screen: "meets", id } : { screen: "meets" });
    case "events":
      return screen(id ? { screen: "event", id } : { screen: "events" });
    case "traces":
      // A TRACE HAS NO LIST, only a page: nothing enumerates traces, and every
      // way in is a link that already holds the id. This used to draw the
      // turns list under a trail naming traces, which is two claims at once
      // and neither of them the address.
      if (!id) {
        return missing("live", under("Live"), "Open a trace from a turn, run or event");
      }
      return screen({ screen: "trace", id });
    default:
      return missing("live", under("Live"));
  }
}

function doclet(rest: string[], screen: Make, under: Under): Route {
  const [first, ...tail] = rest;
  if (first === undefined) return screen({ screen: "doclet" });
  // ONE ADDRESS PER PAGE, BY ITS ID. A page was addressed by its container
  // and title, and a title changes on rename — so every link anybody had
  // copied broke the day somebody fixed a heading.
  if (first === "pages") {
    const [id] = tail;
    if (tail.length !== 1 || id === undefined || !ID_SHAPE.test(id)) {
      return missing("doclet", under("Doclet"), "a page is opened from a search or its container");
    }
    return screen({ screen: "page", id });
  }
  // A NEW PAGE, written in the composer. Where it is filed rides the query
  // (`?space=…&parent=…`), because the composer lets the writer change it.
  if (first === "new" && tail.length === 0) return screen({ screen: "new-page" });
  // THE SKILLS AGENTS ARE GIVEN, a list that links to each skill's one page.
  if (first === "skills" && tail.length === 0) return screen({ screen: "skills" });
  // A CONTAINER BY ITS SHAPE, like a project: a lowercase segment here is a
  // reserved word or nothing, and never a container the engine could have
  // minted, so a Doclet section that has not landed yet answers Not Found
  // rather than a container screen asking the engine for a key it cannot hold.
  if (reserved(first) || tail.length > 0 || !CONTAINER_SHAPE.test(first)) {
    return missing("doclet", under("Doclet"));
  }
  return screen({ screen: "container", key: first });
}

function artifactsRoute(rest: string[], screen: Make, under: Under): Route {
  const [first, ...tail] = rest;
  if (first === undefined) return screen({ screen: "artifacts", section: "all" });
  // A NEW ARTIFACT IS MADE ON ITS KIND'S OWN PAGE (`#/artifacts/new/doc`).
  // The bare address, which earlier links carry with `?kind=`, resolves too,
  // and the frame rewrites it in place to the kind's page or the gallery.
  if (first === "new") {
    if (tail.length === 0) return screen({ screen: "new-artifact", kind: null });
    const [kind, ...more] = tail;
    if (more.length === 0 && kind !== undefined && isMakeKind(kind)) {
      return screen({ screen: "new-artifact", kind });
    }
    return missing(
      "artifacts",
      under("Artifacts"),
      kind === "brand" && more.length === 0
        ? "the company's brand is set up on Company › Brand"
        : "a new artifact is a doc, slides, a sheet, a design, a dashboard or an HTML page",
    );
  }
  // THE FOLDERS: the section, and one folder by the id the engine minted
  // (`#/artifacts/folders/<id>`), never its path, so a rename or a move
  // breaks no link. A word there names nothing the engine could have minted.
  if (first === "folders") {
    if (tail.length === 0) return screen({ screen: "artifact-folders" });
    const [id, ...more] = tail;
    if (more.length === 0 && id !== undefined && ID_SHAPE.test(id)) {
      return screen({ screen: "artifact-folder", id });
    }
    return missing(
      "artifacts",
      under("Artifacts"),
      "a folder is opened from Folders, an artifact's details or a link somebody shared",
    );
  }
  // ONE THING IS ADDRESSED UNDER AN ARTIFACT, its standalone page, because the
  // frame is chosen by the path before the screen mounts. Its panel, version
  // and compare are queries on either address (`panel=`, `version=`,
  // `against=`), so a link survives a reload and a pasted address in chat.
  if (tail.length > 0) {
    if (tail.length === 1 && tail[0] === ARTIFACT_STANDALONE && ID_SHAPE.test(first)) {
      return screen({ screen: "artifact", id: first, standalone: true });
    }
    return missing("artifacts", under("Artifacts"));
  }
  if (ARTIFACT_SECTIONS.includes(first as ArtifactSection)) {
    return screen({ screen: "artifacts", section: first as ArtifactSection });
  }
  const moved = Object.hasOwn(LEGACY_ARTIFACT_SECTIONS, first)
    ? LEGACY_ARTIFACT_SECTIONS[first]
    : undefined;
  if (moved) return screen({ screen: "artifacts", section: moved });
  // AN ARTIFACT BY ITS ID, the uuid the engine derived from the operation
  // that created it; a word here names nothing the engine could have minted.
  if (ID_SHAPE.test(first)) return screen({ screen: "artifact", id: first, standalone: false });
  return missing(
    "artifacts",
    under("Artifacts"),
    "an artifact is opened from the gallery, a task or a link somebody shared",
  );
}

/**
 * Settings' sections. The bare `#/settings` names none of them: the Settings
 * row lands on its first section, General, and an address is one page.
 */
function settings(rest: string[], screen: Make, under: Under): Route {
  const [first, ...tail] = rest;
  const none = () => missing("settings", under("Settings"));
  if (first === undefined) {
    return missing("settings", "Settings itself", "Settings opens on General");
  }
  // THE SECTIONS THAT TAKE NO TAIL: every row they list has a page of its
  // own somewhere else, or none.
  const bare: Partial<Record<string, FramedScreen>> = {
    general: { screen: "general" },
    "ask-crewlet": { screen: "ask-crewlet" },
    advisor: { screen: "advisor-settings" },
    limits: { screen: "limits" },
    people: { screen: "people" },
    "service-accounts": { screen: "service-accounts" },
    tokens: { screen: "tokens" },
    "sign-in": { screen: "sign-in" },
    audit: { screen: "audit" },
    "delegated-decisions": { screen: "delegated-decisions" },
    "repo-configs": { screen: "repo-configs" },
    storage: { screen: "storage" },
    gitlet: { screen: "code-settings" },
    diagnostics: { screen: "diagnostics" },
  };
  const plain = Object.hasOwn(bare, first) ? bare[first] : undefined;
  if (plain) return tail.length ? none() : screen(plain);
  switch (first) {
    case "models":
      // ONE SEGMENT UNDER IT, a provider entry's config key: what a seat's
      // `llm:` names.
      if (tail.length > 1) return none();
      return screen(tail[0] ? { screen: "models", id: tail[0] } : { screen: "models" });
    case "mcp-tools": {
      // TWO SHAPES UNDER ONE SEGMENT, discriminated on LENGTH: `servers/{name}`
      // is a filter on the catalogue's origin and a bare `{name}` is one tool.
      // A tool name is a third-party MCP server's string, so reading
      // `tail[0] === "servers"` alone would take the page away from a tool
      // actually called that.
      if (tail.length === 0) return screen({ screen: "mcp-tools" });
      if (tail.length === 1 && tail[0]) return screen({ screen: "mcp-tools", tool: tail[0] });
      if (tail.length === 2 && tail[0] === "servers" && tail[1]) {
        return screen({ screen: "mcp-tools", server: tail[1] });
      }
      return none();
    }
    case "secrets":
      if (tail.length > 1) return none();
      return screen(tail[0] ? { screen: "secrets", name: tail[0] } : { screen: "secrets" });
    case "spend":
      // A CLOSED SET, so an unknown tail is Not Found rather than the spend
      // screen: `#/settings/spend/task`, the obvious typo, drawing the spend
      // tables under a trail naming a page that does not exist.
      if (tail.length === 0) return screen({ screen: "spend" });
      if (tail.length === 1 && tail[0] === "tasks") return screen({ screen: "spend-tasks" });
      return none();
    case "nodes":
      // ONE PAGE UNDER A NODE'S OWN: what its file says.
      if (tail.length === 2 && tail[0] && tail[1] === "settings") {
        return screen({ screen: "node-settings", node: tail[0] });
      }
      if (tail.length > 1) return none();
      return screen(tail[0] ? { screen: "nodes", node: tail[0] } : { screen: "nodes" });
    case "config":
      if (tail.length === 0) return screen({ screen: "config", revisions: false });
      if (tail[0] === "revisions" && tail.length <= 2) {
        return screen(
          tail[1]
            ? { screen: "config", revisions: true, revision: tail[1] }
            : { screen: "config", revisions: true },
        );
      }
      return none();
    case "backups":
      // DOMAINS LIVE ONLY HERE, one segment under it. The fleet page used to
      // hold both a node and a domain under one segment and tell them apart by
      // the tail's length, because a node id is an operator's string and
      // `domains` a legal one.
      if (tail.length > 1) return none();
      return screen(tail[0] ? { screen: "backups", domain: tail[0] } : { screen: "backups" });
    default:
      return none();
  }
}
