/**
 * The Crewlet desktop app, as this dashboard reaches it: `window.crewletDesktop`,
 * the bridge the app puts in its dashboard view (`bridge.ts`).
 *
 * FEATURE-DETECTED, NEVER ASSUMED. The same build runs in a plain browser,
 * where there is no bridge, and in any version of the app, which lists what
 * it offers: every capability is asked before it is used, and a missing one
 * reads exactly like no app at all.
 */

import {
  DESKTOP_PROTOCOL,
  type CrewletDesktop,
  type DesktopCapability,
  type DesktopError,
  type DesktopErrorCode,
  type DesktopEvent,
  type DesktopMethod,
  type EventPayloads,
  type MethodArgs,
  type MethodResults,
} from "./bridge.ts";

declare global {
  interface Window {
    crewletDesktop?: CrewletDesktop;
  }
}

/** The app's bridge, or null in a plain browser or an app speaking another protocol. */
export function desktop(): CrewletDesktop | null {
  const bridge = typeof window === "undefined" ? undefined : window.crewletDesktop;
  if (!bridge || bridge.protocol !== DESKTOP_PROTOCOL || !Array.isArray(bridge.capabilities)) {
    return null;
  }
  return bridge;
}

/** Whether the app is here and lists `capability`. */
export function hasDesktop(capability: DesktopCapability): boolean {
  return desktop()?.capabilities.includes(capability) ?? false;
}

const CODES: readonly DesktopErrorCode[] = [
  "unsupported",
  "invalid",
  "activation",
  "denied",
  "unavailable",
  "stale",
  "cancelled",
  "failed",
];

/** Whether `err` is the bridge's refusal: a plain object, never an `Error`. */
export function isDesktopError(err: unknown): err is DesktopError {
  if (typeof err !== "object" || err === null) return false;
  const e = err as Partial<DesktopError>;
  return (
    e.name === "CrewletDesktopError" &&
    typeof e.code === "string" &&
    CODES.includes(e.code) &&
    typeof e.message === "string"
  );
}

/** The bridge's refusal of a call this dashboard could not make: no app, or a method it lacks. */
function unsupported(method: DesktopMethod): DesktopError {
  return {
    name: "CrewletDesktopError",
    code: "unsupported",
    message: `This app cannot do ${method}.`,
  };
}

/**
 * Call `method`; rejects with a [DesktopError] (anything else the bridge
 * throws is read as `failed`).
 */
export async function invokeDesktop<M extends DesktopMethod>(
  method: M,
  args: MethodArgs[M],
): Promise<MethodResults[M]> {
  const bridge = desktop();
  if (!bridge?.capabilities.includes(method)) throw unsupported(method);
  try {
    return await bridge.invoke(method, args);
  } catch (err) {
    if (isDesktopError(err)) throw err;
    throw {
      name: "CrewletDesktopError",
      code: "failed",
      message: err instanceof Error ? err.message : "The app could not do that.",
    } satisfies DesktopError;
  }
}

/** Listen for `event` where the app sends it; returns the function that stops listening. */
export function onDesktop<E extends DesktopEvent>(
  event: E,
  handler: (payload: EventPayloads[E]) => void,
): () => void {
  const bridge = desktop();
  if (!bridge?.capabilities.includes(event)) return () => {};
  return bridge.on(event, handler);
}
