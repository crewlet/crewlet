// The worker that turns speech into text: TinyASR's WebAssembly module
// (internal/speech), one language pack, and the sound the page hands it. Nothing
// here sends anything: it asks the dashboard's own origin for the recognizer's
// files, and answers the page with words.
//
// A classic script of its own at one address, as the service worker is: the page's
// Trusted Types policy names it, and it is the one file the engine serves with the
// right to compile WebAssembly (`contract/dictation.ts`, internal/api/pagepolicy).
//
// The page says `{ id, files, language }` to begin, `{ sound }` for 16 kHz mono
// samples, `{ finish }` for the last words and `{ cancel }` for none. It is told
// `preparing` (how much is loaded, from 0 to 1, or null where nothing is fetched),
// `ready`, `partial`, `final`, `done` and `failed`, each with the session's id. One
// worker holds one language pack; the page ends it for another (`transport.ts`).

const CACHE = "crewlet-dictation";

// A module of one function that holds a relaxed SIMD instruction: whether this
// browser takes the faster build.
const RELAXED = new Uint8Array([
  0, 97, 115, 109, 1, 0, 0, 0, 1, 5, 1, 96, 0, 1, 123, 3, 2, 1, 0, 10, 15, 1, 13, 0, 65, 1, 253, 15,
  65, 2, 253, 15, 253, 128, 2, 11,
]);

// Sound said while the recognizer loads is heard up to this many samples (8 s), the
// first words of a start from the browser's own copy. Past it the person has been
// told that it is loading, and half a sentence would be worse than none.
const EARLY = 8 * 16000;

// THE RECOGNIZER READS THE OPEN SENTENCE AGAIN for each new word it shows, and by
// the clock it is given spaces that out to fill what time there is: a whole core. So
// its clock runs fast. Twice as fast it takes about half a core and shows new words
// every half a second; past BEHIND of sound waiting (0.6 s), or with somebody waiting
// for the last words, it is to catch up, and shows few on the way.
const PACE = 2;
const PACE_BEHIND = 8;
const BEHIND = 0.6 * 16000;

// How widely the last reading of a sentence searches (its own default), and its
// setting for fewer readings of an open one.
const BEAM = 0;
const LOW_CPU = 1;

const ERROR_BYTES = 512;

let pace = PACE;
let told = 0;
let asked = performance.now();

/** The recognizer's clock, in seconds: it never goes back, whatever its pace. */
function clock() {
  const now = performance.now();
  told += ((now - asked) * pace) / 1000;
  asked = now;
  return told;
}

let model = null;
let session = null;

const say = (message) => self.postMessage(message);

async function store() {
  try {
    return await self.caches.open(CACHE);
  } catch {
    return null;
  }
}

/** One file's bytes, from the browser's store or the node; `heard` is told of each part fetched. */
async function load({ path, size }, kept, heard) {
  const held = await kept?.match(path).catch(() => undefined);
  if (held) return new Uint8Array(await held.arrayBuffer());
  const answer = await fetch(path, { cache: "no-store", credentials: "same-origin" });
  if (!answer.ok) throw new Error(`${path}: ${answer.status}`);
  const bytes = new Uint8Array(size);
  let at = 0;
  const reader = answer.body.getReader();
  for (;;) {
    const { done, value } = await reader.read();
    if (done) break;
    // A longer answer throws here, a shorter one below.
    bytes.set(value, at);
    at += value.length;
    heard(value.length);
  }
  if (at !== size) throw new Error(`${path}: ${at} bytes of ${size}`);
  // A full disk keeps nothing: the language is loaded again next time.
  await kept?.put(path, new Response(bytes)).catch(() => undefined);
  return bytes;
}

const unpack = async (bytes) =>
  new Uint8Array(
    await new Response(
      new Blob([bytes]).stream().pipeThrough(new DecompressionStream("gzip")),
    ).arrayBuffer(),
  );

/** The module with its strings and buffers, and the language pack loaded into it. */
async function open(files, preparing) {
  const module = WebAssembly.validate(RELAXED) ? files.relaxed_module : files.module;
  const wanted = [module, files.voice_detector, files.pack];
  const kept = await store();
  const missing = [];
  for (const file of wanted) {
    if (!(await kept?.match(file.path).catch(() => undefined))) missing.push(file);
  }
  const total = missing.reduce((sum, file) => sum + file.size, 0);
  let done = 0;
  preparing(total > 0 ? 0 : null);
  const heard = (bytes) => {
    const before = Math.floor((done * 100) / total);
    done += bytes;
    if (Math.floor((done * 100) / total) > before) preparing(done / total);
  };
  // THE MODULE FIRST: a browser that can't run it is found out before it loads a pack.
  const { instance } = await WebAssembly.instantiate(await load(module, kept, heard), {
    env: { now: clock },
  });
  const [detector, pack] = await Promise.all(
    [files.voice_detector, files.pack].map(async (file) => unpack(await load(file, kept, heard))),
  );
  const x = instance.exports;
  // READ AGAIN EACH TIME: the memory's buffer is another one after it has grown.
  const memory = () => new Uint8Array(x.memory.buffer);
  const put = (bytes) => {
    const at = x.tinyasr_alloc(bytes.length);
    memory().set(bytes, at);
    return at;
  };
  const text = (at) => {
    const all = memory();
    return new TextDecoder().decode(all.slice(at, all.indexOf(0, at)));
  };
  const error = x.tinyasr_alloc(ERROR_BYTES);
  const [packAt, detectorAt] = [put(pack), put(detector)];
  const asr = x.tinyasr_load(packAt, pack.length, detectorAt, detector.length, error, ERROR_BYTES);
  // It made copies of its own.
  x.tinyasr_dealloc(packAt, pack.length);
  x.tinyasr_dealloc(detectorAt, detector.length);
  if (!asr) throw new Error(text(error));
  let sound = { at: 0, samples: 0 };
  return {
    start(language) {
      const code = new TextEncoder().encode(`${language}\0`);
      const at = put(code);
      const of = x.tinyasr_session_new(
        asr,
        at,
        x.tinyasr_clock(),
        BEAM,
        LOW_CPU,
        error,
        ERROR_BYTES,
      );
      x.tinyasr_dealloc(at, code.length);
      if (!of) throw new Error(text(error));
      return of;
    },
    push(of, samples) {
      if (samples.length > sound.samples) {
        if (sound.at) x.tinyasr_dealloc(sound.at, sound.samples * 4);
        sound = { at: x.tinyasr_alloc(samples.length * 4), samples: samples.length };
      }
      new Float32Array(x.memory.buffer, sound.at, samples.length).set(samples);
      return JSON.parse(text(x.tinyasr_session_push(of, sound.at, samples.length)));
    },
    finish: (of) => JSON.parse(text(x.tinyasr_session_finish(of))),
    free: (of) => x.tinyasr_session_free(of),
  };
}

const joined = (words) =>
  words.map((word, i) => (i > 0 && !word.join ? " " : "") + word.text).join("");

/** The recognizer ends a sentence it was stopped in with "...", which nobody said. */
const unfinished = (text) => text.replace(/\s*(\.\.\.|…)$/, "");

/**
 * The words of one session, as the kit takes them: a `final` is joined to the one
 * before it with a space. So what the recognizer has settled is held until a word
 * that stands apart follows it. Chinese and Japanese have none, and come as one
 * `final` at the end.
 */
function words(id) {
  let settled = [];
  let open = [];
  let shown = "";
  const show = (next) => {
    open = next;
    const now = unfinished(joined([...settled, ...open]));
    if (now !== shown) say({ id, partial: now });
    shown = now;
  };
  const settle = (last) => {
    const text = last ? unfinished(joined(settled)) : joined(settled);
    if (text) say({ id, final: text });
    settled = [];
    shown = "";
  };
  return {
    take(events) {
      for (const event of events) {
        if (event.type === "commit") {
          if (event.words.length > 0 && !event.words[0].join) settle();
          settled.push(...event.words);
          show([]);
        } else if (event.type === "partial") show([...event.open, ...event.tail]);
      }
    },
    // The last words are final whether or not the recognizer settled them.
    end() {
      settled.push(...open);
      settle(true);
    },
  };
}

function end() {
  if (session?.of) model.free(session.of);
  session = null;
}

/** Runs one step of a session, and ends it where the step breaks. */
function step(id, run) {
  try {
    run();
  } catch (error) {
    session = null;
    say({ id, failed: String(error) });
  }
}

async function begin({ id, files, language }) {
  end();
  const mine = { id, of: 0, queue: [], early: 0, finishing: false, busy: false, words: words(id) };
  session = mine;
  try {
    model ??= await open(files, (preparing) => say({ id, preparing }));
  } catch (error) {
    if (session === mine) session = null;
    say({ id, failed: String(error) });
    return;
  }
  if (session !== mine) return;
  step(id, () => {
    mine.of = model.start(language);
    say({ id, ready: true });
  });
  void work(mine);
}

/** Everything that waits, as one piece. */
function waiting(mine) {
  const all = new Float32Array(mine.queue.reduce((sum, part) => sum + part.length, 0));
  let at = 0;
  for (const part of mine.queue) {
    all.set(part, at);
    at += part.length;
  }
  mine.queue = [];
  return all;
}

const turn = new MessageChannel();

/** Lets the messages that came meanwhile in, so sound that waits is seen to wait. */
const breathe = () =>
  new Promise((resolve) => {
    turn.port1.onmessage = resolve;
    turn.port2.postMessage(null);
  });

/** Hears what waits until nothing does, and then ends where that was asked for. */
async function work(mine) {
  if (mine.busy) return;
  mine.busy = true;
  while (session === mine && mine.queue.length > 0) {
    step(mine.id, () => {
      const sound = waiting(mine);
      pace = mine.finishing || sound.length > BEHIND ? PACE_BEHIND : PACE;
      mine.words.take(model.push(mine.of, sound));
    });
    await breathe();
  }
  mine.busy = false;
  if (session === mine && mine.finishing) step(mine.id, () => finish(mine));
}

function finish(mine) {
  mine.words.take(model.finish(mine.of));
  mine.words.end();
  end();
  say({ id: mine.id, done: true });
}

self.onmessage = ({ data }) => {
  if (data.files) return void begin(data);
  const mine = session;
  if (!mine || mine.id !== data.id) return;
  if (data.cancel) return end();
  if (data.sound) {
    const samples = new Float32Array(data.sound);
    if (!mine.of) mine.early += samples.length;
    if (!mine.of && mine.early > EARLY) mine.queue = [];
    else mine.queue.push(samples);
  }
  if (data.finish) mine.finishing = true;
  if (mine.of) void work(mine);
};
