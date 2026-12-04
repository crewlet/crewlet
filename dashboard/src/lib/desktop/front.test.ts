/**
 * The tab in front as the app last showed it, and the names a question takes
 * of it: a host as a browser reads it, and a page's address alone.
 */

import { afterEach, expect, test, vi } from "vitest";
import {
  bareAddress,
  frontSite,
  frontTab,
  hostKey,
  noteFront,
  onFront,
  resetFrontForTest,
} from "./front.ts";

afterEach(() => resetFrontForTest());

// WORKING IS WHAT THE APP LAST SAID: an older app's read of the browser's
// state names no scope, so it keeps what the last event said rather than
// ending it. Mutation: read such a state as nobody working, and a question
// reads a page Ask Crewlet works in.
test("an older app's read of the browser's state keeps whether Ask Crewlet works there", () => {
  const heard = vi.fn();
  onFront(heard);
  noteFront({
    open: true,
    url: "https://example.com/",
    title: "E",
    scopeId: "scope-1",
    tabId: "t",
  });
  noteFront({ open: true, url: "https://example.com/b", title: "B" });
  expect(frontTab()).toEqual({
    open: true,
    url: "https://example.com/b",
    title: "B",
    tabId: null,
    working: true,
  });
  noteFront({ open: true, url: "https://example.com/b", title: "B", scopeId: null });
  expect(frontTab()?.working).toBe(false);
  expect(heard).toHaveBeenCalledTimes(3);
});

// A SITE IS NAMED ONLY FOR A WEB PAGE THE APP SHOWS: a closed browser, a page
// it withholds, anything but http or https, or a host past the engine's bound
// names none. Mutation: take the host of any address, and a file or extension
// page is named, or a long host costs the person their question.
test("the site in front is named only for a web page the app shows", () => {
  expect(frontSite()).toBeNull();
  noteFront({ open: true, url: "https://Docs.Example.com.:8443/a", title: "", scopeId: null });
  expect(frontSite()).toBe("docs.example.com");
  for (const url of ["file:///etc/hosts", "chrome-extension://abc/page.html", "about:blank"]) {
    noteFront({ open: true, url, title: "", scopeId: null });
    expect(frontSite(), url).toBeNull();
  }
  noteFront({ open: false, url: "https://example.com/", title: "", scopeId: null });
  expect(frontSite()).toBeNull();
  noteFront({ open: true, url: null, title: null, scopeId: null });
  expect(frontSite()).toBeNull();
  // PAST A DNS NAME'S BOUND the engine refuses a site, so none is named.
  const label = "a".repeat(63);
  const long = `${label}.${label}.${label}.${label}.example`;
  noteFront({ open: true, url: `https://${long}/`, title: "", scopeId: null });
  expect(frontSite()).toBeNull();
});

// A HOST IS ONE NAME: a bare host with a path, credentials or space is none,
// and so is an address that is not a web page. Mutation: accept either, and a
// crafted site names another host.
test("a host is read as a browser reads it, and anything else is none", () => {
  expect(hostKey("EXAMPLE.com.")).toBe("example.com");
  for (const raw of ["evil.com/@example.com", "a@example.com", "a b.com", "a\\b.com", ""]) {
    expect(hostKey(raw), raw).toBeNull();
  }
  expect(hostKey("https://example.com:443/a", true)).toBe("example.com");
  expect(hostKey("javascript:alert(1)", true)).toBeNull();
});

// A PAGE'S ADDRESS ALONE: the query, fragment and credentials carry what the
// person typed or a session's token. Mutation: keep any of them, and this fails.
test("a page's address goes without its query, fragment or credentials", () => {
  expect(bareAddress("https://u:p@example.com:8443/a/b?token=1#frag")).toBe(
    "https://example.com:8443/a/b",
  );
  expect(bareAddress("file:///etc/hosts")).toBeNull();
  expect(bareAddress("not an address")).toBeNull();
});
