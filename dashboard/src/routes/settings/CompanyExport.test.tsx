/**
 * Settings › Export. The invariants: an administrator starts an export from
 * the page; the link of a ready export is drawn only where the engine answered
 * it (to its asker, where no mail hook runs), and otherwise the page says the
 * link was mailed; an export's failure is said in words.
 */

import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { LayerHost, ToastProvider } from "@crewlethq/ui";
import { FrameReadings } from "~/app/Shell.tsx";
import { Router } from "~/app/router.tsx";
import { ClientContext } from "~/lib/store-hooks.ts";
import { LiveSocket, Store } from "~/protocol/index.ts";
import { afterMicrotasks } from "~/test/settle.ts";
import { ADMIN_VIEWER } from "~/test/viewer.ts";
import type { ExportsAnswer } from "~/lib/companyExport.ts";
import { CompanyExport } from "./CompanyExport.tsx";

const get = vi.hoisted(() => vi.fn());
const request = vi.hoisted(() => vi.fn());
vi.mock("~/protocol/rest.ts", async (original) => {
  const real = await original<typeof import("~/protocol/rest.ts")>();
  return { ...real, rest: { ...real.rest, get, request } };
});

const READY = {
  id: "0192f4c8-0000-7000-8000-000000000001",
  state: "ready" as const,
  requested_at: "2030-01-07T09:00:00Z",
  ended_at: "2030-01-07T09:10:00Z",
  expires_at: "2030-01-14T09:10:00Z",
  size_bytes: 2048,
};

function mount(answer: ExportsAnswer) {
  get.mockResolvedValue(answer);
  const store = new Store();
  store.setConnected(true);
  const socket = new LiveSocket(store);
  (socket as unknown as { query: (what: string) => Promise<unknown> }).query = (what) =>
    what === "viewer" ? Promise.resolve(ADMIN_VIEWER) : new Promise(() => {});
  return render(
    <ClientContext.Provider value={{ store, socket }}>
      <ToastProvider>
        <LayerHost>
          <FrameReadings>
            <Router>
              <CompanyExport />
            </Router>
          </FrameReadings>
        </LayerHost>
      </ToastProvider>
    </ClientContext.Provider>,
  );
}

beforeEach(() => {
  vi.clearAllMocks();
  request.mockResolvedValue({ status: 202, body: {} });
});

afterEach(() => {
  cleanup();
  location.hash = "";
});

test("an administrator starts an export from the page", async () => {
  mount({ exports: [], mailed: true });
  await afterMicrotasks();
  fireEvent.click(await screen.findByRole("button", { name: "Export the company" }));
  await afterMicrotasks();
  expect(request).toHaveBeenCalledWith("POST", "/exports", { body: {} });
  expect(get.mock.calls.length).toBeGreaterThan(1);
});

test("the asker's ready export links to its download page where no mail hook runs", async () => {
  mount({
    exports: [{ ...READY, yours: true, link: "https://acme.example.com/dashboard#/export/x.y" }],
    mailed: false,
  });
  const link = await screen.findByRole("link", { name: "Open the download page" });
  expect(link.getAttribute("href")).toBe("https://acme.example.com/dashboard#/export/x.y");
  expect(screen.getByText(/keep it to yourself/)).toBeTruthy();
});

test("a mailed export draws no link and says where it went", async () => {
  mount({ exports: [{ ...READY, yours: true }], mailed: true });
  await screen.findByText("Mailed to you");
  expect(screen.queryByRole("link", { name: "Open the download page" })).toBeNull();
});

test("another administrator's export and a failure are said in words", async () => {
  mount({
    exports: [
      { ...READY, yours: false },
      { ...READY, id: "e-2", state: "failed", failure: "no_room", yours: true },
    ],
    mailed: false,
  });
  await screen.findByText("Another administrator’s");
  expect(screen.getByText("Failed: the file store has no room for it")).toBeTruthy();
  expect(screen.queryByRole("link")).toBeNull();
});
