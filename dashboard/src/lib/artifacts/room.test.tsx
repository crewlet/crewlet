/**
 * Where a screen stands in an artifact's room, against the live socket: still
 * being joined only while the socket asks again, and refused, in the engine's
 * words, once nothing will.
 */

import { act, cleanup, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { useArtifactRoom } from "./room.ts";
import { ClientContext } from "../store-hooks.ts";
import { LiveSocket, Store } from "~/protocol/index.ts";

class RecordingWebSocket {
  static CONNECTING = 0;
  static OPEN = 1;
  static CLOSED = 3;
  static dials: RecordingWebSocket[] = [];
  readyState = RecordingWebSocket.CONNECTING;
  sent: string[] = [];
  onopen: (() => void) | null = null;
  onmessage: ((e: MessageEvent) => void) | null = null;
  onclose: ((e: CloseEvent) => void) | null = null;
  onerror: (() => void) | null = null;
  constructor(readonly url: string) {
    RecordingWebSocket.dials.push(this);
  }
  send(data: string): void {
    this.sent.push(data);
  }
  close(): void {}
  open(): void {
    this.readyState = RecordingWebSocket.OPEN;
    this.onopen?.();
  }
  joins(): Record<string, unknown>[] {
    return this.sent
      .map((raw) => JSON.parse(raw) as Record<string, unknown>)
      .filter((frame) => frame.kind === "artifact_join");
  }
  push(frame: unknown): void {
    this.onmessage?.({ data: JSON.stringify(frame) } as MessageEvent);
  }
}

const A = "3182200c-c21d-5011-bfa6-79a51219e345";

beforeEach(() => {
  vi.useFakeTimers();
  RecordingWebSocket.dials = [];
  Object.defineProperty(globalThis, "WebSocket", { writable: true, value: RecordingWebSocket });
  vi.stubGlobal(
    "fetch",
    vi.fn(async () => new Response("{}", { status: 503 })),
  );
});

afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

/** Where the room stands, in one line a case reads. */
function Probe() {
  const { state } = useArtifactRoom(A, true);
  const said = state.kind === "refused" ? `refused ${state.code}: ${state.detail ?? "-"}` : "";
  return <output>{said || state.kind}</output>;
}

/** A screen in A's room over an open socket. */
function mount(): RecordingWebSocket {
  const store = new Store();
  const socket = new LiveSocket(store);
  socket.start();
  const sock = RecordingWebSocket.dials[0]!;
  sock.open();
  render(
    <ClientContext.Provider value={{ store, socket }}>
      <Probe />
    </ClientContext.Provider>,
  );
  return sock;
}

const standing = () => screen.getByRole("status").textContent;

/** The node's answer that it could not decide the join, naming `retryAfter`. */
function undecided(id: unknown, retryAfter: number, detail?: string) {
  return {
    kind: "error",
    id,
    what: "artifact_join",
    error: "unavailable",
    artifact: A,
    retry_after: retryAfter,
    ...(detail === undefined ? {} : { detail }),
  };
}

// ASKED AGAIN, SO STILL BEING JOINED: the socket armed the wait the node
// named, and the answer to that ask puts the screen in the room.
test("a join the node could not decide yet is being joined, and is in once asked again", async () => {
  const sock = mount();
  act(() => sock.push(undecided(sock.joins()[0]!.id, 4)));
  expect(standing()).toBe("joining");

  await act(() => vi.advanceTimersByTimeAsync(4_000));
  const again = sock.joins();
  expect(again).toHaveLength(2);
  act(() =>
    sock.push({
      kind: "result",
      id: again[1]!.id,
      what: "artifact_join",
      data: { artifact: A, session: "s1", role: "viewer", roster: { members: [] }, through: 0 },
    }),
  );
  expect(standing()).toBe("joined");
});

// A ZERO ARMS NOTHING, so the room is refused, in the engine's words for what
// to do, where it said "joining" for ever while nothing asked. Mutation: read
// `unavailable` as still joining whatever the socket said, and the screen
// waits on an ask that never comes.
test("a join no wait clears is refused in the engine's words, and not asked again", async () => {
  const sock = mount();
  const said = "This node is shutting down. Ask another node.";
  act(() => sock.push(undecided(sock.joins()[0]!.id, 0, said)));
  expect(standing()).toBe(`refused unavailable: ${said}`);

  await act(() => vi.advanceTimersByTimeAsync(120_000));
  expect(sock.joins()).toHaveLength(1);
  expect(standing()).toBe(`refused unavailable: ${said}`);
});
