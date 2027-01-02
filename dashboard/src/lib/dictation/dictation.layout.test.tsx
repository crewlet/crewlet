/**
 * DICTATION END TO END IN A REAL BROWSER: Chromium's fake microphone plays a
 * recorded sentence, the kit opens it, the audio worklet turns it into frames,
 * and the real recognizer in its worker, under the engine's own policy for it,
 * turns them into words. Only the engine's two routes are the test server's.
 */
import "~/test/layout.tsx";
import { useState } from "react";
import { flushSync } from "react-dom";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, expect, test, vi } from "vitest";
import { commands } from "vitest/browser";
import { Announcer, Composer, preloadDictation, type DictationSource } from "@crewlethq/ui";
import type { Asked, FilesMode } from "~/test/dictationFiles.ts";
import { eventually } from "~/test/settle.ts";

declare module "vitest/browser" {
  interface BrowserCommands {
    dictationFiles: (mode: FilesMode) => Promise<void>;
    dictationAsked: () => Promise<Asked[]>;
    dictationWaiting: () => Promise<number>;
  }
}

let root: Root | null = null;
let host: HTMLElement | null = null;
let streams: MediaStream[] = [];

function Box({ source }: { source: DictationSource }) {
  const [value, setValue] = useState("Draft:");
  return (
    <Composer
      label="Reply"
      value={value}
      onChange={setValue}
      dictation={source}
      actions={<button type="button">Send</button>}
    />
  );
}

/** A box in a page that was just opened: its own copy of the modules, with no worker yet. */
async function open(): Promise<void> {
  vi.resetModules();
  const [{ createTransport }, { pcmCapture }, { dictationOffer }, { startRecognizer }] =
    await Promise.all([
      import("./transport.ts"),
      import("./audio.ts"),
      import("./offer.ts"),
      import("~/lib/workerAddress.ts"),
    ]);
  const source: DictationSource = {
    transport: createTransport({
      available: () => true,
      offer: dictationOffer,
      language: () => "en-US",
      worker: startRecognizer,
      capture: pcmCapture,
    }),
  };
  host = document.createElement("div");
  host.style.width = "720px";
  document.body.append(host);
  root = createRoot(host);
  flushSync(() =>
    root!.render(
      <>
        <Announcer />
        <Box source={source} />
      </>,
    ),
  );
}

const field = () => host!.querySelector<HTMLTextAreaElement>("textarea")!;
const press = () => host!.querySelector<HTMLButtonElement>('button[aria-label="Dictate"]')!.click();
const key = (name: string) =>
  field().dispatchEvent(
    new KeyboardEvent("keydown", { key: name, bubbles: true, cancelable: true }),
  );
const shown = () =>
  host!.querySelector(".crewlet-dictation__provisional")?.textContent?.toLowerCase() ?? "";
const said = () => host!.textContent!.toLowerCase();
const note = () => document.querySelector(".crewlet-dictation__note")?.textContent ?? "";
const microphones = () =>
  streams.flatMap((s) => s.getTracks()).filter((t) => t.readyState === "live").length;

beforeAll(async () => {
  await preloadDictation();
});

beforeEach(async () => {
  streams = [];
  const devices = navigator.mediaDevices;
  const real = devices.getUserMedia.bind(devices);
  vi.spyOn(devices, "getUserMedia").mockImplementation(async (wants) => {
    const stream = await real(wants);
    streams.push(stream);
    return stream;
  });
  await caches.delete("crewlet-dictation");
  await commands.dictationFiles("serve");
  await commands.dictationAsked();
});

afterEach(async () => {
  root?.unmount();
  host?.remove();
  root = null;
  host = null;
  vi.restoreAllMocks();
  await commands.dictationFiles("serve");
});

test("words show while the sentence is still being said, Enter keeps them, and no request carries sound", async () => {
  await open();
  press();
  await eventually(() => expect(shown()).toMatch(/nightfall/));
  // THE SENTENCE IS NOT OVER: its last words are seconds away.
  expect(said()).not.toMatch(/quarter/);
  expect(field().value).toBe("Draft:");
  expect(microphones()).toBe(1);
  await eventually(() => expect(said()).toMatch(/squalid quarter/));
  key("Enter");
  await eventually(() =>
    expect(field().value).toMatch(/^Draft: After early nightfall,? the yellow lamps .*brothels$/),
  );
  await eventually(() => expect(microphones()).toBe(0));
  const asked = (await commands.dictationAsked()).filter((a) => a.path.startsWith("/dictation/"));
  expect(asked.map((a) => a.path).sort()).toEqual([
    "/dictation/files/en.tzf.gz",
    "/dictation/files/silero_vad.onnx.gz",
    "/dictation/files/tinyasr-relaxed.wasm",
    "/dictation/languages",
  ]);
  expect(asked.every((a) => a.method === "GET" && a.body === 0)).toBe(true);
});

test("with the files here it works while the node answers nothing", async () => {
  await open();
  press();
  await eventually(() => expect(shown()).toMatch(/early/));
  key("Escape");
  root!.unmount();
  host!.remove();

  await commands.dictationFiles("refuse");
  await open();
  press();
  await eventually(() => expect(shown()).toMatch(/early/));
});

test("a press while the language loads is cancelled: nothing goes on loading or listening", async () => {
  await commands.dictationFiles("hold");
  await open();
  press();
  await eventually(() => expect(note()).toMatch(/Preparing dictation/));
  await expect.poll(() => commands.dictationWaiting()).toBeGreaterThan(0);
  key("Escape");
  await expect.poll(() => commands.dictationWaiting()).toBe(0);
  await eventually(() => expect(microphones()).toBe(0));
  expect(field().value).toBe("Draft:");
});

test("a box that closes while somebody speaks leaves no microphone open", async () => {
  await open();
  press();
  await eventually(() => expect(shown()).toMatch(/early/));
  root!.unmount();
  root = null;
  await eventually(() => expect(microphones()).toBe(0));
});

test("a node that has no files says so and gives the microphone back", async () => {
  await commands.dictationFiles("refuse");
  await open();
  press();
  await eventually(() => expect(note()).not.toBe(""));
  await eventually(() => expect(microphones()).toBe(0));
  await eventually(() =>
    expect(host!.querySelector('button[aria-label="Dictate"]')).not.toBeNull(),
  );
});
