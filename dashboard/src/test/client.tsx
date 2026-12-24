/**
 * The frame's client for a suite that mounts one screen or control without
 * the frame: a store holding whatever the suite applies to it, and a socket
 * that dials nothing, so a component reading the store (which of Crewlet's
 * services the company runs, the org chart) reads the suite's answer. A
 * question the suite gives an answer to is answered with it, and any other waits.
 */

import type { ReactNode } from "react";
import { ClientContext } from "~/lib/store-hooks.ts";
import { LiveSocket, Store } from "~/protocol/index.ts";

/**
 * A socket that never opens, for a store nothing is pushed into. Exported for
 * a suite that builds its own client (to answer the socket's queries itself).
 */
export class InertWebSocket {
  static CONNECTING = 0;
  static OPEN = 1;
  static CLOSED = 3;
  readyState = InertWebSocket.CONNECTING;
  send(): void {}
  close(): void {}
}

/** The client around `children`, over `store` (an empty one unless the suite hands its own). */
export function TestClient({
  store,
  answers = {},
  asked,
  children,
}: {
  store?: Store;
  /** What the engine answers, by question. */
  answers?: Record<string, unknown>;
  /** Where each question asked is written, by its name. */
  asked?: string[];
  children: ReactNode;
}) {
  Object.defineProperty(globalThis, "WebSocket", { writable: true, value: InertWebSocket });
  const held = store ?? new Store();
  const socket = new LiveSocket(held);
  const waits = socket.query.bind(socket) as (...args: unknown[]) => Promise<unknown>;
  (socket as unknown as { query: typeof waits }).query = (...args) => {
    const question = String(args[0]);
    asked?.push(question);
    return question in answers ? Promise.resolve(answers[question]) : waits(...args);
  };
  return (
    <ClientContext.Provider value={{ store: held, socket }}>{children}</ClientContext.Provider>
  );
}
