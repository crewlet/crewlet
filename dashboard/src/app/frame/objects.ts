/**
 * What an object IS to the frame: how it is addressed, what it is called, and
 * how to get to its page.
 *
 * # One address grammar for every kind
 *
 * `peek={kind}:{id}` is the frame's own query key, and it is the only way the
 * detail rail is opened. One key, one component, one rule — a plain click
 * peeks, a modifier-click opens the page — so a list of any kind can open a
 * peek on any other kind without either knowing about the other. The tracker
 * had `item=` and nothing else did, which is why a board could peek a task and
 * nothing in the product could peek a seat, a node or a turn.
 *
 * # The id is opaque to the frame
 *
 * A work item is a key or a uuid, a seat is a handle, a page is its uuid and a
 * schedule is `{scope_type}/{scope_id}/{name}`. The frame parses only the
 * FIRST colon, so every one of those survives being carried in a query value
 * — and each kind's own `pathOf` is what turns it back into a route.
 */

import { inboxItemPath, inboxRowKey } from "~/app/routes.ts";

export type ObjectKind =
  | "item"
  | "project"
  | "seat"
  | "unit"
  | "page"
  | "container"
  | "turn"
  | "run"
  | "event"
  | "node"
  | "schedule"
  | "channel"
  | "meet"
  | "tool"
  | "integration"
  | "credential"
  | "revision"
  | "person"
  | "change"
  | "atlas"
  | "notice";

export interface ObjectRef {
  kind: ObjectKind;
  id: string;
}

/** The `peek=` value for one object. */
export function refToken(ref: ObjectRef): string {
  return `${ref.kind}:${ref.id}`;
}

/**
 * Read a `peek=` value, or null.
 *
 * SPLIT ON THE FIRST COLON ONLY. A page is `page:ENG/Deploy runbook` — an id
 * carrying its own separators is the common case rather than the exception,
 * and splitting on every colon would make a title containing one
 * unaddressable.
 */
export function parseRef(token: string | null | undefined): ObjectRef | null {
  if (!token) return null;
  const cut = token.indexOf(":");
  if (cut <= 0) return null;
  const kind = token.slice(0, cut) as ObjectKind;
  const id = token.slice(cut + 1);
  if (!id || !KINDS[kind]) return null;
  return { kind, id };
}

export interface KindSpec {
  /** What this kind is called in a header eyebrow and a palette row. */
  label: string;
  /** The object's own page — or, for a kind whose peek IS its page ([peekIsPage]), the list it is read beside. */
  pathOf: (id: string) => string[];
  /** Ids that carry their own separators, split for the route. */
  mono?: boolean;
  /**
   * THE PEEK IS THE OBJECT'S PAGE: there is no screen of its own to open, so
   * its address — what a modifier-click opens in a new tab and a copied link
   * holds — is the list `pathOf` names WITH ITS PEEK OPEN, and the rail draws
   * no `Open` over that list, which could only close it. A person is the case:
   * their directory row is the whole of what the dashboard holds about them,
   * read beside People, and the route table gives that screen no tail.
   */
  peekIsPage?: boolean;
}

/**
 * Every kind the frame can address.
 *
 * A kind missing from here cannot be peeked, which is deliberate: `parseRef`
 * refuses an unknown one rather than opening an empty rail, so a hand-edited
 * URL lands on the page with the rail closed instead of on a spinner that
 * never resolves.
 */
export const KINDS: Record<ObjectKind, KindSpec> = {
  item: { label: "Item", pathOf: (id) => ["worklet", id], mono: true },
  project: { label: "Project", pathOf: (id) => ["worklet", id], mono: true },
  seat: { label: "Seat", pathOf: (id) => ["company", "org", "seats", id], mono: true },
  // A UNIT'S PEEK IS ITS PAGE, read beside Structure's Table, where its seats are.
  unit: { label: "Unit", pathOf: () => ["company", "org", "table"], peekIsPage: true },
  page: {
    // ONE ADDRESS, THE PAGE'S ID. It was `CONTAINER/Title`, and a title
    // changes on rename: every copied link died the day somebody fixed a
    // heading. The engine's `page` read takes either, so an id is always
    // enough to open one.
    label: "Page",
    pathOf: (id) => ["doclet", "pages", id],
  },
  container: { label: "Container", pathOf: (id) => ["doclet", id], mono: true },
  turn: { label: "Turn", pathOf: (id) => ["live", "turns", id], mono: true },
  run: { label: "Executor", pathOf: (id) => ["live", "executors", id], mono: true },
  event: { label: "Event", pathOf: (id) => ["live", "events", id], mono: true },
  node: { label: "Node", pathOf: (id) => ["settings", "nodes", id], mono: true },
  schedule: {
    // `role/ceo/standup` — three segments, and the name may contain none of
    // them because the engine slugs it.
    label: "Schedule",
    pathOf: (id) => ["company", "schedules", ...id.split("/")],
  },
  channel: { label: "Channel", pathOf: (id) => ["live", "a2a", id], mono: true },
  meet: { label: "Meet", pathOf: (id) => ["live", "meets", id], mono: true },
  tool: { label: "Tool", pathOf: (id) => ["settings", "mcp-tools", id], mono: true },
  integration: { label: "Integration", pathOf: (id) => ["company", "integrations", id] },
  credential: { label: "Credential", pathOf: (id) => ["settings", "secrets", id], mono: true },
  revision: {
    label: "Revision",
    pathOf: (id) => ["settings", "config", "revisions", id],
    mono: true,
  },
  // A PERSON — or a service account — BY THE ID THE DIRECTORY KEYS THEM ON,
  // never a login, which a rename moves to somebody else. Read in its peek
  // beside People, which is the only page a directory row has.
  person: { label: "Person", pathOf: () => ["settings", "people"], peekIsPage: true },
  // A CHANGE BY ITS REFERENCE, `web!42`: the name a person writes it by, and
  // one the `!` keeps whole in a query value. Its page is the path the
  // reference is short for, `#/gitlet/repos/web/changes/42`.
  change: { label: "Change", pathOf: changeRefPath, mono: true },
  // AN ATLAS ENTRY BY ITS ID, the uuid its kind and key derive.
  atlas: { label: "Entry", pathOf: (id) => ["company", "atlas", id], mono: true },
  // A NOTICE HAS NO PAGE OF ITS OWN, AND NO PEEK EITHER: its "page" is its
  // item in the inbox, by its Worklet record id, where it is read and marked,
  // so `peeks.tsx` registers no body for it and `peekable` answers false.
  notice: { label: "Notice", pathOf: (id) => inboxItemPath(inboxRowKey("notice", id)) },
};

/**
 * A change's page from its reference: `web!42` is `gitlet/repos/web/changes/42`.
 * Split at the LAST `!`, the one a repository's name cannot hold; a reference
 * that is no change's is the Changes listing, where the peek says so.
 */
function changeRefPath(id: string): string[] {
  const cut = id.lastIndexOf("!");
  if (cut <= 0) return ["gitlet"];
  return ["gitlet", "repos", id.slice(0, cut), "changes", id.slice(cut + 1)];
}

/** The route for an object. */
export function pathOf(ref: ObjectRef): string[] {
  return KINDS[ref.kind].pathOf(ref.id);
}
