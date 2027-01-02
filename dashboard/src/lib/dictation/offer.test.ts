/**
 * The list of files a node offers, kept beside them: it serves while the node
 * can't be reached, and a newer list takes the older files with it.
 */
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import type { DictationOffer } from "~/contract/dictation.ts";

const read = vi.hoisted(() => vi.fn<() => Promise<DictationOffer>>());
vi.mock("~/protocol/dictation.ts", () => ({ readDictationOffer: read }));

const OFFER: DictationOffer = {
  module: { path: "/dictation/files/1-tinyasr.wasm", size: 1 },
  relaxed_module: { path: "/dictation/files/2-tinyasr-relaxed.wasm", size: 1 },
  voice_detector: { path: "/dictation/files/3-silero_vad.onnx.gz", size: 1 },
  packs: [{ path: "/dictation/files/4-en.tzf.gz", size: 1, languages: ["en-US"] }],
};

/** The browser's store, by path; a browser keys it by the whole address. */
let kept: Map<string, Response>;
const path = (of: string | Request) =>
  new URL(typeof of === "string" ? of : of.url, location.origin).pathname;

beforeEach(() => {
  vi.resetModules();
  read.mockReset();
  kept = new Map();
  vi.stubGlobal("caches", {
    open: async () => ({
      keys: async () => [...kept.keys()].map((p) => ({ url: location.origin + p })),
      match: async (of: string) => kept.get(path(of))?.clone(),
      put: async (of: string, answer: Response) => void kept.set(path(of), answer),
      delete: async (of: Request) => kept.delete(path(of)),
    }),
  });
});

afterEach(() => vi.unstubAllGlobals());

test("the node is asked once a page, and while it can't be reached the kept list serves", async () => {
  read.mockResolvedValue(OFFER);
  let { dictationOffer } = await import("./offer.ts");
  expect(await dictationOffer()).toEqual(OFFER);
  expect(await dictationOffer()).toEqual(OFFER);
  expect(read).toHaveBeenCalledTimes(1);

  vi.resetModules();
  read.mockRejectedValue(new Error("no connection"));
  ({ dictationOffer } = await import("./offer.ts"));
  expect(await dictationOffer()).toEqual(OFFER);
});

test("with nothing kept the failure is said, and the next press asks again", async () => {
  read.mockRejectedValueOnce(new Error("no connection")).mockResolvedValue(OFFER);
  const { dictationOffer } = await import("./offer.ts");
  await expect(dictationOffer()).rejects.toThrow("no connection");
  expect(await dictationOffer()).toEqual(OFFER);
});

test("a newer list drops the files it no longer names and keeps the others", async () => {
  const old = "/dictation/files/0-en.tzf.gz";
  kept.set(old, new Response("old"));
  kept.set(OFFER.module.path, new Response("module"));
  read.mockResolvedValue(OFFER);
  const { dictationOffer, loadedFiles } = await import("./offer.ts");
  await dictationOffer();
  const loaded = await loadedFiles();
  expect(loaded.has(old)).toBe(false);
  expect(loaded.has(OFFER.module.path)).toBe(true);
});
