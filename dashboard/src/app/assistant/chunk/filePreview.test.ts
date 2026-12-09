/**
 * A file's picture in the drawer: read as the person, and read again once a
 * wait the engine named on a refusal of it is out, the file's mark drawn
 * meanwhile; one whose drawing went is not read again.
 */

import { act, cleanup, renderHook } from "@testing-library/react";
import { afterEach, beforeEach, expect, test, vi } from "vitest";

import { RestError } from "~/protocol/rest.ts";
import { afterMicrotasks } from "~/test/settle.ts";
import { useFilePreviews, type PreviewSource } from "./filePreview.ts";

const { createObjectURL, revokeObjectURL } = URL;

beforeEach(() => {
  Object.assign(URL, { createObjectURL: () => "blob:test/picture", revokeObjectURL: () => {} });
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
});

afterEach(() => {
  cleanup();
  vi.useRealTimers();
  Object.assign(URL, { createObjectURL, revokeObjectURL });
});

/** The engine refusing a read for now, naming `seconds` to wait. */
const refusedFor = (seconds: number) =>
  new RestError(503, { error: "unavailable", message: "Not yet." }, seconds, true);

/** A picture whose first read the engine refuses for two seconds. */
function refusedOnce(): { sources: PreviewSource[]; load: ReturnType<typeof vi.fn> } {
  const load = vi
    .fn<(signal: AbortSignal) => Promise<Blob>>()
    .mockRejectedValueOnce(refusedFor(2))
    .mockResolvedValue(new Blob(["png"]));
  return { sources: [{ key: "f1", mediaType: "image/png", load }], load };
}

// A PICTURE REFUSED FOR NOW is read again once the wait is out, and not
// before; read once, the drawer drew the file's mark for good. Mutation:
// read it once.
test("a picture the engine refused naming a wait is read again once it is out", async () => {
  const { sources, load } = refusedOnce();
  const previews = renderHook(() => useFilePreviews(sources));
  await afterMicrotasks();
  expect(previews.result.current).toEqual({});
  await act(() => vi.advanceTimersByTimeAsync(1_999));
  expect(load).toHaveBeenCalledTimes(1);
  await act(() => vi.advanceTimersByTimeAsync(1));
  await afterMicrotasks();
  expect(load).toHaveBeenCalledTimes(2);
  expect(previews.result.current).toEqual({ f1: "blob:test/picture" });
});

// A DRAWING GONE DURING THE WAIT reads nothing more. Mutation: wait on a timer
// its going does not end, and this fails.
test("a picture whose drawing went during the engine's wait is not read again", async () => {
  const { sources, load } = refusedOnce();
  const previews = renderHook(() => useFilePreviews(sources));
  await afterMicrotasks();
  previews.unmount();
  await act(() => vi.advanceTimersByTimeAsync(30_000));
  expect(load).toHaveBeenCalledTimes(1);
});
