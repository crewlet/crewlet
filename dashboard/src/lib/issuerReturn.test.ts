/**
 * The page a person was going to survives the trip to the company's single
 * sign-on and back, once, and only as a page of this dashboard.
 */

import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { away, leaveForIssuer, returnFromIssuer, takeIssuerNext } from "./issuerReturn.ts";

const TASK = "#/worklet/ENG-42?tab=history";
const ISSUER = "https://sso.example.com/authorize?state=s";

let went: string[] = [];

beforeEach(() => {
  went = [];
  vi.spyOn(away, "go").mockImplementation((url) => void went.push(url));
});

afterEach(() => {
  vi.restoreAllMocks();
  sessionStorage.clear();
  location.hash = "#/";
});

/** The tab left for the issuer on its way to `next`, and lands on `landing`. */
function backAt(landing: string, next: string | null): string {
  leaveForIssuer(ISSUER, next);
  expect(went).toEqual([ISSUER]);
  history.replaceState(null, "", landing);
  returnFromIssuer();
  return location.hash;
}

// Mutation: land on the front page whatever was kept.
test("a finished sign-in goes on to the page the person had opened", () => {
  expect(backAt("#/", TASK)).toBe(TASK);
});

// Mutation: leave the sign-in's address as it landed, and the next try ends on
// the front page.
test("a sign-in that didn't finish keeps the page for the next try, and its reason", () => {
  const hash = backAt("#/login?issuer_error=issuer_cancelled", TASK);
  const query = new URLSearchParams(hash.slice(hash.indexOf("?")));
  expect(query.get("next")).toBe(TASK);
  expect(query.get("issuer_error")).toBe("issuer_cancelled");
});

// AN OUTSIDER CHOOSES `next`, by a link to the sign-in. Mutation: follow
// what was kept unread.
test.each([
  "https://evil.example/",
  "//evil.example",
  "#//evil.example",
  "javascript:alert(1)",
  "#/login?next=x",
])("%s is no page to go on to", (next) => {
  expect(backAt("#/", next)).toBe("#/");
  sessionStorage.setItem("crewlet_issuer_next", next);
  returnFromIssuer();
  expect(location.hash).toBe("#/");
});

// Mutation: keep the page after it was taken, and a later visit to the front page
// is sent to it.
test("it is taken once, by whatever page loads next", () => {
  backAt("#/inbox", TASK);
  expect(location.hash).toBe("#/inbox");
  expect(takeIssuerNext()).toBeNull();
  history.replaceState(null, "", "#/");
  returnFromIssuer();
  expect(location.hash).toBe("#/");
});

test("a load nobody left from changes nothing", () => {
  history.replaceState(null, "", "#/login?issuer_error=issuer_cancelled");
  returnFromIssuer();
  expect(location.hash).toBe("#/login?issuer_error=issuer_cancelled");
});
