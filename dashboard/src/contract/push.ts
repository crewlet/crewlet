/**
 * A person's notifications in a browser (`internal/pushdevice`): what they may
 * be told there, what the page states of this browser and what the engine makes
 * of it, and the worker that shows them (`app/sw.js`).
 */

/** What a person may be told, in the order it is offered (`personpush.Groups`). */
export const PUSH_GROUPS = ["needs_you", "messages", "finished"] as const;

/**
 * Why a browser is told nothing (`pushdevice.Off`): its person removed it, the
 * sign-in it was turned on under is over, it subscribed under a key the company
 * does not send under, or its push service would not take the first message.
 */
type PushOff = "removed" | "ended" | "server_key" | "refused";

/** One browser its person gets notifications in. */
export interface PushDevice {
  id: string;
  /** What the browser says it is; absent where this node cannot open it. */
  user_agent?: string;
  /** Its push service, by its origin; absent with [user_agent]. */
  service?: string;
  groups: string[];
  added_at: string;
  seen_at: string;
}

/** What `GET /auth/push` answers. */
export interface PushDevices {
  /** Whether this engine sends any: it needs an https address of its own. */
  available: boolean;
  /** The key a browser subscribes under, where it does. */
  server_key?: string;
  devices: PushDevice[];
}

/** What `POST /auth/push` takes: this browser's subscription, and what to tell it. */
export interface PushStatement {
  endpoint: string;
  p256dh: string;
  auth: string;
  server_key: string;
  groups: string[];
  /**
   * Somebody pressed for it: the engine asks for a proof that has aged and sends
   * a first message. False where a page restates what its browser holds.
   */
  turned_on: boolean;
}

/** What `POST /auth/push` answers: on under an id, or off and why. */
export interface PushStated {
  on: boolean;
  id?: string;
  off?: PushOff;
  /** Whether its push service took the first message a press sends. */
  reached: boolean;
}

/** Where the engine serves the worker, unhashed: a browser knows one by its address. */
export const PUSH_WORKER_URL = "/static/dashboard/sw.js";

/** The page the worker is for, which its answer's `Service-Worker-Allowed` admits. */
export const PUSH_WORKER_SCOPE = "/dashboard";

/** The one Trusted Types policy the page may make (`pagepolicy.WorkerPolicy`). */
export const PUSH_WORKER_POLICY = "crewlet-worker";
