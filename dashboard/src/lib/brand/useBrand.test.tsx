/**
 * A brand's loaded assets: every logo URL this page makes is one it revokes,
 * including for a read that settles after the screen that asked for it has
 * gone (the adopted brand's reads are shared and ignore the signal).
 */

import { act, cleanup, renderHook, waitFor } from "@testing-library/react";
import { afterEach, expect, test, vi } from "vitest";
import { RestError, type BrandDocument } from "~/protocol/index.ts";
import { useAdoptedMark, useBrandAssets, type BrandSource } from "./useBrand.ts";
import { ENGINE_HEADERS, engineJson } from "~/test/engineAnswer.ts";
import { afterMicrotasks } from "~/test/settle.ts";

const brandQuery = vi.hoisted(() => vi.fn());
vi.mock("../useQuery.ts", () => ({ useQuery: brandQuery }));

const { createObjectURL, revokeObjectURL } = URL;

afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.unstubAllGlobals();
  Object.assign(URL, { createObjectURL, revokeObjectURL });
});

const DOC: BrandDocument = {
  v: 1,
  name: "Acme",
  logos: { primary: "logos/primary.svg" },
  colors: { primary: "#0f7b5f" },
  type: { heading: { kit: "geist" }, body: { kit: "geist" } },
  voice: {},
};

/** A source whose one logo read the test settles by hand, ignoring the signal as the adopted brand's does. */
function heldSource(): BrandSource & { settle: () => void } {
  let settle = () => {};
  const held = new Promise<Blob>((resolve) => {
    settle = () => resolve(new Blob(["<svg/>"], { type: "image/svg+xml" }));
  });
  return {
    key: "adopted:held",
    document: DOC,
    files: new Map([
      ["logos/primary.svg", { path: "logos/primary.svg", type: "image/svg+xml", hash: "h" }],
    ]),
    read: () => held,
    settle: () => settle(),
  };
}

function spyOnUrls() {
  let n = 0;
  const made = vi.fn(() => `blob:test/${++n}`);
  const revoked = vi.fn();
  Object.assign(URL, { createObjectURL: made, revokeObjectURL: revoked });
  return { made, revoked };
}

test("a logo read is made a URL while the screen is there, and the URL is revoked when it goes", async () => {
  const { made, revoked } = spyOnUrls();
  const source = heldSource();
  const { result, unmount } = renderHook(() => useBrandAssets(source));
  source.settle();
  await waitFor(() => expect(result.current.logo("primary")).toBe("blob:test/1"));
  unmount();
  expect(made).toHaveBeenCalledTimes(1);
  expect(revoked).toHaveBeenCalledWith("blob:test/1");
});

test("a logo read that settles after the screen has gone makes no URL", async () => {
  const { made } = spyOnUrls();
  const source = heldSource();
  const { unmount } = renderHook(() => useBrandAssets(source));
  unmount();
  source.settle();
  // AN ABSENCE, read once the settled read's continuations have run: they
  // are all microtasks, and every one has run by the next task.
  await afterMicrotasks();
  expect(made).not.toHaveBeenCalled();
});

// A LOGO REFUSED FOR NOW is read again once the wait the engine named is out,
// and not before; read once, the screen drew the brand with no logo for good.
// Mutation: read it once.
test("a logo the engine refused naming a wait is read again once it is out", async () => {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
  spyOnUrls();
  const read = vi
    .fn<BrandSource["read"]>()
    .mockRejectedValueOnce(
      new RestError(503, { error: "unavailable", message: "Not yet." }, 2, true),
    )
    .mockResolvedValue(new Blob(["<svg/>"], { type: "image/svg+xml" }));
  const source: BrandSource = { ...heldSource(), key: "adopted:refused", read };
  const { result } = renderHook(() => useBrandAssets(source));
  await afterMicrotasks();
  expect(result.current.logo("primary")).toBeNull();
  await act(() => vi.advanceTimersByTimeAsync(1_999));
  expect(read).toHaveBeenCalledTimes(1);
  await act(() => vi.advanceTimersByTimeAsync(1));
  await afterMicrotasks();
  expect(read).toHaveBeenCalledTimes(2);
  expect(result.current.logo("primary")).toBe("blob:test/1");
});

/** The engine's refusal of a file, naming two seconds to wait. */
const notYet = () => new RestError(503, { error: "unavailable", message: "Not yet." }, 2, true);

// A FACE REFUSED FOR NOW is read again once the wait the engine named is out;
// read once, the brand's type fell back to the interface's own for good.
// Mutation: read its file once.
test("a face the engine refused naming a wait is read again once it is out", async () => {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
  vi.stubGlobal(
    "FontFace",
    class {
      load() {
        return Promise.resolve(this);
      }
    },
  );
  Object.defineProperty(document, "fonts", {
    configurable: true,
    value: { add: vi.fn(), delete: vi.fn() },
  });
  const read = vi
    .fn<BrandSource["read"]>()
    .mockRejectedValueOnce(notYet())
    .mockResolvedValue({ arrayBuffer: async () => new ArrayBuffer(1) } as unknown as Blob);
  const font = { path: "fonts/inter.woff2", type: "font/woff2", hash: "f" };
  const source: BrandSource = {
    key: "adopted:face",
    document: {
      ...DOC,
      logos: {},
      type: {
        heading: { family: "Inter", files: [{ path: font.path, weight: 400, style: "normal" }] },
        body: { kit: "geist" },
      },
    } as unknown as BrandDocument,
    files: new Map([[font.path, font]]),
    read,
  };
  const { result } = renderHook(() => useBrandAssets(source, { logos: false }));
  await afterMicrotasks();
  expect(result.current.face("heading")).toBeUndefined();
  await act(() => vi.advanceTimersByTimeAsync(1_999));
  expect(read).toHaveBeenCalledTimes(1);
  await act(() => vi.advanceTimersByTimeAsync(1));
  await afterMicrotasks();
  expect(read).toHaveBeenCalledTimes(2);
  expect(result.current.face("heading")).toMatch(/^crewlet-brand-heading-/);
});

// THE ADOPTED MARK the small places draw is read again once a wait the engine
// named is out; read once, they drew the brand glyph for good.
// Mutation: read it once.
test("the adopted mark the engine refused naming a wait is read again once it is out", async () => {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
  spyOnUrls();
  brandQuery.mockReturnValue({
    data: {
      brand: {
        document: DOC,
        files: [{ slot: "logo.mark", content_type: "image/svg+xml", object: { hash: "mark-1" } }],
        css_sha: "c",
      },
    },
    loading: false,
    error: null,
    refusal: null,
    refetch: () => {},
  });
  let refuse = true;
  const asked = vi.fn(() => {
    if (!refuse) {
      return Promise.resolve(
        new Response("<svg/>", { status: 200, headers: { ...ENGINE_HEADERS } }),
      );
    }
    refuse = false;
    return Promise.resolve(
      engineJson({ error: "unavailable", detail: "catching up" }, 503, { "Retry-After": "2" }),
    );
  });
  vi.stubGlobal("fetch", asked);
  const { result } = renderHook(() => useAdoptedMark());
  await afterMicrotasks();
  expect(result.current.mark).toBeNull();
  await act(() => vi.advanceTimersByTimeAsync(2_000));
  await afterMicrotasks();
  expect(asked).toHaveBeenCalledTimes(2);
  expect(result.current.mark).toBe("blob:test/1");
});
