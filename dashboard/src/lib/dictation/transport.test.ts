/**
 * The recognizer's route against a scripted worker: what the worker is handed,
 * how its words land on the kit's transport contract, and when it is let go.
 */
import { afterEach, beforeEach, describe, expect, test, vi } from "vitest";
import type { DictationErrorCode } from "@crewlethq/ui";
import type { DictationOffer } from "~/contract/dictation.ts";
import { afterMicrotasks, eventually } from "~/test/settle.ts";
import { createTransport, KEEP_MS, type RecognizerWorker } from "./transport.ts";

const file = (name: string) => ({ path: `/dictation/files/0000000000000000-${name}`, size: 1 });
const OFFER: DictationOffer = {
  module: file("module.wasm"),
  relaxed_module: file("relaxed.wasm"),
  voice_detector: file("detector.gz"),
  packs: [
    { ...file("fr-de.gz"), languages: ["fr", "de"] },
    { ...file("fa.gz"), languages: ["fa"] },
  ],
};
const STREAM = {} as MediaStream;

type Sent = Record<string, unknown> & { id: number };

class FakeWorker implements RecognizerWorker {
  onmessage: ((event: MessageEvent) => void) | null = null;
  onerror: ((event: ErrorEvent) => void) | null = null;
  sent: Sent[] = [];
  ended = false;
  postMessage(message: unknown): void {
    this.sent.push(message as Sent);
  }
  terminate(): void {
    this.ended = true;
  }
  /** Says something of the session begun last. */
  say(heard: object, id = this.sent.findLast((m) => m.files)?.id): void {
    this.onmessage?.(new MessageEvent("message", { data: { id, ...heard } }));
  }
  /** What was sent, by what it was. */
  kinds(): string[] {
    return this.sent.map((m) => ["files", "sound", "finish", "cancel"].find((k) => k in m)!);
  }
}

function harness(over: { language?: string; offer?: () => Promise<DictationOffer> } = {}) {
  const workers: FakeWorker[] = [];
  const captures: { stopped: number; frame: () => void; switched: MediaStream[] }[] = [];
  const errors: DictationErrorCode[] = [];
  const log: string[] = [];
  const deps = {
    language: over.language ?? "de",
  };
  const route = createTransport({
    available: () => true,
    offer: over.offer ?? (() => Promise.resolve(OFFER)),
    language: (codes) => codes.find((code) => code === deps.language),
    worker: () => {
      const worker = new FakeWorker();
      workers.push(worker);
      return worker;
    },
    capture: async (_stream, onFrame) => {
      const capture = {
        stopped: 0,
        switched: [] as MediaStream[],
        frame: () => onFrame(new ArrayBuffer(8)),
        switchStream: (next: MediaStream) => void capture.switched.push(next),
        stop: () => void capture.stopped++,
      };
      captures.push(capture);
      return capture;
    },
  });
  const events = {
    partial: (text: string) => void log.push(`partial:${text}`),
    final: (text: string) => void log.push(`final:${text}`),
    error: (code: DictationErrorCode) => void errors.push(code),
    preparing: (progress?: number) => void log.push(`preparing:${progress}`),
    ready: () => void log.push("ready"),
  };
  return {
    workers,
    captures,
    errors,
    log,
    deps,
    route,
    start: () => Promise.resolve(route.start(undefined, events, STREAM)),
    worker: () => workers.at(-1)!,
    capture: () => captures.at(-1)!,
  };
}

type Harness = ReturnType<typeof harness>;

/** A session whose worker has been asked to begin. */
async function begun(h: Harness): Promise<Promise<void>[]> {
  const before = h.workers.reduce((n, w) => n + w.kinds().filter((k) => k === "files").length, 0);
  const settled = h.start();
  await eventually(() =>
    expect(h.workers.reduce((n, w) => n + w.kinds().filter((k) => k === "files").length, 0)).toBe(
      before + 1,
    ),
  );
  return [settled];
}

/** A session that listens. */
async function listening(h: Harness): Promise<void> {
  const [settled] = await begun(h);
  h.worker().say({ ready: true });
  await settled;
}

beforeEach(() => void vi.spyOn(console, "warn").mockImplementation(() => undefined));
afterEach(() => {
  vi.useRealTimers();
  vi.restoreAllMocks();
});

describe("a session", () => {
  test("hands the worker the language's pack and the sound from the press on", async () => {
    let give!: (offer: DictationOffer) => void;
    const h = harness({ offer: () => new Promise((resolve) => (give = resolve)) });
    const settled = h.start();
    await eventually(() => expect(h.captures).toHaveLength(1));
    h.capture().frame();
    give(OFFER);
    await eventually(() => expect(h.workers[0]?.kinds()).toEqual(["files", "sound"]));
    expect(h.worker().sent[0]).toMatchObject({
      language: "de",
      files: { module: OFFER.module, voice_detector: OFFER.voice_detector, pack: OFFER.packs[0] },
    });
    h.worker().say({ ready: true });
    await settled;
    h.capture().frame();
    expect(h.worker().kinds()).toEqual(["files", "sound", "sound"]);
  });

  test("lands the words as the kit's, and another session's not at all", async () => {
    const h = harness();
    await listening(h);
    h.worker().say({ partial: "Guten" });
    h.worker().say({ final: "Guten Tag." });
    h.worker().say({ partial: "of an older one" }, 0);
    expect(h.log).toEqual(["ready", "partial:Guten", "final:Guten Tag."]);
  });

  test("says how far loading is, and settles at once so it can be cancelled", async () => {
    const h = harness();
    const [settled] = await begun(h);
    h.worker().say({ preparing: 0.25 });
    await settled;
    h.worker().say({ preparing: null });
    expect(h.log).toEqual(["preparing:0.25", "preparing:undefined"]);
    h.route.cancel();
    expect(h.worker().ended).toBe(true);
    expect(h.capture().stopped).toBe(1);
    h.worker().say({ ready: true });
    expect(h.log).toHaveLength(2);
    expect(h.errors).toEqual([]);
  });

  test("a flush stops the microphone and waits for the last words", async () => {
    const h = harness();
    await listening(h);
    let over = false;
    const flushed = h.route.flush().then(() => (over = true));
    expect(h.capture().stopped).toBe(1);
    expect(h.worker().kinds()).toEqual(["files", "finish"]);
    await afterMicrotasks();
    expect(over).toBe(false);
    h.worker().say({ final: "Bis morgen." });
    h.worker().say({ done: true });
    await flushed;
    expect(h.log.at(-1)).toBe("final:Bis morgen.");
  });

  test("another microphone goes on in the same session", async () => {
    const h = harness();
    await listening(h);
    const next = {} as MediaStream;
    h.route.switchStream?.(next, "usb");
    expect(h.capture().switched).toEqual([next]);
    expect(h.worker().kinds()).toEqual(["files"]);
  });
});

describe("what goes wrong", () => {
  test.each<[string, (h: Harness) => void]>([
    ["the worker can't load the files", (h) => h.worker().say({ failed: "503" })],
    ["the worker can't start", (h) => h.worker().onerror?.({} as ErrorEvent)],
  ])("hands over before the first word where %s", async (_what, breaks) => {
    const h = harness();
    const [settled] = await begun(h);
    breaks(h);
    await settled;
    expect(h.errors).toEqual(["unavailable"]);
    expect(h.capture().stopped).toBe(1);
    expect(h.worker().ended).toBe(true);
  });

  test.each<[string, Harness]>([
    ["has no pack for the language", harness({ language: "sw" })],
    ["can't be reached", harness({ offer: () => Promise.reject(new Error("offline")) })],
  ])("hands over where the node %s, with no worker started", async (_what, h) => {
    await h.start();
    expect(h.errors).toEqual(["unavailable"]);
    expect(h.workers).toEqual([]);
    await eventually(() => expect(h.capture().stopped).toBe(1));
  });

  test("ends the session where the recognizer breaks in the middle of it", async () => {
    const h = harness();
    await listening(h);
    h.worker().say({ failed: "unreachable" });
    expect(h.errors).toEqual(["dropped"]);
    expect(h.capture().stopped).toBe(1);
  });
});

describe("the worker", () => {
  test("is kept for the next dictation in its pack, and let go after a while", async () => {
    const h = harness();
    await listening(h);
    h.route.cancel();
    expect(h.worker().ended).toBe(false);
    h.deps.language = "fr";
    await listening(h);
    expect(h.workers).toHaveLength(1);
    vi.useFakeTimers();
    h.route.cancel();
    vi.advanceTimersByTime(KEEP_MS - 1);
    expect(h.worker().ended).toBe(false);
    vi.advanceTimersByTime(1);
    expect(h.worker().ended).toBe(true);
  });

  test("makes way for another language's", async () => {
    const h = harness();
    await listening(h);
    h.route.cancel();
    h.deps.language = "fa";
    await listening(h);
    expect(h.workers.map((w) => w.ended)).toEqual([true, false]);
  });
});
