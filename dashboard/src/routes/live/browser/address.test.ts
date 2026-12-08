/**
 * A tab's address as a seat's browser panel shows it: the host first, as the
 * parser reads it, and every other scheme named in words.
 */

import { expect, test } from "vitest";

import { SHORTENED, displayAddress } from "./address.ts";

// THE HOST IS THE PARSER'S, never the text the page sent: a name and password
// are never shown, an internationalised host is shown in ASCII so a lookalike
// reads as the different name it is, and the port is shown only where it is
// not the scheme's own. What follows the host is what the parser serialised.
//
// Mutation: show the address as `href`, and the userinfo and the Unicode host
// are shown as the page wrote them.
test("a web address is shown host first, as the parser reads it", () => {
  expect(displayAddress("https://example.com/docs/a?q=1#top", false)).toEqual({
    kind: "web",
    host: "example.com",
    rest: "/docs/a?q=1#top",
    cut: false,
  });
  expect(displayAddress("https://user:pass@example.com/", false)).toEqual({
    kind: "web",
    host: "example.com",
    rest: "/",
    cut: false,
  });
  expect(displayAddress("https://bücher.example/", false)).toEqual({
    kind: "web",
    host: "xn--bcher-kva.example",
    rest: "/",
    cut: false,
  });
  expect(displayAddress("http://example.com:8080/x", false)).toEqual({
    kind: "web",
    host: "example.com",
    rest: ":8080/x",
    cut: false,
  });
  expect(displayAddress("https://example.com:443/x", false)).toEqual({
    kind: "web",
    host: "example.com",
    rest: "/x",
    cut: false,
  });
});

// EVERY OTHER SCHEME IS NAMED IN WORDS: what follows it is the page's to
// choose, and can be made to read as anything, a familiar address included.
test("an address that is not a web page's is named by what it is", () => {
  const words = (url: string) => {
    const shown = displayAddress(url, false);
    return shown.kind === "words" ? shown.words : `web ${shown.host}`;
  };
  expect(words("data:text/html,<h1>https://example.com</h1>")).toBe(
    "an address that is its own content",
  );
  expect(words("file:///home/agent/report.html")).toBe("a file in the box");
  expect(words("blob:https://example.com/7c1d")).toBe("a page the browser made");
  expect(words("chrome-error://chromewebdata/")).toBe("a page of the browser's own");
  expect(words("chrome://version")).toBe("a page of the browser's own");
  expect(words("javascript:alert(1)")).toBe("javascript:");
  expect(words("about:blank")).toBe("about:blank");
  expect(words("")).toBe("an address the dashboard cannot read");
  expect(words("not an address")).toBe("an address the dashboard cannot read");
});

// AN ADDRESS THE BOX SHORTENED TO ITS ORIGIN is its host alone, said to be
// shortened, never drawn as the page's own root.
test("a cut address is its host alone", () => {
  expect(displayAddress("https://example.com", true)).toEqual({
    kind: "web",
    host: "example.com",
    rest: "",
    cut: true,
  });
  expect(SHORTENED).toBe("address shortened by the box");
});
