/**
 * A NEW ENCRYPTION KEY THAT WAITS, LAID OUT: whom it waits for is a sentence with names in it as long as
 * somebody gave them, which stand in full in its note, and the key's tile keeps its button in reach, at
 * the width of a page and on a phone.
 */
import { fireEvent, screen } from "@testing-library/react";
import { flushSync } from "react-dom";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { page } from "vitest/browser";
import { ellipsed, InertWebSocket, LayoutClient, overflowing } from "~/test/layout.tsx";
import { laidOut } from "~/test/laidOut.ts";
import { eventually } from "~/test/settle.ts";
import { Secrets } from "./Secrets.tsx";

const secret = (name: string) => ({
  name,
  key_id: "0a0a0a0a0a0a",
  updated_at: "2026-12-23T15:00:00Z",
  updated_by: "dana.founder",
  source: "api",
  write_only: false,
});

const ANSWERS: Record<string, unknown> = {
  "/secrets": {
    secrets: [secret("GITHUB_TOKEN"), secret("SLACK_BOT_TOKEN")],
    renewal: {
      in_use_since: "2026-10-02T09:00:00Z",
      due_at: "2026-12-31T09:00:00Z",
      next: {
        waits_for: [
          { node: "core-1", needs: [] },
          {
            node: "platform-engineering-eu-central-1-production-data-3",
            needs: ["platform-engineering-production-after-the-audit-of-2026", "k2"],
          },
        ],
      },
    },
  },
  "/config/references": { references: [] },
};

let root: Root | null = null;
let host: HTMLElement | null = null;

beforeEach(() => {
  vi.stubGlobal("WebSocket", InertWebSocket);
  vi.stubGlobal("fetch", (input: RequestInfo | URL) => {
    const { pathname } = new URL(String(input), location.origin);
    return Promise.resolve(
      new Response(JSON.stringify(ANSWERS[pathname] ?? {}), {
        headers: { "Content-Type": "application/json" },
      }),
    );
  });
  location.hash = "#/settings/secrets";
});

afterEach(() => {
  flushSync(() => root?.unmount());
  host?.remove();
  root = null;
  host = null;
  vi.unstubAllGlobals();
  location.hash = "";
});

async function mount(width: number) {
  await page.viewport(width, 900);
  host = document.createElement("div");
  host.className = "app";
  host.innerHTML = `<main class="crewlet-app-shell__main" style="display:block;block-size:900px"><div class="crewlet-app-shell__content"></div></main>`;
  document.body.append(host);
  root = createRoot(host.querySelector(".crewlet-app-shell__content")!);
  flushSync(() =>
    root!.render(
      <LayoutClient answers={{}} org={{ name: "Acme", roles: [] }}>
        <Secrets />
      </LayoutClient>,
    ),
  );
  await eventually(() =>
    expect(host!.textContent).toContain("A new encryption key waits for 2 nodes"),
  );
  await document.fonts.ready;
  await laidOut();
}

// Mutation: keep a node's name, or the dialog's caption, on one line.
test.each([1158, 390])("a key that waits is told in full at %ipx", async (width) => {
  await mount(width);
  const parts = [...host!.querySelectorAll<HTMLElement>('[role="status"], .crewlet-statcard')];
  expect(parts.length).toBeGreaterThanOrEqual(4);
  expect(parts.flatMap(overflowing)).toEqual([]);
  expect([...host!.querySelectorAll('[role="status"] *')].filter(ellipsed)).toEqual([]);
  const renew = screen.getByRole("button", { name: "Renew" });
  renew.scrollIntoView({ block: "center" });
  const { left, right, top, height } = renew.getBoundingClientRect();
  for (const x of [left + 3, right - 3]) {
    expect(renew.contains(document.elementFromPoint(x, top + height / 2))).toBe(true);
  }
  fireEvent.click(renew);
  const dialog = await screen.findByRole("dialog", { name: "Renew the encryption key?" });
  await laidOut();
  // By its width: the focus starts on the link, which brings the end of a line that is too long into view.
  const body = dialog.querySelector(".crewlet-modal__body")!;
  expect(body.scrollWidth).toBeLessThanOrEqual(body.clientWidth);
});
