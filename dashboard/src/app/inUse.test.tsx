/**
 * How a tab says that its reader is using it: on what they do to the page, at a
 * pace the engine's minute outlasts, and on every socket it opens.
 */

import { cleanup, fireEvent, renderHook } from "@testing-library/react";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { IN_USE_EVERY_MS } from "~/contract/presence.ts";
import { LiveSocket, Store } from "~/protocol/index.ts";
import { useInUse } from "./inUse.ts";

/** A WebSocket the test drives and whose `in_use` frames it counts. */
class RecordingWebSocket {
  static CONNECTING = 0;
  static OPEN = 1;
  static CLOSED = 3;
  static dials: RecordingWebSocket[] = [];
  readyState = RecordingWebSocket.CONNECTING;
  sent: string[] = [];
  onopen: (() => void) | null = null;
  onclose: ((e: CloseEvent) => void) | null = null;
  constructor() {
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
  drop(): void {
    this.readyState = RecordingWebSocket.CLOSED;
    this.onclose?.({ code: 1006, reason: "" } as CloseEvent);
  }
  said(): number {
    return this.sent.filter((raw) => raw === JSON.stringify({ kind: "in_use" })).length;
  }
}

beforeEach(() => {
  vi.useFakeTimers();
  RecordingWebSocket.dials = [];
  vi.stubGlobal("WebSocket", RecordingWebSocket);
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

function dial(n: number): RecordingWebSocket {
  const socket = RecordingWebSocket.dials[n];
  if (!socket)
    throw new Error(`the tab made ${RecordingWebSocket.dials.length} dials, not ${n + 1}`);
  return socket;
}

/** A page over an open socket, saying whether its reader is at it. */
function page(): LiveSocket {
  const socket = new LiveSocket(new Store());
  renderHook(() => useInUse(socket));
  socket.start();
  dial(0).open();
  return socket;
}

// NOTHING IS SAID OF A TAB NOBODY TOUCHES, however long it stays open, and
// everything a person does to a page says it, past a control that keeps the
// event to itself. A page that scrolls by itself says nothing.
// Mutations: say it on a timer, listen without `capture`, or add `scroll`.
test("what a person does to the page says they are at it, and an open tab does not", () => {
  page();
  vi.advanceTimersByTime(10 * IN_USE_EVERY_MS);
  fireEvent.scroll(window);
  expect(dial(0).said()).toBe(0);

  const control = document.body.appendChild(document.createElement("button"));
  const does = ["pointerdown", "pointermove", "keydown", "wheel", "touchmove"];
  for (const [i, use] of does.entries()) {
    control.addEventListener(use, (e) => e.stopPropagation());
    control.dispatchEvent(new Event(use, { bubbles: true }));
    expect(dial(0).said(), use).toBe(i + 1);
    vi.advanceTimersByTime(IN_USE_EVERY_MS);
  }
  control.remove();
});

// A PERSON AT WORK IS SAID TO BE AT IT EVERY TWENTY SECONDS, not at each key,
// and what comes after that long says it again.
// Mutation: drop the pace, and every move of the pointer is a frame.
test("somebody at work is told of at the contract's pace", () => {
  page();
  for (let at = 0; at < 3 * IN_USE_EVERY_MS; at += 1_000) {
    fireEvent.pointerMove(window);
    vi.advanceTimersByTime(1_000);
  }
  expect(dial(0).said()).toBe(3);
});

// A NEW SOCKET HAS HEARD NOTHING, so the first thing its reader does is said at
// once, whatever the last socket had said a moment before; and what they do
// while no socket is up is never said later, when they may have gone.
// Mutations: keep the pace across sockets, or queue what is said while down.
test("each socket is told afresh, and only of what its reader does on it", () => {
  page();
  fireEvent.keyDown(window, { key: "a" });
  expect(dial(0).said()).toBe(1);
  dial(0).drop();
  fireEvent.keyDown(window, { key: "b" });
  vi.advanceTimersByTime(1_000);
  dial(1).open();
  expect(dial(1).said()).toBe(0);
  fireEvent.keyDown(window, { key: "c" });
  expect(dial(1).said()).toBe(1);
});
