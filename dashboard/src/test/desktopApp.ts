/**
 * The Crewlet desktop app as a suite stands it up: `window.crewletDesktop`
 * offering a list of capabilities, its calls answered by the suite, and its
 * events raised by the suite, so a page is tested as it runs inside the app.
 */

import { vi } from "vitest";
import type { CrewletDesktop, DesktopEvent, EventPayloads } from "~/lib/desktop/bridge.ts";
import { FILE_HOLD_MS } from "~/lib/desktop/bridge.ts";
import { handFile, type HandedFile } from "~/lib/desktop/handoff.ts";

/** The app a suite installed: every call it took, and a way to raise its events. */
export interface FakeDesktop {
  invoke: ReturnType<typeof vi.fn>;
  emit: <E extends DesktopEvent>(event: E, payload: EventPayloads[E]) => void;
}

/** Install the app offering `capabilities`, its calls answered by `answer`; removed by [removeDesktop]. */
export function installDesktop(
  capabilities: readonly string[],
  answer: (method: string, args: unknown) => unknown | Promise<unknown> = () => ({}),
): FakeDesktop {
  const handlers = new Map<string, Set<(p: unknown) => void>>();
  const invoke = vi.fn(async (method: string, args?: unknown) => answer(method, args));
  window.crewletDesktop = {
    protocol: 1,
    app: { version: "1.0.0", platform: "darwin" },
    capabilities: capabilities as CrewletDesktop["capabilities"],
    permission: vi.fn(),
    invoke: invoke as unknown as CrewletDesktop["invoke"],
    on: ((event: string, handler: (p: unknown) => void) => {
      const set = handlers.get(event) ?? new Set();
      set.add(handler);
      handlers.set(event, set);
      return () => set.delete(handler);
    }) as unknown as CrewletDesktop["on"],
  };
  return {
    invoke,
    emit: (event, payload) => {
      for (const handler of handlers.get(event) ?? []) handler(payload);
    },
  };
}

/** Take the app away again. */
export function removeDesktop(): void {
  delete window.crewletDesktop;
}

/** A file the app holds for a plan step's page, routed here with its text, as `file.received` routes one. */
export function routeFile(
  over: Partial<HandedFile> & Pick<HandedFile, "kind" | "field">,
  text: string,
) {
  const file: HandedFile = {
    fileId: "f-1",
    scopeId: "6f1c2a3e-1d2b-4c5d-8e9f-0a1b2c3d4e5f",
    name: "AuthKey_TESTKEY001.p8",
    conversation: "c1",
    plan: "p1",
    step: "hand-in",
    where: { at: "app", until: Date.now() + FILE_HOLD_MS },
    ...over,
  };
  handFile(file, text);
  return file;
}
