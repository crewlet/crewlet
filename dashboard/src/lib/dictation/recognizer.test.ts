// @vitest-environment node
/**
 * The recognizer's worker (`recognizer.js`), run as a browser runs it: its script
 * over a worker's own global, here with a module that stands in for TinyASR's and
 * says what a case tells it. The real one is run in Chromium on a recorded clip
 * (`dictation.layout.test.tsx`).
 */
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { gzipSync } from "node:zlib";
import { afterEach, beforeEach, describe, expect, test, vi } from "vitest";
import { eventually } from "~/test/settle.ts";

const script = readFileSync(join(process.cwd(), "src/lib/dictation/recognizer.js"), "utf8");

interface Word {
  text: string;
  join?: boolean;
}
type Event = { type: string; words?: Word[]; open?: Word[]; tail?: Word[] };

const word = (text: string): Word => ({ text });
const tight = (text: string): Word => ({ text, join: true });
const commit = (...words: Word[]): Event => ({ type: "commit", words });
const partial = (...open: Word[]): Event => ({ type: "partial", open, tail: [] });

/** A module with TinyASR's exports over a memory of its own, which grows as it is asked for more. */
function module(says: Event[][], last: Event[]) {
  const memory = new WebAssembly.Memory({ initial: 1, maximum: 64 });
  let top = 8;
  const alloc = (n: number) => {
    const at = top;
    top += Math.ceil((n + 1) / 8) * 8;
    while (top > memory.buffer.byteLength) memory.grow(1);
    return at;
  };
  const give = (events: Event[]) => {
    const bytes = new TextEncoder().encode(`${JSON.stringify(events)}\0`);
    const at = alloc(bytes.length);
    new Uint8Array(memory.buffer).set(bytes, at);
    return at;
  };
  const text = (at: number) => {
    const all = new Uint8Array(memory.buffer);
    return new TextDecoder().decode(all.slice(at, all.indexOf(0, at)));
  };
  const heard: number[] = [];
  const pushes: number[] = [];
  const calls: string[] = [];
  const exports = {
    memory,
    tinyasr_alloc: alloc,
    tinyasr_dealloc: () => undefined,
    tinyasr_clock: () => 0,
    tinyasr_load: (asr: number, n: number) => {
      calls.push(`load:${new TextDecoder().decode(new Uint8Array(memory.buffer, asr, n))}`);
      return 1;
    },
    tinyasr_session_new: (_asr: number, language: number) => {
      calls.push(`new:${text(language)}`);
      return 2;
    },
    tinyasr_session_push: (_of: number, at: number, n: number) => {
      heard.push(...new Float32Array(memory.buffer, at, n));
      pushes.push(n);
      return give(says.shift() ?? []);
    },
    tinyasr_session_finish: () => give(last),
    tinyasr_session_free: () => void calls.push("free"),
  };
  return { exports, heard, pushes, calls };
}

const FILES = {
  module: { path: "/dictation/files/a-module.wasm", size: 6 },
  relaxed_module: { path: "/dictation/files/b-relaxed.wasm", size: 7 },
  voice_detector: { path: "/dictation/files/c-detector.gz", size: 0 },
  pack: { path: "/dictation/files/d-de.gz", size: 0 },
};
const BODIES = new Map<string, Uint8Array>([
  [FILES.module.path, Buffer.from("plain!")],
  [FILES.relaxed_module.path, Buffer.from("relaxed")],
  [FILES.voice_detector.path, gzipSync("the detector")],
  [FILES.pack.path, gzipSync("the German pack")],
]);
for (const file of Object.values(FILES)) file.size = BODIES.get(file.path)!.length;

/** Until what the worker put off to its next turn has run. */
const breath = () =>
  new Promise<void>((resolve) => {
    const { port1, port2 } = new MessageChannel();
    port1.onmessage = () => {
      port1.close();
      resolve();
    };
    port2.postMessage(null);
  });

type Said = Record<string, unknown> & { id: number };

/** A worker with the browser's store and network about it. */
function worker(options: { says?: Event[][]; last?: Event[]; kept?: Map<string, Response> } = {}) {
  const said: Said[] = [];
  const kept = options.kept ?? new Map<string, Response>();
  const fetched: [string, RequestInit | undefined][] = [];
  const net = {
    answer: (path: string): Response | Promise<Response> =>
      new Response(BODIES.get(path)!.slice() as Uint8Array<ArrayBuffer>),
  };
  const asr = module(options.says ?? [], options.last ?? []);
  let clock = () => 0;
  vi.spyOn(WebAssembly, "instantiate").mockImplementation((async (
    _bytes: unknown,
    given: { env: { now: () => number } },
  ) => {
    clock = given.env.now;
    return { instance: asr };
  }) as unknown as typeof WebAssembly.instantiate);
  const store = {
    match: async (path: string) => kept.get(path)?.clone(),
    put: async (path: string, answer: Response) => void kept.set(path, answer),
  };
  const self = {
    onmessage: null as ((event: { data: object }) => void) | null,
    postMessage: (message: Said) => void said.push(message),
    caches: { open: async () => store },
  };
  new Function("self", "fetch", script)(self, async (path: string, init?: RequestInit) => {
    fetched.push([path, init]);
    return net.answer(path);
  });
  const tell = (data: object) => self.onmessage!({ data });
  return {
    said,
    kept,
    fetched,
    net,
    asr,
    tell,
    begin: (id = 1) => tell({ id, files: FILES, language: "de" }),
    clock: () => clock(),
    hear: (n = 640, id = 1) => tell({ id, sound: new Float32Array(n).fill(0.5).buffer }),
    /** One frame after another, each heard before the next comes. */
    async frames(count: number) {
      for (let i = 1; i <= count; i++) {
        const before = asr.pushes.length;
        tell({ id: 1, sound: new Float32Array(640).fill(0.5).buffer });
        await eventually(() => expect(asr.pushes.length).toBe(before + 1));
        await breath();
      }
    },
    async finish() {
      tell({ id: 1, finish: true });
      await eventually(() => expect(said.some((m) => m.done)).toBe(true));
    },
    /** What was said of words, as `partial:…` and `final:…`, and how it ended. */
    words: () =>
      said.flatMap((m) =>
        ["partial", "final", "done", "failed"].filter((k) => k in m).map((k) => `${k}:${m[k]}`),
      ),
    ready: () => eventually(() => expect(said.some((m) => m.ready)).toBe(true)),
  };
}

beforeEach(() => void vi.spyOn(WebAssembly, "validate").mockReturnValue(true));
afterEach(() => vi.restoreAllMocks());

describe("loading", () => {
  test("fetches what the browser lacks from this origin, says how far it is, and keeps it", async () => {
    const w = worker();
    w.begin();
    await w.ready();
    expect(w.fetched.map(([path]) => path).sort()).toEqual(
      [FILES.relaxed_module, FILES.voice_detector, FILES.pack].map((f) => f.path).sort(),
    );
    const parts = w.said.filter((m) => "preparing" in m).map((m) => m.preparing as number);
    expect(parts[0]).toBe(0);
    expect(parts.at(-1)).toBe(1);
    expect(parts).toEqual([...parts].sort((a, b) => a - b));
    expect(w.asr.calls).toEqual(["load:the German pack", "new:de"]);

    // THE NEXT TIME NOTHING IS FETCHED, which is what works with the network cut.
    const again = worker({ kept: w.kept });
    again.begin();
    await again.ready();
    expect(again.fetched).toEqual([]);
    expect(again.said[0]).toEqual({ id: 1, preparing: null });
  });

  test("takes the plain build where the browser has no relaxed SIMD", async () => {
    vi.mocked(WebAssembly.validate).mockReturnValue(false);
    const w = worker();
    w.begin();
    await w.ready();
    expect(w.fetched.map(([path]) => path)).toContain(FILES.module.path);
    expect(w.fetched.map(([path]) => path)).not.toContain(FILES.relaxed_module.path);
  });

  // NO REQUEST CARRIES SOUND: each is a plain read of a file, with no body.
  // Mutation: post the samples anywhere.
  test("sends nothing with any request", async () => {
    const w = worker({ says: [[partial(word("Guten"))]] });
    w.begin();
    await w.ready();
    await w.frames(1);
    await w.finish();
    for (const [path, init] of w.fetched) {
      expect(path).toMatch(/^\/dictation\/files\/[a-z.-]+$/);
      expect(Object.keys(init ?? {}).sort()).toEqual(["cache", "credentials"]);
    }
    expect(w.fetched).toHaveLength(3);
  });

  test.each<[string, (path: string) => Response]>([
    ["is refused", () => new Response(null, { status: 503 })],
    [
      "is cut short",
      (path) => new Response(BODIES.get(path)!.slice(0, 3) as Uint8Array<ArrayBuffer>),
    ],
    ["is longer than it should be", () => new Response("x".repeat(4096))],
  ])("says so where a file %s, and keeps nothing of it", async (_what, answer) => {
    const w = worker();
    w.net.answer = answer;
    w.begin();
    await eventually(() => expect(w.words()[0]).toMatch(/^failed:/));
    expect(w.kept.size).toBe(0);
  });
});

describe("words", () => {
  test("show while somebody speaks, and the last are final at the end", async () => {
    const w = worker({
      says: [
        [partial(word("Guten"))],
        [partial(word("Guten"), word("Tag"))],
        [commit(word("Guten"), word("Tag"), tight(".")), partial(word("Bis"))],
      ],
      last: [commit(word("Bis"), word("morgen"), tight("."))],
    });
    w.begin();
    await w.ready();
    await w.frames(3);
    expect(w.words()).toEqual([
      "partial:Guten",
      "partial:Guten Tag",
      "partial:Guten Tag.",
      "partial:Guten Tag. Bis",
    ]);
    await w.finish();
    expect(w.words().slice(4)).toEqual([
      "final:Guten Tag.",
      "partial:Bis morgen.",
      "final:Bis morgen.",
      "done:true",
    ]);
  });

  // THE KIT JOINS TWO FINALS WITH A SPACE, which Chinese has none of.
  test("of a language without spaces come as one", async () => {
    const w = worker({
      says: [[commit(tight("你"), tight("好"))], [commit(tight("。"))], [commit(tight("再"))]],
      last: [commit(tight("见"))],
    });
    w.begin();
    await w.ready();
    await w.frames(3);
    await w.finish();
    expect(w.words().filter((s) => s.startsWith("final"))).toEqual(["final:你好。再见"]);
  });

  // Mutation: hand on what the recognizer says.
  test("are not ended with dots where somebody stopped in a sentence", async () => {
    const w = worker({
      says: [[commit(word("Warte…"))], [commit(word("Ich")), partial(word("komme..."))]],
      last: [commit(word("komme"), word("gleich..."))],
    });
    w.begin();
    await w.ready();
    await w.frames(2);
    await w.finish();
    expect(w.words()).toEqual([
      "partial:Warte",
      "final:Warte…",
      "partial:Ich",
      "partial:Ich komme",
      "final:Ich",
      "partial:komme gleich",
      "final:komme gleich",
      "done:true",
    ]);
  });

  test("that the recognizer never settled are final all the same", async () => {
    const w = worker({ says: [[partial(word("Hallo"))]] });
    w.begin();
    await w.ready();
    await w.frames(1);
    await w.finish();
    expect(w.words().slice(-2)).toEqual(["final:Hallo", "done:true"]);
  });
});

describe("sound", () => {
  test("from before the recognizer was ready is heard first, up to eight seconds of it", async () => {
    const w = worker();
    w.begin();
    w.hear(640);
    w.hear(640);
    await w.ready();
    expect(w.asr.heard).toHaveLength(1280);
    expect(w.asr.heard[0]).toBe(0.5);

    const late = worker();
    late.begin();
    late.hear(8 * 16000);
    late.hear(640);
    await late.ready();
    expect(late.asr.heard).toEqual([]);
    late.hear(640);
    expect(late.asr.heard).toHaveLength(640);
  });

  // WHAT COMES WHILE THE RECOGNIZER IS AT WORK IS HEARD AS ONE PIECE, and its clock
  // then runs faster, so it shows fewer words on the way and catches up.
  // Mutation: keep one pace.
  test("that waits is heard at once, and on a faster clock where much of it does", async () => {
    vi.useFakeTimers({ toFake: ["performance"] });
    try {
      const w = worker();
      w.begin();
      await w.ready();
      const passes = (ms: number) => {
        const from = w.clock();
        vi.advanceTimersByTime(ms);
        return w.clock() - from;
      };
      w.hear();
      expect(passes(1000)).toBeCloseTo(2);
      for (let i = 0; i < 20; i++) w.hear();
      await eventually(() => expect(w.asr.pushes).toEqual([640, 12800]));
      expect(passes(1000)).toBeCloseTo(8);
      await breath();
      w.hear();
      expect(w.asr.pushes).toEqual([640, 12800, 640]);
      expect(passes(1000)).toBeCloseTo(2);
    } finally {
      vi.useRealTimers();
    }
  });

  test("of a session that was cancelled or is another's goes nowhere", async () => {
    const w = worker({ says: [[partial(word("Hallo"))]] });
    w.begin();
    await w.ready();
    w.hear(640, 7);
    w.tell({ id: 1, cancel: true });
    w.hear();
    expect(w.asr.heard).toEqual([]);
    expect(w.asr.calls.at(-1)).toBe("free");
    expect(w.words()).toEqual([]);
  });
});

test("a cancel while the files load starts nothing once they are here", async () => {
  const w = worker();
  w.begin();
  w.tell({ id: 1, cancel: true });
  w.begin(2);
  await w.ready();
  expect(w.said.filter((m) => m.ready).map((m) => m.id)).toEqual([2]);
});

test("a module that breaks ends the session and says so", async () => {
  const w = worker();
  w.begin();
  await w.ready();
  w.asr.exports.tinyasr_session_push = () => {
    throw new WebAssembly.RuntimeError("unreachable");
  };
  w.hear();
  w.hear();
  expect(w.words()).toEqual(["failed:RuntimeError: unreachable"]);
});
