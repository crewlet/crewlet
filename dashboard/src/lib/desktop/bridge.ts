// The Crewlet desktop app's own bridge.ts defines these types; this is a copy the dashboard pins.
export const DESKTOP_PROTOCOL = 1 as const;

/** Methods a dashboard may call. Each is also a capability name. */
export const DESKTOP_METHODS = [
  "notify",
  "badge",
  "external.open",
  "browser.open",
  "browser.state",
  "browser.read",
  "browser.act",
  "page.pin",
  "browser.begin",
  "browser.end",
  "browser.handoff",
  "file.taken",
  "file.hold",
  "file.list",
  "file.get",
  "file.export",
  "appearance.set",
  "browser.show",
  "browser.request",
] as const;
export type DesktopMethod = (typeof DESKTOP_METHODS)[number];

/** Events the app sends a dashboard that listens for them. Each is also a capability name. */
export const DESKTOP_EVENTS = [
  "ask.open",
  "notification.click",
  "pin.captured",
  "browser.changed",
  "browser.stopped",
  "file.received",
  "file.released",
  "layout.changed",
] as const;
export type DesktopEvent = (typeof DESKTOP_EVENTS)[number];

export type DesktopCapability = DesktopMethod | DesktopEvent;

/** Keys a `press` action may send. */
export const BROWSER_KEYS = [
  "Enter",
  "Tab",
  "Escape",
  "Backspace",
  "ArrowUp",
  "ArrowDown",
  "ArrowLeft",
  "ArrowRight",
  "PageUp",
  "PageDown",
  "Home",
  "End",
  "Space",
] as const;
export type BrowserKey = (typeof BROWSER_KEYS)[number];

/**
 * One step in the person's browser. `ref` names an element from the snapshot
 * the step cites; a step citing an older snapshot is refused as stale.
 */
export type BrowserAction =
  | { kind: "click"; ref: number }
  | { kind: "type"; ref: number; text: string; submit?: boolean }
  | { kind: "select"; ref: number; option: string }
  | { kind: "press"; key: BrowserKey }
  | { kind: "scroll"; direction: "up" | "down" }
  | { kind: "navigate"; url: string }
  | { kind: "back" }
  | { kind: "forward" };

export interface EncodedImage {
  mime: "image/png" | "image/jpeg";
  /** Base64, without a data: prefix. */
  data: string;
  /** In pixels. */
  width: number;
  height: number;
}

export interface BrowserState {
  open: boolean;
  /** The page, only once this engine may read the site it is on. */
  url: string | null;
  title: string | null;
}

export interface BrowserSnapshot {
  /** Cite it in `browser.act`. A snapshot is spent by one action, or by the page moving. */
  snapshotId: string;
  url: string;
  title: string;
  viewport: { width: number; height: number };
  /** The page's accessibility tree as an outline; interactive elements carry `[ref=N]`. */
  outline?: string;
  screenshot?: EncodedImage;
  /** The text the person selected on the page. */
  selection?: string;
}

export interface PinCapture {
  /** The captured view with the pin and drawing on it. */
  image: EncodedImage;
  /** Where the pin was placed, in the image's pixels; null when no pin was placed. */
  pin: { x: number; y: number } | null;
  comment: string;
  source: { kind: "browser" | "dashboard"; url: string; title: string };
  capturedAt: string;
}

export interface MethodArgs {
  notify: { title: string; body?: string; tag?: string; silent?: boolean };
  badge: { count: number };
  "external.open": { url: string };
  "browser.open": { url: string };
  "browser.state": Record<string, never>;
  "browser.read": {
    scopeId?: string;
    outline?: boolean;
    screenshot?: boolean;
    selection?: boolean;
  };
  "browser.act": { scopeId?: string; snapshotId: string; action: BrowserAction };
  "page.pin": Record<string, never>;
  /**
   * Asks the person once to let this engine work one step in the browser, on
   * the listed sites only (https origins or host names, at most five). Opens
   * the browser. Inside the scope, reads and ordinary steps run without asking;
   * risky steps (creating, deleting, paying, submitting, downloading, leaving
   * the sites) always ask. The scope ends with `browser.end`, Stop, or the
   * browser closing. `url`, on one of the sites, is the page it opens first.
   */
  "browser.begin": { title: string; sites: string[]; url?: string; detail?: string };
  "browser.end": { scopeId: string };
  /**
   * Hands the page to the person, for what an engine must never do: sign in,
   * pass a check, type a secret. Resolves when they press Continue.
   */
  "browser.handoff": { scopeId?: string; kind: "sign-in" | "verify" | "other"; message: string };
  /** The dashboard saved a `file.received` file where it belongs; the app drops its own copy. */
  "file.taken": { fileId: string };
  /**
   * The dashboard keeps a `file.received` file for a later step (a form the
   * person saves next): the app keeps its private copy until `file.taken`, and
   * saves it to Downloads only [FILE_HOLD_MS] after it arrived or when the app
   * quits, instead of after [FILE_TAKE_MS].
   */
  "file.hold": { fileId: string };
  /** The files the app holds for this engine now, so a reloaded dashboard finds them again. */
  "file.list": Record<string, never>;
  /** A held file's contents again, for a dashboard that lost them (a reload). */
  "file.get": { fileId: string };
  /** Saves a copy of a held file to the person's Downloads folder now; the app keeps holding it. */
  "file.export": { fileId: string };
  /**
   * The dashboard's look, so the app's own window, browser panel and title
   * bar match it: the mode (`system` follows the computer) and the kit theme's
   * id (`data-palette`), as the dashboard writes them.
   */
  "appearance.set": Appearance;
  /** Brings the browser forward as it is, without loading anything. */
  "browser.show": Record<string, never>;
  /**
   * Asks to use the browser on one site, outside a plan step: the person
   * answers in the app (allow once, always for this site, or no), never in a
   * page. Allowed, the browser opens `url` and the answer is a scope on that
   * site only, with the same rules as a plan step's (risky steps always ask).
   * A site the person always allows is granted without asking again; they
   * take it back under Manage allowed sites. `untrusted` says the request
   * follows text read from a web page: the app then asks even for a site the
   * person always allows, and shows the full address. A request for the site
   * of the step in progress returns that step without a question, since a
   * step there may open any of its addresses anyway.
   */
  "browser.request": { url: string; reason: string; untrusted?: boolean };
}

/** A dashboard's look: light, dark or the computer's, and a kit theme by its id. */
export interface Appearance {
  mode: "light" | "dark" | "system";
  palette: string;
}

/** A file the app holds for a dashboard: what it is, and until when it is held before it goes to Downloads. */
export interface HeldFile {
  fileId: string;
  scopeId: string;
  name: string;
  mime: string;
  size: number;
  /** When the app stops holding it, in milliseconds since the epoch. */
  until: number;
  /** The copy the app saved in the person's Downloads folder when it arrived, by name; null when none could be saved. */
  savedAs: string | null;
}

export interface MethodResults {
  notify: { shown: boolean };
  badge: { count: number };
  "external.open": { opened: true };
  "browser.open": { opened: true };
  "browser.state": BrowserState;
  "browser.read": BrowserSnapshot;
  "browser.act": { url: string; title: string };
  "page.pin": { started: true };
  "browser.begin": { scopeId: string };
  "browser.end": { ended: true };
  "browser.handoff": { done: true };
  "file.taken": { taken: true };
  "file.hold": { held: true; until: number };
  "file.list": { files: HeldFile[] };
  "file.get": HeldFile & { data: string };
  "file.export": { saved: true; name: string };
  "appearance.set": { applied: true };
  "browser.show": { shown: true };
  "browser.request": { scopeId: string; site: string; always: boolean };
}

export interface EventPayloads {
  "ask.open": { source: "shortcut" | "menu" };
  "notification.click": { tag: string | null };
  "pin.captured": PinCapture;
  /**
   * The page changed. The address and title only while this engine may read
   * the site. `waiting` is the person's turn in the browser: a step there
   * waits for them to allow it (`approval`) or a hand-off waits for Continue
   * (`handoff`). An older app leaves it out.
   */
  "browser.changed": {
    open: boolean;
    url: string | null;
    title: string | null;
    loading: boolean;
    scopeId: string | null;
    waiting?: "approval" | "handoff" | null;
  };
  /** The person pressed Stop or closed the browser; the scope is over. */
  "browser.stopped": { scopeId: string; reason: "stop" | "closed" };
  /**
   * A file a step of the scope downloaded, after the person approved it. Given
   * to the dashboard only, so it can go straight into the form that needs it;
   * it must never reach the assistant. At most 10 MB. The dashboard calls
   * `file.taken` once the file is saved where it belongs, or `file.hold` while
   * it keeps the file for a later step; until then the app keeps its copy. The
   * app also saves a copy to the person's Downloads folder as the file arrives
   * (`savedAs`, null when it could not), so the person always has it; the held
   * copy goes after [FILE_TAKE_MS] (held: [FILE_HOLD_MS]) or when the app quits.
   */
  "file.received": {
    scopeId: string;
    fileId: string;
    name: string;
    mime: string;
    size: number;
    data: string;
    savedAs: string | null;
  };
  /**
   * The app no longer holds a file: the dashboard took it (`taken`), or it went
   * to Downloads (`downloads`, under `savedAs`, the name there).
   */
  "file.released": {
    fileId: string;
    name: string;
    reason: "taken" | "downloads";
    savedAs: string | null;
  };
  /** The window's layout, so the dashboard can fold its sidebar while the browser is open. */
  "layout.changed": { browserOpen: boolean; dashboardWidth: number; browserWidth: number };
}

export type DesktopPermission = "granted" | "prompt" | "denied";

/**
 * Why a call failed.
 * - `unsupported`: the app does not have this method.
 * - `invalid`: the arguments do not match the method.
 * - `activation`: the method needs a click or key press first.
 * - `denied`: the person said no, or a rule forbids it (typing into a password field).
 * - `unavailable`: not possible right now (the browser is closed).
 * - `stale`: the snapshot is spent or the page moved; read it again. For
 *   `file.taken`, the file is no longer held.
 * - `cancelled`: the person closed the prompt without answering, or the plan
 *   step is over (Stop, `browser.end`, or the panel closed); do not retry.
 * - `failed`: anything else.
 */
export type DesktopErrorCode =
  | "unsupported"
  | "invalid"
  | "activation"
  | "denied"
  | "unavailable"
  | "stale"
  | "cancelled"
  | "failed";

export interface DesktopErrorShape {
  code: DesktopErrorCode;
  message: string;
}

/**
 * What `invoke` rejects with. A plain object rather than an `Error`, because
 * Electron's context bridge passes an Error's message alone and drops its code.
 */
export interface DesktopError extends DesktopErrorShape {
  name: "CrewletDesktopError";
}

export type DesktopResult<T> = { ok: true; value: T } | { ok: false; error: DesktopErrorShape };

export interface CrewletDesktop {
  readonly protocol: typeof DESKTOP_PROTOCOL;
  readonly app: { readonly version: string; readonly platform: "darwin" | "win32" | "linux" };
  readonly capabilities: readonly DesktopCapability[];
  /** Whether a call would go ahead, ask the person first, or be refused. */
  permission(method: DesktopMethod): Promise<DesktopPermission>;
  /** Rejects with a [DesktopError]: `{ name, code, message }`. */
  invoke<M extends DesktopMethod>(method: M, args?: MethodArgs[M]): Promise<MethodResults[M]>;
  /** Returns the function that stops listening. */
  on<E extends DesktopEvent>(event: E, handler: (payload: EventPayloads[E]) => void): () => void;
}

/**
 * Methods that need a click or key press in the page just before the call.
 * `browser.begin` is not among them: the app asks the person itself before a
 * step starts, which is the consent, so a plan the person started can begin
 * its next step without another press.
 */
export const NEEDS_ACTIVATION: ReadonlySet<DesktopMethod> = new Set<DesktopMethod>([
  "external.open",
  "browser.open",
  "page.pin",
  "browser.show",
]);

/** How long the app waits for `file.taken` before it saves the file to Downloads. */
export const FILE_TAKE_MS = 15_000;

/** How long after it arrived the app keeps a file the dashboard holds (`file.hold`) before Downloads. */
export const FILE_HOLD_MS = 30 * 60_000;

/** The largest file `file.received` carries, in bytes. */
export const MAX_HANDOFF_BYTES = 10 * 1024 * 1024;
