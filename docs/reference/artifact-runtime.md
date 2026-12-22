# Artifact Runtime

The `window.crewlet` contract, version **1.0**: what an `html`
[artifact](../concepts/artifacts.md) page can ask its host for, and how each
call maps onto the engine. Writing pages is
[Authoring Artifacts](../guides/artifact-authoring.md).

---

## How a page reaches the engine

A page runs in a sandboxed frame on the artifact origin, which holds no
credential. The runtime installs `window.crewlet`, which talks to the **host**
(the dashboard that embedded the frame) over a `MessagePort`. The host calls the
engine as the signed-in viewer, and the engine decides each call again.

```mermaid
sequenceDiagram
    participant Page as Page script
    participant RT as window.crewlet (runtime)
    participant Host as Dashboard (host)
    participant API as Engine API
    RT->>Host: hello with the frame's nonce
    Host->>RT: one MessagePort
    Page->>RT: crewlet.data.collection("review").merge(...)
    RT->>Host: call over the port
    Host->>Host: capability declared by this version?
    Host->>API: write as the viewer (Idempotency-Key)
    API-->>Host: verdict
    Host-->>RT: outcome
    RT-->>Page: resolved promise
```

Four rules hold whatever a page does:

1. **A page never names its own artifact.** The host binds every call to the
   artifact it embedded, so a page cannot address another's data or room.
2. **A page never holds a credential.** No token, cookie or session id crosses
   the port; `identity` answers display facts only.
3. **Capabilities are checked twice.** The host refuses an undeclared call (a
   fast, readable error); the engine authorizes every call against the viewer's
   share and the collection rules (the real boundary).
4. **Every message is validated** on both sides. An unknown call is refused;
   an unknown field in a value is preserved.

---

## Versions of the contract

A version pins its contract at publish (`contract:
"latest"` resolves to this engine's own, the newest it serves, and is stored
exactly). The engine serves every contract any published version pins. One [built
without the page runtime](../getting-started/installation.md) lacks its own, and
a node an upgrade hasn't reached lacks a newer page's: either refuses to publish
or open a page on a contract it lacks, and says which it is. Within a major
version everything is **additive**: new methods, optional fields, refusal
codes. Treat an unrecognised refusal code as a generic failure.
`crewlet.version` is the exact contract the page runs.

A page never includes the runtime: the origin places it as the first script
of every HTML page of a version that pins a contract, named by its bytes,
`/_crewlet/runtime/<contract>/runtime.<digest>.js` (the first 16 hex digits
of its SHA-256). That name is public and kept a year (`public,
max-age=31536000, immutable`); a runtime fix ships under the same contract as a
new name. `/_crewlet/runtime/<contract>/runtime.js` still answers, as
`public, no-cache, must-revalidate` with an `ETag`; an unchanged runtime answers `304`.

The artifact kit is versioned by the page: it links `/_crewlet/kit/<version>/`
with an exact version, and the engine serves every kit version it has shipped,
public and immutable. The [authoring guide](../guides/artifact-authoring.md)
names the newest.

---

## The surface

```ts
interface Crewlet {
  readonly version: string;
  readonly ready: Promise<void>;             // resolves once the host handshake completes
  readonly capabilities: {
    has(name: Capability): boolean;
    list(): Capability[];
  };
  readonly connection: Connection;
  readonly identity: IdentityApi;            // capability "identity"
  readonly data: DataApi;                    // capability "db"
  readonly state: StateApi;                  // capability "state"
  readonly presence: PresenceApi;            // capability "presence"
  readonly assets: AssetsApi;                // capability "assets"
  openLink(url: string): Promise<boolean>;   // always available
  print(): Promise<boolean>;                 // always available; a design's artboards print
  readonly theme: ThemeApi;                  // always available
  readonly comments: CommentsApi;            // always available
}

type Capability = "db" | "state" | "identity" | "presence" | "assets";
type Unsubscribe = () => void;
type Json = null | boolean | number | string | Json[] | { [k: string]: Json };
```

A namespace whose capability the version did not declare exists, and every
call on it rejects with `capability_not_declared`.

`capabilities` answers from the page's first script (the origin writes the
frame's grant on the runtime's element), so a page may branch on
`capabilities.has` before `ready` resolves, and the answer is the same after the
handshake. Calls made earlier wait for the handshake. The viewer and the room
are known only once `ready` has resolved.

### Connection

```ts
type ConnectionState = "live" | "reconnecting" | "offline";

interface Connection {
  readonly state: ConnectionState;
  subscribe(cb: (state: ConnectionState) => void): Unsubscribe;
}
```

`reconnecting` means the host lost its socket and is re-establishing it; reads
answer from what the page holds, and writes wait. On reconnect the host rejoins
the artifact's room and the runtime re-reads what missed pushes would have
changed.

### Identity

```ts
interface Person {
  seat: string;                              // the seat handle: the value a person column stores
  kind: "human" | "agent";
  displayName: string;
  avatar?: { character: string; hue: string };   // an agent's face: its character and node hue
}

interface Viewer extends Person {
  role: "viewer" | "commenter" | "contributor" | "editor" | "owner";
}

interface IdentityApi {
  me(): Promise<Viewer>;
  people(): Promise<Person[]>;               // every seat of the company, for a person picker
  subscribe(cb: (me: Viewer) => void): Unsubscribe;   // the viewer's role changed
}
```

Never a token, a login or an email address. `me` answers every signed-in
viewer; one without a seat (an operator's API token) has an empty `seat`, which
a person column cannot store, and the name the dashboard shows them. Their
session is in the presence roster too, named the same way. `people` answers
from the chart the viewer's dashboard holds, so a page learns no one the viewer
could not see; a seat a value names that it does not list has left the company.
When the viewer's share is removed while the page is open, the host withdraws
the page's room and every later call rejects with `forbidden`.

### Data

A collection is read and written by name. Every write is one engine write: a
batch of ops applied all or nothing, in the store's log order, identically on
every data node.

```ts
interface Doc<T = Record<string, Json>> {
  id: string;
  data: T;
  version: number;                           // the document's version; pass it as ifVersion to guard a write
  createdBy: string; createdAt: string;      // seat handle, RFC 3339
  updatedBy: string; updatedAt: string;
  pending: boolean;                          // a local write on it is not yet decided
}

interface Page<T> { docs: Doc<T>[]; cursor?: string }

interface Query {
  where?: [field: string, op: QueryOp, value: Json][];   // ANDed, at most 16; `in` takes a list of at most 100
  order?: [[field: string, dir: "asc" | "desc"]];        // one field; the document id breaks ties
  limit?: number;                            // at most 500, 100 when unset
  cursor?: string;                           // the cursor the previous page answered
}

type QueryOp = "eq" | "ne" | "lt" | "lte" | "gt" | "gte" | "in" | "contains" | "prefix";

interface WriteOptions { ifVersion?: number }

type Verdict = "applied" | "conflict" | "invalid" | "forbidden" | "quota" | "gone";

interface WriteOutcome {
  verdict: Verdict | "pending";              // pending: accepted, this node has not applied it yet
  seq?: number;                              // the write's place in the store's history
  reason?: string;                           // why, for every verdict but applied
  conflict?: Doc[];                          // the current documents, on a conflict
}

interface Collection<T = Record<string, Json>> {
  readonly name: string;
  get(id: string): Promise<Doc<T> | null>;
  list(opts?: { cursor?: string; limit?: number }): Promise<Page<T>>;
  query(q: Query): Promise<Page<T>>;
  subscribe(
    cb: (docs: Doc<T>[], change: { changed: string[]; removed: string[] }) => void,
    onError?: (err: CrewletError) => void,   // the subscription was refused; cb is never called
  ): Unsubscribe;

  set(id: string, fields: Partial<T>, opts?: WriteOptions): Promise<WriteOutcome>;     // replace, creating it
  merge(id: string, fields: Partial<T>, opts?: WriteOptions): Promise<WriteOutcome>;   // set the named fields
  delete(id: string, opts?: WriteOptions): Promise<WriteOutcome>;
  increment(id: string, field: string, by: number, opts?: WriteOptions): Promise<WriteOutcome>;
  append(id: string, field: string, value: Json, opts?: WriteOptions): Promise<WriteOutcome>;
  add(id: string, field: string, value: Json, opts?: WriteOptions): Promise<WriteOutcome>;
  remove(id: string, field: string, value: Json, opts?: WriteOptions): Promise<WriteOutcome>;
}

interface Batch {
  set(collection: string, id: string, fields: Record<string, Json>, opts?: WriteOptions): Batch;
  merge(collection: string, id: string, fields: Record<string, Json>, opts?: WriteOptions): Batch;
  delete(collection: string, id: string, opts?: WriteOptions): Batch;
  increment(collection: string, id: string, field: string, by: number, opts?: WriteOptions): Batch;
  append(collection: string, id: string, field: string, value: Json, opts?: WriteOptions): Batch;
  add(collection: string, id: string, field: string, value: Json, opts?: WriteOptions): Batch;
  remove(collection: string, id: string, field: string, value: Json, opts?: WriteOptions): Batch;
  commit(): Promise<WriteOutcome>;           // one write, all or nothing
}

interface DataApi {
  collection<T = Record<string, Json>>(name: string): Collection<T>;
  batch(): Batch;
  schema(): Promise<CollectionSchema[]>;     // the collections and their columns, as declared
  undo(): Promise<WriteOutcome | null>;      // the page's own last write on this tab; null when there is none
  redo(): Promise<WriteOutcome | null>;      // the page's last undo, undone; null when there is none
}

interface CollectionSchema {
  name: string;
  title?: string;
  columns?: Column[];                        // absent for a schemaless collection
}

interface Column {
  key: string;
  type: string;                              // text, longtext, number, checkbox, select, multiselect, status, person, date, url, rating
  label?: string;
  required?: boolean; primary?: boolean; hidden?: boolean;
  min?: number; max?: number; max_length?: number; max_items?: number;
  options?: { id: string; label: string; color?: string; category?: string; archived?: boolean }[];
}
```

A schema is answered as the engine holds it, so a column carries more fields
(its write rule, its default); unknown fields are preserved.

Each method is one op of the engine's write:

| Method | Op | Effect |
|---|---|---|
| `set` | `set` | Replaces the document's fields, creating it |
| `merge` | `merge` | Sets the named top-level fields, leaves the rest |
| `delete` | `delete` | Tombstones the document, so a client catching up sees the delete |
| `increment` | `increment` | Adds a number to a numeric field |
| `append` | `append` | Grows a long-text field, or adds an element to an array field |
| `add`, `remove` | `add`, `remove` | Adds or removes an element of an array field (a multiselect) |

Without `ifVersion` a write is blind, as a checkbox click should be. With it,
the whole batch is refused as a `conflict` when any guarded document has moved,
and `conflict` carries the current documents.

| Verdict | Means |
|---|---|
| `applied` | Every op took effect |
| `conflict` | A guarded document moved since the version the page passed |
| `invalid` | A name, value or type broke the grammar or the schema |
| `forbidden` | A collection or column rule refused the viewer's role or kind |
| `quota` | A store bound or the company's datastore quota |
| `gone` | The store was purged or the artifact trashed |
| `pending` | Accepted, not yet applied on the answering node; the runtime resolves it from the push that follows |

A write RESOLVES with its verdict whichever side of the log decided it: a value
the grammar refuses before anything is appended is `invalid` like one the
applier refuses, a share that writes no data is `forbidden`, a trashed or purged
store is `gone`. A write REJECTS only where nothing was decided:
`rate_limited` (this node's write budget is spent; the message says how long to
wait, and the same write may be resent), `capability_not_declared` (refused by
the host) and `unavailable` (the engine could not be reached; nothing was
written unless a later read shows it). That read is made at once: the host
reads again the documents an `unavailable` write names, so a subscription
shows what landed, and the same ops sent again are a new write, which the
engine applies again if the first landed.

`undo` and `redo` step through the writes this page made on this tab, never a
collaborator's, and answer like a write: `conflict` when somebody has changed a
field since, `invalid` when the history no longer holds the write.

Reads honour the collection's read rule on every path, subscriptions included:
a page reading an `own_rows` collection receives only the viewer's rows, unless
the viewer is an editor.

`subscribe` delivers the collection's current documents, then every change as
the engine applies it, with the documents a remote write changed in `changed`.
A refused subscription (`forbidden`, `not_found`, `capability_not_declared`,
`unavailable`) calls `onError` once and never the callback, since an empty
collection and an unreadable one are different answers; without `onError` the
refusal is reported on the console. In contract 1.0 a subscription is to a whole
collection and a page filters on its side; a store holds at most 50 000
documents across its collections.

A query filters and orders only on paths the collection indexes (its declared
columns, or what a schemaless collection's documents hold), else it is refused
`invalid` naming the path. `contains` asks whether an array field holds the
value; `prefix` whether a text field starts with it.

### State

Per-viewer state that follows the viewer across devices, invisible to everybody
else, in the artifact's private store. The method names match Claude's artifact
storage, so a page written for it moves with small changes.

```ts
interface StateApi {
  get(key: string): Promise<Json | null>;
  set(key: string, value: Json): Promise<void>;
  delete(key: string): Promise<void>;
  list(prefix?: string): Promise<string[]>;
}
```

A value is at most 64 KiB of JSON, written whole, last write wins. A page
written for Claude's `window.storage` may opt in to an adapter that maps it onto
`crewlet.state`; there is no `window.claude` alias and no synchronous
`localStorage` emulation.

### Presence

```ts
interface Focus { version?: number; region?: string; collection?: string; doc?: string; field?: string }

interface Member extends Person {           // the person the chart says holds the session
  session: string;                           // one per tab
  activity: "viewing" | "editing" | "idle";
  focus: Focus;
  at: string;
}

interface Roster {
  members: Member[];
  counts?: { human: number; agent: number }; // members past the fifty presented
  truncated: boolean;
}

interface PresenceApi {
  roster(): Roster;
  subscribe(cb: (roster: Roster) => void): Unsubscribe;
  set(state: { activity?: Member["activity"]; focus?: Focus }): void;   // throttled to 10 a second
}
```

Presence is best effort: a member disappears 45 seconds after their last frame,
a room past 50 members presents the 50 most recently active plus counts, and
agents working on the artifact appear like people. `region` is a name the page
chooses for where the viewer is (a tab, a chart), at most 64 characters.

THE ROOM IS DRAWN ONCE, by the dashboard, in the artifact's bar: everybody with
the page open. A page draws presence only where it places a reader, by their
`focus`: the kit's `<crewlet-sheet>` rings the cells of members focused in its
collection and names them in a small stack, never the whole room. A page that
draws its own presence follows the same rule, so nobody is shown twice.

### Assets

```ts
interface Asset { id: string; name: string; contentType: string; size: number }

interface AssetsApi {
  list(): Promise<Asset[]>;
  url(id: string): string;                   // a URL the page may use in src or href
}
```

Assets are uploaded by the artifact's editors from the dashboard, the harness or
an agent's tool, never by a page.

### Opening links

```ts
crewlet.openLink(url: string): Promise<boolean>
```

The frame cannot open a window. `openLink` asks the host, which shows the viewer
the destination and opens it in a new tab with no opener if they confirm. It
resolves `true` when the viewer opened it, else `false`. Only `https:` and
`http:` URLs are accepted.

### Links to the page's own files

A frame holds only the artifact's pages. A link (`<a href>`, an image map's
`<area>`, an SVG `<a>`) to any other file of the artifact (a picture, SVG,
video, PDF or asset) opens in the runtime's **file viewer** over the page; the
frame stays where it is. Nothing to call or declare:

- **Pictures, video and sound are shown** as large as the frame fits. Each is
  named, and captioned, by the link's picture's `alt` text, else the link's
  `aria-label`, `title` or words. Video and sound use the browser's controls.
- **Any other file is named, not shown.** A PDF, font or data file cannot be
  drawn in the page, so the viewer says so beside its name; a file the version
  does not hold is said to be missing.
- **The page's other linked files are a step away**, in the page's order, by the
  Previous and Next buttons or the arrow keys.
- **Escape, the Close button or a click on the dark around the file closes
  it**, and focus returns to the link. While it is open the page behind is
  inert and hears no keys or clicks.

A link to a page of the version (`.html`, `.htm`) is followed by the frame, and
a link to another site still needs `openLink`. A click with a modifier key is
left to the browser, and a page that handles a link's click itself
(`event.preventDefault()`) keeps it.

### Printing a board

```ts
crewlet.print(): Promise<boolean>
```

The frame has no print dialog (its sandbox never allows modals). `print` asks
the host and needs no capability. On a `design`'s artboard, the dashboard covers
the window with that board alone, at its own size, and hands the browser a page
of the board's size holding nothing else, which the reader can save as a PDF;
the promise resolves `true` once the print was handed over.

It is refused with `forbidden` unless the reader acted just now (a click or key
press in the page or the dashboard around it), so call it from a button's click
handler. It is refused with `unavailable` where the host offers no print, as on
a plain `html` page, which the reader prints from the browser.

### Theme

```ts
interface ThemeApi {
  readonly mode: "light" | "dark";
  subscribe(cb: (mode: "light" | "dark") => void): Unsubscribe;
}
```

An artifact follows its reader's appearance setting. The kit's `theme.js`
applies it before first paint; `crewlet.theme` is for a page that draws its own
charts.

### Comments

```ts
interface CommentsApi {
  anchor(name: string, element: Element): Unsubscribe;  // name: [a-z0-9][a-z0-9._-]{0,63}
}
```

A reader comments on an artifact from the dashboard, on a part of the page or
the whole version ([Comments](../concepts/artifacts.md#comments)). A page names
the parts worth commenting on as **anchors**, and a thread pinned to one follows
it into every later version that declares the same name:

```html
<section data-crewlet-anchor="pricing">…</section>
```

The attribute is the declaration. `crewlet.comments.anchor(name, element)` is
the same from script: it checks the name (rejecting with `invalid`), sets the
attribute and returns a function that removes it. Declare names as literals:
the engine finds a version's anchors in its files, so a name built at run time
is not found and its threads read as outdated on the next version. Without an
anchor, a comment is a point, as fractions of the page's width and height,
which moves when the page reflows.

The page takes no part in a comment. While the reader has comments on show, the
runtime tells the host where each declared anchor is drawn (`comments.layout`),
again whenever the page or an element in it scrolls. In Comment mode it draws
the host's comment-pin pointer over the whole page (a link's or button's own
pointer included, since a click there places a comment and presses nothing) and
reports the reader's click, the innermost anchor under it and that anchor's
text, up to 1 KiB (`comments.pick`). On the host's request it draws a picture of
the region as the reader sees it, with each scrolled element, fixed bar and
sticky header where the scroll has it, and its images, canvases, video frames
and fonts drawn in (`comments.crop`). It reads only what crosses the region's
rows, draws each image's visible part once at the reader's screen density (800
pixels at most on the longer side), and reads a file the page may not draw out
again from the page's own origin; one it cannot read, or not read within 2
seconds, is drawn as a placeholder. None of these needs a capability. The host
checks every value and writes the comment itself, as the reader, from its own
composer; a page never sees a comment's words, writes one or opens one.

---

## Errors

Every call returns a promise (a subscription reports through its `onError`). A
rejection is a `CrewletError`, an `Error` carrying `{ code, message }`, with
`code` one of:

| Code | Means |
|---|---|
| `capability_not_declared` | The version did not declare the capability this call needs |
| `forbidden` | The viewer's share does not allow it |
| `not_found` | No such collection, document or asset |
| `invalid` | The call's arguments are malformed |
| `rate_limited` | Too many writes; the message says how long to wait |
| `unavailable` | The host could not reach the engine |

Data writes, `undo` and `redo` resolve with a `WriteOutcome` for every verdict
the engine decided, so a page handles `conflict`, `invalid` and `forbidden` as
answers, not exceptions; they reject only with `rate_limited`,
`capability_not_declared` or `unavailable`.
