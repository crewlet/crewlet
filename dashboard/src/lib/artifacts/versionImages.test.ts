/**
 * A version's pictures and a deck's faces, read from the version's own files:
 * each shown as it is read, and one the engine refused naming a wait read
 * again once the wait is out, the others shown meanwhile.
 */

import { act, cleanup, renderHook } from "@testing-library/react";
import { afterEach, beforeEach, expect, test, vi } from "vitest";

import type { ArtifactDeck } from "~/protocol/index.ts";
import { engineJson } from "~/test/engineAnswer.ts";
import { afterMicrotasks } from "~/test/settle.ts";
import { useDeckAssets } from "./deckAssets.ts";
import { useVersionImages } from "./versionImages.ts";

const { createObjectURL, revokeObjectURL } = URL;

beforeEach(() => {
  let n = 0;
  Object.assign(URL, { createObjectURL: () => `blob:test/${++n}`, revokeObjectURL: () => {} });
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
});

afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.unstubAllGlobals();
  Object.assign(URL, { createObjectURL, revokeObjectURL });
});

/** The version's files: `refused`'s first read refused for two seconds, every other answered. */
function stubFiles(refused: string) {
  const asked: string[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL) => {
      const path = decodeURIComponent(new URL(String(input)).pathname.split("/files/")[1] ?? "");
      asked.push(path);
      if (path === refused && asked.filter((p) => p === refused).length === 1) {
        return engineJson({ error: "unavailable", message: "Not yet." }, 503, {
          "Retry-After": "2",
        });
      }
      return new Response(new Blob([path]), { status: 200 });
    }),
  );
  return asked;
}

/** Moves the clock on by `ms`, and lets every read that starts land. */
async function after(ms: number) {
  await act(() => vi.advanceTimersByTimeAsync(ms));
  await afterMicrotasks();
}

// A PICTURE REFUSED FOR NOW is read again once the wait is out, and the
// others are shown meanwhile; read once, it was its placeholder for good, and
// read together, one picture's refusal held every other back. Mutation: read
// it once, or show the pictures only once all are read.
test("a picture the engine refused naming a wait is read again, the others shown meanwhile", async () => {
  const asked = stubFiles("a.png");
  const paths = ["a.png", "b.png"];
  const images = renderHook(() => useVersionImages("art1", 3, paths));
  await afterMicrotasks();
  expect(images.result.current("a.png")).toBeNull();
  expect(images.result.current("b.png")).not.toBeNull();
  await after(1_999);
  expect(asked.filter((p) => p === "a.png")).toHaveLength(1);
  await after(1);
  expect(asked.filter((p) => p === "a.png")).toHaveLength(2);
  expect(images.result.current("a.png")).not.toBeNull();
});

// A DECK'S FACE REFUSED FOR NOW is read again once the wait is out and added
// to the document; read once, the deck fell back to the next family for good.
// Mutation: read it once.
test("a deck's face the engine refused naming a wait is read again once it is out", async () => {
  const asked = stubFiles("fonts/brand.woff2");
  const added: string[] = [];
  vi.stubGlobal(
    "FontFace",
    class {
      constructor(readonly family: string) {}
      load() {
        return Promise.resolve(this);
      }
    },
  );
  Object.defineProperty(document, "fonts", {
    configurable: true,
    value: { add: (f: { family: string }) => added.push(f.family), delete: () => true },
  });
  const deck = {
    slides: [],
    faces: [{ family: "Brand", src: "fonts/brand.woff2" }],
  } as unknown as ArtifactDeck;
  renderHook(() => useDeckAssets("art1", 3, deck));
  await afterMicrotasks();
  expect(added).toEqual([]);
  await after(1_999);
  expect(asked).toEqual(["fonts/brand.woff2"]);
  await after(1);
  expect(asked).toEqual(["fonts/brand.woff2", "fonts/brand.woff2"]);
  expect(added).toEqual(["Brand"]);
});
