import { act, cleanup, renderHook } from "@testing-library/react";
import { afterEach, expect, test, vi } from "vitest";
import { engineJson } from "~/test/engineAnswer.ts";
import { afterMicrotasks } from "~/test/settle.ts";
import { picturePath, pictureType, usePictures } from "./pictures.tsx";

const { createObjectURL, revokeObjectURL } = URL;

afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.unstubAllGlobals();
  Object.assign(URL, { createObjectURL, revokeObjectURL });
});

// A DOCUMENT'S PICTURE IS A PATH FROM ITS DIRECTORY, or from the root with a
// leading slash; an address elsewhere is not the repository's. Mutation: keep
// `..` or a query in the path, or take a URL for a path, and this fails.
test.each([
  ["assets/logo.png", "", "assets/logo.png"],
  ["./assets/logo.png", "docs", "docs/assets/logo.png"],
  ["../img/a.png", "docs/guide", "docs/img/a.png"],
  ["/img/a.png", "docs", "img/a.png"],
  ["a%20b.png?raw=true#top", "", "a b.png"],
  ["../../a.png", "docs", null],
  ["https://example.com/a.png", "", null],
  ["//example.com/a.png", "", null],
  ["data:image/png;base64,AAAA", "", null],
  ["#anchor", "", null],
])("%s from %s is %s", (src, dir, path) => {
  expect(picturePath(src, dir)).toBe(path);
});

test("a picture's type is read off its extension, and any other file is none", () => {
  expect(pictureType("a/LOGO.PNG")).toBe("image/png");
  expect(pictureType("icon.svg")).toBe("image/svg+xml");
  expect(pictureType("photo.jpeg")).toBe("image/jpeg");
  expect(pictureType("main.go")).toBeNull();
  expect(pictureType("Makefile")).toBeNull();
});

// A PICTURE REFUSED FOR NOW is read again once the wait the engine named is
// out, the others shown meanwhile; read once, it said it could not be read,
// and read together, one refusal held every other picture back. Mutation: read
// it once, or show the pictures only once all are read.
test("a picture the engine refused naming a wait is read again, the others shown meanwhile", async () => {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
  let n = 0;
  Object.assign(URL, { createObjectURL: () => `blob:test/${++n}`, revokeObjectURL: () => {} });
  const asked: string[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL) => {
      const path = new URL(String(input)).searchParams.get("path") ?? "";
      asked.push(path);
      if (path === "a.png" && asked.filter((p) => p === "a.png").length === 1) {
        return engineJson({ error: "unavailable", message: "Not yet." }, 503, {
          "Retry-After": "2",
        });
      }
      return new Response(new Blob(["png"]), { status: 200 });
    }),
  );
  const paths = ["a.png", "b.png"];
  const pictures = renderHook(() => usePictures("web", "c".repeat(40), paths));
  await afterMicrotasks();
  expect(pictures.result.current.get("a.png")).toBeUndefined();
  expect(pictures.result.current.get("b.png")).toEqual({ url: expect.any(String) });
  await act(() => vi.advanceTimersByTimeAsync(1_999));
  expect(asked.filter((p) => p === "a.png")).toHaveLength(1);
  await act(() => vi.advanceTimersByTimeAsync(1));
  await afterMicrotasks();
  expect(asked.filter((p) => p === "a.png")).toHaveLength(2);
  expect(pictures.result.current.get("a.png")).toEqual({ url: expect.any(String) });
});
