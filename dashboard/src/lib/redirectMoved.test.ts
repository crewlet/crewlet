// @vitest-environment node

/**
 * Where each OAuth client a moved address left behind is signed in again, and
 * the client a page asks about read off the engine's redirect notice.
 */

import { expect, test } from "vitest";
import type { AdvisorNotice, AdvisorRegisteredClient } from "~/protocol/advisor.ts";
import { hostOf, signInPlace, staleClientOf } from "./redirectMoved.ts";

const google: AdvisorRegisteredClient = {
  vendor: "google",
  id: "123456789012-abcdefghij.apps.googleusercontent.com",
  label: "123456789012-abcdefgh…",
  uses: [{ name: "google_play", title: "Google Play" }],
  redirect: "https://old-tunnel.example.com/webhooks/mcp-oauth",
  at: "2026-01-01T09:00:00Z",
};
const server: AdvisorRegisteredClient = {
  vendor: "mcp",
  id: "search-client",
  label: "search",
  uses: [{ name: "search", title: "search" }],
  redirect: "https://old-tunnel.example.com/webhooks/mcp-oauth",
  at: "2026-01-01T09:00:00Z",
};
const app: AdvisorRegisteredClient = {
  vendor: "module",
  id: "acme-app",
  label: "Acme Club",
  uses: [
    { name: "acme_club", title: "Acme Club" },
    { name: "acme_shop", title: "Acme Shop" },
  ],
  redirect: "https://old-tunnel.example.com/webhooks/mcp-oauth",
  at: "2026-01-01T09:00:00Z",
};
const notices: AdvisorNotice[] = [
  { class: "engine.alarm", subject: { kind: "alarm", name: "volume_low" } },
  {
    class: "oauth_redirect_moved",
    subject: { kind: "company" },
    redirect: {
      uri: "https://crewlet.example.com/webhooks/mcp-oauth",
      clients: [google, server, app],
    },
  },
];

test("a client is signed in again where a person signs in: Google's page, a server's or a module's", () => {
  expect(signInPlace(google)).toEqual({
    path: ["company", "integrations", "google"],
    query: { tab: "settings", product: "google_play" },
    label: "Open Google sign-in",
  });
  expect(signInPlace(server)).toEqual({
    path: ["settings", "mcp-tools", "servers", "search"],
    query: { tab: "connection" },
    label: "Open search",
  });
  expect(signInPlace(app)).toEqual({
    path: ["company", "integrations", "acme_club"],
    query: {},
    label: "Open Acme Club",
  });
});

test("a page finds its client by any connection sharing it, and nothing while none is stale", () => {
  expect(staleClientOf(notices, ["google_play"])).toBe(google);
  expect(staleClientOf(notices, ["google_cloud", "google_play"])).toBe(google);
  expect(staleClientOf(notices, ["acme_club"])).toBe(app);
  expect(staleClientOf(notices, ["acme_shop"])).toBe(app);
  expect(staleClientOf(notices, ["google_cloud"])).toBeUndefined();
  expect(staleClientOf(notices, ["search"])).toBeUndefined();
  expect(staleClientOf(notices.slice(0, 1), ["google_play"])).toBeUndefined();
  expect(staleClientOf(undefined, ["google_play"])).toBeUndefined();
});

test("an address is said by its host", () => {
  expect(hostOf("https://old-tunnel.example.com/webhooks/mcp-oauth")).toBe(
    "old-tunnel.example.com",
  );
  expect(hostOf("not an address")).toBe("not an address");
});
