/**
 * THE SIGN-IN FORM STANDS WHERE IT STOOD, whether the company has single
 * sign-on or not: what it adds is below the form, and a company without it is
 * drawn the page it always was. Mutation: draw the button above the form, or
 * its rule for a company that has none.
 */
import { afterEach, expect, test, vi } from "vitest";
import { page } from "vitest/browser";
import { flushSync } from "react-dom";
import { createRoot, type Root } from "react-dom/client";
import { Router } from "~/app/router.tsx";
import { ClientContext } from "~/lib/store-hooks.ts";
import { LiveSocket, Store, sessionRestored } from "~/protocol/index.ts";
import { engineJson } from "~/test/engineAnswer.ts";
import { overflowing } from "~/test/layout.tsx";
import { Invite } from "./Invite.tsx";
import { SignIn } from "./SignIn.tsx";

let root: Root | null = null;
let host: HTMLElement | null = null;

afterEach(() => {
  flushSync(() => root?.unmount());
  host?.remove();
  root = null;
  host = null;
  vi.unstubAllGlobals();
  sessionRestored();
  history.replaceState(null, "", "#/");
});

const ID = "0190b8f0-0000-7000-8000-00000000000a";

/** The screen at `hash`, with what `/auth/config` answers of the issuer: null for a read that failed. */
async function shown(hash: string, issuer: boolean | null): Promise<HTMLElement> {
  vi.stubGlobal("fetch", async (input: RequestInfo | URL) => {
    const path = new URL(String(input), "http://engine.test").pathname;
    if (path === "/health") return engineJson({ status: "ok", identity: "ready" }, 200);
    if (path === "/auth/config" && issuer !== null) {
      return engineJson(
        { min_password_length: 12, second_factor: "optional", issuer_sign_in: issuer },
        200,
      );
    }
    if (path === `/auth/invite/${ID}`) {
      return engineJson(
        {
          email: "jane@example.com",
          invited_by: "sam",
          login: "jane.doe",
          min_password_length: 12,
          seat: { handle: "jane", name: "Jane Doe" },
        },
        200,
      );
    }
    if (path === "/auth/session") return engineJson({ error: "invalid_token" }, 401);
    return engineJson({ error: "internal_error" }, 500);
  });
  history.replaceState(null, "", hash);
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  const store = new Store();
  const link = hash.split("/")[2]?.split("?")[0] ?? "";
  flushSync(() =>
    root!.render(
      <ClientContext.Provider value={{ store, socket: new LiveSocket(store) }}>
        <Router>{hash.startsWith("#/invite") ? <Invite link={link} /> : <SignIn />}</Router>
      </ClientContext.Provider>,
    ),
  );
  // BACK ON AN INVITATION there is no form, only why.
  if (hash.startsWith("#/invite") && hash.includes("issuer_error")) {
    await expect.element(page.getByRole("alert")).toBeVisible();
    return host;
  }
  await expect.element(page.getByLabelText("Password", { exact: true })).toBeVisible();
  if (issuer) {
    await expect.element(page.getByRole("button", { name: /single sign-on/ })).toBeVisible();
  }
  return host;
}

/** Where everything in the first form stands, by its tag and place. */
function form(of: HTMLElement): string[] {
  return [...of.querySelector("form")!.querySelectorAll("*")].map((el) => {
    const b = el.getBoundingClientRect();
    return `${el.tagName} ${b.left},${b.top} ${b.width}x${b.height}`;
  });
}

test.each([
  ["the sign-in", "#/login", 390],
  ["the sign-in", "#/login", 1280],
  ["an invitation", `#/invite/${ID}.s`, 390],
])("%s keeps its form in place (%s at %ipx)", async (_, hash, width) => {
  await page.viewport(width, 900);
  const stood: string[][] = [];
  for (const issuer of [null, false, true]) {
    const el = await shown(hash, issuer);
    await document.fonts.ready;
    stood.push(form(el));
    expect(el.querySelectorAll('[role="separator"]')).toHaveLength(issuer ? 1 : 0);
    expect(overflowing(el)).toEqual([]);
    flushSync(() => root!.unmount());
    el.remove();
  }
  expect(stood[0]!.length).toBeGreaterThan(5);
  expect(stood[1]).toEqual(stood[0]);
  expect(stood[2]).toEqual(stood[0]);
});

// NOTHING RUNS PAST A NARROW PHONE, the longest reason among them.
test.each([
  "#/login?issuer_error=issuer_second_factor_missing",
  "#/login?issuer_error=issuer_not_member",
  `#/invite/${ID}?issuer_error=issuer_cancelled`,
  `#/invite/${ID}?issuer_error=issuer_unfinished`,
])("%s fits a 320px screen", async (hash) => {
  await page.viewport(320, 700);
  expect(overflowing(await shown(hash, true))).toEqual([]);
});
