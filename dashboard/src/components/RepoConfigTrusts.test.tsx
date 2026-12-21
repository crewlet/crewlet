/**
 * The trusted repository configs: one seat's asked by its agent id, every
 * seat's naming each seat, a seat's words drawn as text, and a revoke asked
 * first, sent at the version read, and never drawn before the engine has it.
 */

import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { LayerHost, ToastProvider } from "@crewlethq/ui";
import type { ReactNode } from "react";

import { RepoConfigTrusts } from "./RepoConfigTrusts.tsx";
import { Router } from "~/app/router.tsx";
import type { RepoConfigTrust } from "~/contract/repoConfig.ts";
import { useOrg } from "~/lib/store-hooks.ts";
import { engineJson } from "~/test/engineAnswer.ts";
import { withDerived } from "~/test/org.ts";

vi.mock("~/lib/store-hooks.ts", async (original) => ({
  ...(await original<typeof import("~/lib/store-hooks.ts")>()),
  useOrg: vi.fn(),
}));

const SEAT = "0192f00e-0000-7000-8000-0000000000c7";

const WEB: RepoConfigTrust = {
  id: `${SEAT}.${"1".repeat(32)}`,
  handle: "cto",
  version: 3,
  seat: SEAT,
  repo_key: "git:github.com/acme/web",
  harness: "antigravity-cli",
  digest: "3f2a9c1b7d04".padEnd(64, "e"),
  repo: "github.com/acme/web",
  commit: "abcdef1".padEnd(40, "0"),
  branch: "main",
  roots: [{ path: ".agents", files: 3, bytes: 2048 }],
  reason: "Read the hooks: [lint](https://example.com) runs on save.",
  by: "cto",
  at: "2026-12-01T09:00:00Z",
};

interface Sent {
  method: string;
  path: string;
  query: string;
  ifMatch: string | null;
}

let sent: Sent[];
let trusts: RepoConfigTrust[];
let revoke: () => Promise<Response>;

beforeEach(() => {
  sent = [];
  trusts = [WEB];
  revoke = async () => engineJson({ revoked: WEB }, 200);
  vi.mocked(useOrg).mockReturnValue(
    withDerived({
      name: "Nimbus",
      roles: [{ name: "CTO", handle: "cto", kind: "agent" }],
    }) as never,
  );
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: string, init: RequestInit = {}) => {
      const url = new URL(input);
      const method = init.method ?? "GET";
      sent.push({
        method,
        path: url.pathname,
        query: url.search,
        ifMatch: new Headers(init.headers).get("If-Match"),
      });
      if (method === "DELETE") return revoke();
      return engineJson({ trusts }, 200);
    }),
  );
});

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

const mount = (node: ReactNode) =>
  render(
    <Router>
      <LayerHost>
        <ToastProvider>{node}</ToastProvider>
      </LayerHost>
    </Router>,
  );

const reads = () => sent.filter((s) => s.method === "GET").length;

// ONE SEAT'S LIST ASKS BY ITS AGENT ID, the only spelling `?seat=` takes, and
// names no seat on its rows; the company's asks for every seat and names each,
// linked to the seat's own section. A seat's reason is ITS words, drawn as
// text: a link written in it is no link. Mutation: ask by the handle, or draw
// the reason as Markdown, and this is red.
test("a seat's list asks by its agent id and the company's names each seat", async () => {
  mount(<RepoConfigTrusts seat={SEAT} />);
  await screen.findByText("github.com/acme/web");
  expect(sent[0]).toMatchObject({
    path: "/setup/access/repo-config-trusts",
    query: `?seat=${SEAT}`,
  });
  expect(screen.queryByRole("link", { name: "CTO" })).toBeNull();
  expect(screen.getByText(/Read the hooks: \[lint\]\(https:\/\/example\.com\)/)).toBeTruthy();
  expect(screen.queryByRole("link", { name: "lint" })).toBeNull();
  expect(screen.getByText("main at abcdef1")).toBeTruthy();
  expect(screen.getByText(".agents: 3 files, 2.0 KiB")).toBeTruthy();
  cleanup();

  sent = [];
  mount(<RepoConfigTrusts seat={null} />);
  const seat = await screen.findByRole("link", { name: "CTO" });
  expect(sent[0]).toMatchObject({ path: "/setup/access/repo-config-trusts", query: "" });
  expect(seat.getAttribute("href")).toBe("#/company/org/seats/cto?tab=repo-configs");
});

// A REVOKE IS ASKED FIRST AND SENT AT THE VERSION READ, AND NOTHING MOVES
// UNTIL THE ENGINE HAS IT: the dialog says a running run keeps what it loaded,
// Cancel sends nothing, and the row stays listed while the revoke is out; the
// answer reads the list again. Mutation: send no If-Match, drop the row
// before the answer, or skip the re-read, and this is red.
test("a revoke is asked first, sent at the version read, and drawn only once answered", async () => {
  mount(<RepoConfigTrusts seat={SEAT} />);
  fireEvent.click(await screen.findByRole("button", { name: /Revoke CTO's trust in/ }));
  let dialog = await screen.findByRole("dialog", { name: /Revoke CTO's trust/ });
  expect(dialog.textContent).toContain("A run going now keeps what its harness loaded");
  expect(dialog.textContent).toContain("3f2a9c1b7d04");
  fireEvent.click(within(dialog).getByRole("button", { name: "Cancel" }));
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  expect(sent.some((s) => s.method === "DELETE")).toBe(false);

  let answer: (r: Response) => void = () => {};
  revoke = () => new Promise<Response>((resolve) => (answer = resolve));
  fireEvent.click(screen.getByRole("button", { name: /Revoke CTO's trust in/ }));
  dialog = await screen.findByRole("dialog");
  fireEvent.click(within(dialog).getByRole("button", { name: "Revoke" }));
  await waitFor(() => expect(sent.some((s) => s.method === "DELETE")).toBe(true));
  expect(sent.find((s) => s.method === "DELETE")).toMatchObject({
    path: `/setup/access/repo-config-trusts/${WEB.id}`,
    ifMatch: '"3"',
  });
  expect(screen.getByText("github.com/acme/web")).toBeTruthy();
  const before = reads();
  trusts = [];
  answer(engineJson({ revoked: WEB }, 200));
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  await waitFor(() => expect(reads()).toBeGreaterThan(before));
  await screen.findByText("No repository config is trusted");
});

// A TRUST TRUSTED AGAIN SINCE IT WAS READ IS NOT REVOKED UNSEEN: the engine's
// `412 version_moved` stays in the dialog in its words, the list is read
// again, and the dialog offers only a way out, since the same press would be
// refused the same. A refusal about the request (a store that did not answer)
// keeps the revoke on offer. Mutation: treat every refusal alike, and this is
// red.
test("a revoke refused as moved says why, reads again and offers only a way out", async () => {
  revoke = async () =>
    engineJson(
      { error: "version_moved", detail: "The trust is at version 4, not the 3 If-Match names." },
      412,
    );
  mount(<RepoConfigTrusts seat={SEAT} />);
  fireEvent.click(await screen.findByRole("button", { name: /Revoke CTO's trust in/ }));
  let dialog = await screen.findByRole("dialog");
  const before = reads();
  fireEvent.click(within(dialog).getByRole("button", { name: "Revoke" }));
  await within(dialog).findByText(/The trust is at version 4/);
  await waitFor(() => expect(reads()).toBeGreaterThan(before));
  expect(within(dialog).queryByRole("button", { name: "Revoke" })).toBeNull();
  // THE FOOTER'S OWN CLOSE, the dialog's corner having one of the same name.
  const close = within(dialog)
    .getAllByRole("button", { name: "Close" })
    .find((b) => b.textContent === "Close");
  fireEvent.click(close!);
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());

  revoke = async () =>
    engineJson({ error: "unavailable", detail: "The coordination store did not answer." }, 503, {
      "Retry-After": "4",
    });
  fireEvent.click(screen.getByRole("button", { name: /Revoke CTO's trust in/ }));
  dialog = await screen.findByRole("dialog");
  fireEvent.click(within(dialog).getByRole("button", { name: "Revoke" }));
  await within(dialog).findByText(/The coordination store did not answer/);
  expect(within(dialog).getByRole("button", { name: "Revoke" })).toBeTruthy();
});
