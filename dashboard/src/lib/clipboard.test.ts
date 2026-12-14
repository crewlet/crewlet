import { afterEach, expect, test, vi } from "vitest";
import { copyWhole } from "./clipboard.ts";

afterEach(() => {
  vi.unstubAllGlobals();
  Reflect.deleteProperty(navigator, "clipboard");
});

/** A read the case settles itself. */
function pending() {
  let settle!: (text: string) => void;
  const read = new Promise<string>((resolve) => (settle = resolve));
  return { read, settle };
}

// A BROWSER THAT TAKES A PROMISE IN ClipboardItem is written at the press, before the
// read settles. Mutation: await the read before the write, and this fails.
test("the write is made at the press where ClipboardItem takes a promise", async () => {
  const items: Record<string, Promise<Blob>>[] = [];
  class Item {
    static supports = (type: string) => type === "text/plain";
    constructor(readonly parts: Record<string, Promise<Blob>>) {
      items.push(parts);
    }
  }
  vi.stubGlobal("ClipboardItem", Item);
  const write = vi.fn(async (list: Item[]) => {
    await list[0]!.parts["text/plain"];
  });
  Object.defineProperty(navigator, "clipboard", { configurable: true, value: { write } });
  const { read, settle } = pending();
  const copied = copyWhole(() => read);
  expect(write).toHaveBeenCalledTimes(1);
  settle("whole text");
  expect(await copied).toBe(true);
  expect(await (await items[0]!["text/plain"]!).text()).toBe("whole text");
});

// ELSEWHERE THE TEXT IS WRITTEN ONCE READ, and a failed read is the read's failure,
// never the clipboard's. Mutation: swallow the read's error, and this fails.
test("without ClipboardItem the text is written once read, and a failed read throws", async () => {
  const writeText = vi.fn(async () => undefined);
  Object.defineProperty(navigator, "clipboard", { configurable: true, value: { writeText } });
  const { read, settle } = pending();
  const copied = copyWhole(() => read);
  expect(writeText).not.toHaveBeenCalled();
  settle("whole text");
  expect(await copied).toBe(true);
  expect(writeText).toHaveBeenCalledWith("whole text");
  await expect(copyWhole(() => Promise.reject(new Error("query_failed")))).rejects.toThrow();
});

// A REFUSED PROMISED WRITE ANSWERS false once the text is read, so the caller can say the
// browser refused; a read that failed under it is still the read's failure, never the
// clipboard's. The browser here refuses whatever the item holds, as one does once the
// item's promise fails. Mutation: answer true from the refusal, answer false without
// awaiting the read, or throw the clipboard's error for the read's, and this fails.
test("a refused promised write answers false, and a failed read under it still throws", async () => {
  class Item {
    static supports = (type: string) => type === "text/plain";
    constructor(readonly parts: Record<string, Promise<Blob>>) {}
  }
  vi.stubGlobal("ClipboardItem", Item);
  const write = vi.fn(async (list: Item[]) => {
    await list[0]!.parts["text/plain"]!.catch(() => undefined);
    throw new DOMException("Write permission denied.", "NotAllowedError");
  });
  Object.defineProperty(navigator, "clipboard", { configurable: true, value: { write } });
  expect(await copyWhole(async () => "whole text")).toBe(false);
  await expect(copyWhole(() => Promise.reject(new Error("query_failed")))).rejects.toThrow(
    "query_failed",
  );
});
