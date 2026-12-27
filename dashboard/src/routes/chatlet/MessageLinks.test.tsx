/**
 * A screenful of link previews asks one wave of the socket's queries at a
 * time.
 *
 * A transcript asks one `chat_unfurls` per message that carries links, and a
 * room's Shared list one per link. Unbounded, a screenful of them filled the
 * socket past what it runs at once and held the room's own re-reads behind
 * every one, so the previews take at most `MAX_IN_FLIGHT_QUERIES` reads in
 * flight, and each answer lets the next one ask.
 */

import { act, cleanup, render, waitFor } from "@testing-library/react";
import { afterEach, expect, test, vi } from "vitest";

import type { LinkHost } from "~/contract/integrations.ts";
import { MAX_IN_FLIGHT_QUERIES } from "~/contract/wire.ts";
import { SERVED } from "~/test/chatAccess.ts";
import { settled } from "~/test/settle.ts";

import { mountInFrame } from "./frameKit.tsx";
import { MessageUnfurls, unfurlSource } from "./MessageLinks.tsx";

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  location.hash = "#/";
});

test("a screenful of previews asks one wave at a time, and the next as each answers", async () => {
  const pending: (() => void)[] = [];
  const messages = MAX_IN_FLIGHT_QUERIES + 3;
  const { socket } = mountInFrame(
    <>
      {Array.from({ length: messages }, (_, n) => (
        <MessageUnfurls key={n} links={[`https://example.com/${n}`]} />
      ))}
    </>,
    {
      answer: (what) => {
        if (what === "chat_channels") {
          return Promise.resolve({
            ...SERVED,
            read_state: true,
            waiting: [],
            waiting_capped: false,
            channels: [],
          });
        }
        if (what === "chat_unfurls") {
          return new Promise((resolve) => pending.push(() => resolve({ ...SERVED, unfurls: [] })));
        }
        return Promise.reject(new Error(`unasked: ${what}`));
      },
    },
  );
  const asked = () => socket.query.mock.calls.filter(([what]) => what === "chat_unfurls").length;
  await waitFor(() => expect(asked()).toBe(MAX_IN_FLIGHT_QUERIES));
  await settled(asked);
  expect(asked()).toBe(MAX_IN_FLIGHT_QUERIES);

  await act(async () => pending.shift()!());
  await waitFor(() => expect(asked()).toBe(MAX_IN_FLIGHT_QUERIES + 1));

  await act(async () => {
    while (pending.length > 0) pending.shift()!();
  });
  await waitFor(() => expect(asked()).toBe(messages));
});

// AN ARTIFACT'S PREVIEW CARRIES ITS KIND'S GLYPH (the engine sends the kind as
// `meta`); every one was drawn with a design's palette.
test("an artifact's preview is marked with its own kind's glyph", () => {
  const source = (meta: string) => unfurlSource({ kind: "artifact", meta, href: "" }, []);
  const glyph = (meta: string) => render(<>{source(meta).mark}</>).container.innerHTML;
  expect(glyph("slides")).not.toBe(glyph("design"));
  expect(glyph("doc")).toBe(render(<>{source("doc").mark}</>).container.innerHTML);
  expect(glyph("doc")).not.toBe(glyph("sheet"));
  expect(source("doc").name).toBe("Artifacts");
});

// A PULL REQUEST'S PREVIEW IS OF THE CODE HOST ITS ADDRESS IS ON: every one was
// drawn as GitHub's.
test("a pull request's preview carries the name and mark of its own code host", () => {
  const hosts: LinkHost[] = [
    { kind: "github", url: "https://github.example.com", owners: ["acme"] },
    {
      kind: "module",
      url: "https://forge.example.com",
      owners: ["acme"],
      app: {
        title: "Acme Forge",
        logo: "<svg/>",
        forms: [
          {
            address: "https://forge.example.com/{owner}/{name}/changes/{number}",
            shown: "{repository}!{number}",
          },
        ],
      },
    },
  ];
  const drawn = (href: string, of = hosts) => {
    const { name, mark } = unfurlSource({ kind: "pull_request", href }, of);
    const { container } = render(<>{mark}</>);
    const vendor = container.querySelector("[data-vendor]")?.getAttribute("data-vendor");
    return [name, vendor ?? (container.querySelector("img") ? "logo" : "glyph")];
  };
  expect(drawn("https://github.example.com/acme/web/pull/7")).toEqual(["GitHub", "github"]);
  expect(drawn("https://forge.example.com/acme/web/changes/7")).toEqual(["Acme Forge", "logo"]);
  // BEFORE THE FRAME HAS READ THE COMPANY'S HOSTS, nobody's.
  expect(drawn("https://forge.example.com/acme/web/changes/7", [])).toEqual([
    "Pull request",
    "glyph",
  ]);
});
