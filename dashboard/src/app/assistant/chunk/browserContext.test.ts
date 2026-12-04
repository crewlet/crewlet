/**
 * What a question from the desktop app carries of its browser (ADR-0187): the
 * site in front, and the page itself only while the person keeps it added.
 */

import { afterEach, expect, test, vi } from "vitest";
import {
  ASSISTANT_BROWSER_PAGE_URL_MAX_BYTES,
  ASSISTANT_BROWSER_SELECTION_MAX_BYTES,
  ASSISTANT_PAGE_VALUE_MAX_BYTES,
} from "~/contract/assistant.ts";
import { bytesOf } from "~/lib/clip.ts";
import type { BrowserSnapshot } from "~/lib/desktop/bridge.ts";
import { noteFront, resetFrontForTest } from "~/lib/desktop/front.ts";
import { browserContextNow } from "./browserContext.ts";

const site = "docs.example.com";

/** The app shows `url` in front, in tab `front`, with Ask Crewlet working there where `scopeId` is set. */
function inFront(url: string | null, title = "Shown", scopeId: string | null = null): void {
  noteFront({ open: true, url, title, scopeId, tabId: url === null ? null : front });
}

const front = "tab-front";

/** A read of the page in front that answers `snap`. */
function reading(snap: Partial<BrowserSnapshot>) {
  return vi.fn(
    async () =>
      ({
        snapshotId: "s",
        title: "",
        viewport: { width: 1, height: 1 },
        ...snap,
      }) as BrowserSnapshot,
  );
}

afterEach(() => resetFrontForTest());

// THE SITE ALONE BY DEFAULT: a question names the host in front and whether
// Ask Crewlet works there, and reads nothing of the page. A browser the app
// does not show, or a page on a site the engine may not read, is not named.
// Mutation: send the page without the chip, or name a site the app withheld,
// and this fails.
test("a question names the site in front and nothing of its page until the person adds it", async () => {
  const read = reading({ url: `https://${site}/a`, selection: "picked" });
  expect(await browserContextNow(null, { read })).toBeNull();
  inFront(`https://${site}/a?q=secret#part`);
  expect(await browserContextNow(null, { read })).toEqual({ open: true, site });
  inFront(null);
  expect(await browserContextNow(site, { read })).toEqual({ open: true });
  noteFront({ open: false, url: null, title: null, scopeId: null });
  expect(await browserContextNow(site, { read })).toEqual({ open: false });
  inFront(`https://${site}/a`, "Shown", "scope-1");
  expect(await browserContextNow(null, { read })).toEqual({ open: true, site, working: true });
  expect(read).not.toHaveBeenCalled();
});

// THE PAGE ADDED GOES BARE, from one read on the site added: its address
// without query, fragment or credentials, its title and its selection.
// Mutation: send the address as read, or the shown title beside the read's
// address, and this fails.
test("the page the person added goes with its bare address, title and selection from one read", async () => {
  inFront(`https://${site}/before`);
  const read = reading({
    url: `https://user:pw@${site}/now?token=abc#frag`,
    title: "Read",
    selection: "picked",
  });
  const context = await browserContextNow(site, { read });
  expect(context).toEqual({
    open: true,
    site,
    page: { url: `https://${site}/now`, title: "Read", selection: "picked" },
  });
  expect(read).toHaveBeenCalledTimes(1);
  for (const kept of ["token", "frag", "pw"]) expect(JSON.stringify(context)).not.toContain(kept);
});

// THE TAB THE APP SHOWED, BY ITS ID: a read of whatever is in front now could
// make the app ask the person about another page, so the read names the tab
// in front as last shown, which the app refuses without a question once it
// has gone; an app that names no tab is not read at all. Mutation: read with
// no id, and this fails.
test("the page added is read in the tab the app showed in front, by its id, and only then", async () => {
  inFront(`https://${site}/a`);
  const read = reading({ url: `https://${site}/a`, selection: "picked" });
  await browserContextNow(site, { read });
  expect(read).toHaveBeenCalledWith(front);
  noteFront({ open: true, url: `https://${site}/a`, title: "Shown", scopeId: null });
  read.mockClear();
  expect(await browserContextNow(site, { read })).toEqual({
    open: true,
    site,
    page: { url: `https://${site}/a`, title: "Shown" },
  });
  expect(read).not.toHaveBeenCalled();
});

// THE PAGE GOES ONLY FROM THE SITE ADDED: once another site is in front the
// question carries that site alone, and reads nothing. Mutation: send the page
// in front whatever site was added, and this fails.
test("a page added on another site than the one in front goes as the site alone", async () => {
  inFront("https://other.example.com/x");
  const read = reading({ url: "https://other.example.com/x", selection: "picked" });
  expect(await browserContextNow(site, { read })).toEqual({
    open: true,
    site: "other.example.com",
  });
  expect(read).not.toHaveBeenCalled();
});

// ONE PAGE: a read that answered from another site, too late or not at all
// sends the page as the app showed it, with no selection. Mutation: take a
// read from another site, and that site's address and selection go out.
test("a read from another site, a late read or a failed one sends the page shown, without a selection", async () => {
  const shown = { url: `https://${site}/shown`, title: "Shown" };
  inFront(`${shown.url}?q=1`);
  for (const read of [
    reading({ url: "https://moved.example.com/x", title: "Moved", selection: "picked" }),
    vi.fn(() => new Promise<BrowserSnapshot>(() => {})),
    vi.fn(async (): Promise<BrowserSnapshot> => {
      throw new Error("unavailable");
    }),
  ]) {
    expect(await browserContextNow(site, { read, wait: 5 })).toEqual({
      open: true,
      site,
      page: shown,
    });
  }
});

// WHILE ASK CREWLET WORKS THERE the page is its run's: the question reads
// nothing of it and sends no selection. Mutation: read it anyway, and this fails.
test("a page added while Ask Crewlet works in it goes as shown, unread", async () => {
  inFront(`https://${site}/form`, "Form", "scope-1");
  const read = reading({ url: `https://${site}/form`, selection: "picked" });
  expect(await browserContextNow(site, { read })).toEqual({
    open: true,
    site,
    working: true,
    page: { url: `https://${site}/form`, title: "Form" },
  });
  expect(read).not.toHaveBeenCalled();
});

// EACH VALUE WITHIN THE ENGINE'S BOUND: a long title or selection is cut, never
// a reason to refuse the question, and an address past its bound sends the
// site alone. Mutation: send a value uncut, and the engine refuses the question.
test("a long title or selection is cut, and an address past its bound sends the site alone", async () => {
  inFront(`https://${site}/a`);
  const long = await browserContextNow(site, {
    read: reading({
      url: `https://${site}/a`,
      title: "é".repeat(ASSISTANT_PAGE_VALUE_MAX_BYTES),
      selection: "s".repeat(ASSISTANT_BROWSER_SELECTION_MAX_BYTES + 1),
    }),
  });
  expect(bytesOf(long?.page?.title ?? "")).toBeLessThanOrEqual(ASSISTANT_PAGE_VALUE_MAX_BYTES);
  expect(bytesOf(long?.page?.selection ?? "")).toBeLessThanOrEqual(
    ASSISTANT_BROWSER_SELECTION_MAX_BYTES,
  );
  expect(long?.page?.selection?.length).toBeGreaterThan(0);
  const path = "p".repeat(ASSISTANT_BROWSER_PAGE_URL_MAX_BYTES);
  expect(
    await browserContextNow(site, { read: reading({ url: `https://${site}/${path}` }) }),
  ).toEqual({ open: true, site });
});
