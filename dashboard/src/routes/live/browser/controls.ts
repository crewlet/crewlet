/**
 * A seat's browser's controls as its panel draws them: their code, and where
 * this tab's control of the job shown stands.
 *
 * THEY LOAD WHEREVER THE BROWSER CAN BE TAKEN, for every reader of it: an
 * answer that carries `control` is of a browser whose holder accounts for its
 * hold, and a reader who may only watch is told who has it as well as a reader
 * who may take it. One whose answer carries none loads nothing, and a job this
 * tab takes or holds had them loaded before its take. They are one chunk
 * (`control/index.ts`), asked for here alone; only their types are imported
 * here, which are no bytes, so none of them reaches the entry or the chunk of
 * the screens that draw the panel.
 *
 * ONCE LOADED THEY ARE READ AS THE PANEL RENDERS, never awaited: a panel drawn
 * somewhere else in the render that takes the last one away finds the job's
 * store in it ([keptControl]), whatever its own watch has yet to answer, and
 * counts itself in before the store lets go ([ControlStore.retain]).
 *
 * A LOAD THAT FAILED IS SAID for as long as a panel can say it, then forgotten,
 * as a screen's chunk is (`app/lazyScreen.ts`): the engine updated while the
 * page was open serves others, which a reload fixes, and a request dropped on
 * the way is asked again by a press, or by the next panel that needs it.
 */

import { useEffect, useSyncExternalStore } from "react";

import type { ControlState } from "./control/store.ts";
import type { BrowserWatch } from "./watch.ts";

type Code = typeof import("./control/index.ts");

/** The chunk as this page has it: its code once loaded, and whether the last load failed. */
interface Chunk {
  code: Code | null;
  failed: boolean;
}

const fetchChunk = (): Promise<Code> => import("./control/index.ts");

let fetched = fetchChunk;
let chunk: Chunk = { code: null, failed: false };
/** The load in flight, which one that fails or is replaced stops counting as. */
let loading: Promise<Code> | null = null;
const panels = new Set<() => void>();

function set(next: Chunk): void {
  chunk = next;
  for (const panel of [...panels]) panel();
}

/** Asks for the chunk, unless it is here or on its way. */
function load(): void {
  if (chunk.code !== null || loading !== null) return;
  if (chunk.failed) set({ code: null, failed: false });
  const asked = fetched();
  loading = asked;
  asked.then(
    (code) => {
      if (loading !== asked) return;
      loading = null;
      set({ code, failed: false });
    },
    () => {
      if (loading !== asked) return;
      loading = null;
      set({ code: null, failed: panels.size > 0 });
    },
  );
}

const readChunk = () => chunk;

function watchChunk(panel: () => void): () => void {
  panels.add(panel);
  return () => {
    panels.delete(panel);
    if (panels.size === 0 && chunk.failed) chunk = { code: null, failed: false };
  };
}

/**
 * For a suite that watches the chunk load: it is fetched through load from now
 * on, and nothing of it is kept, until the function returned puts its
 * `import()` back, as `app/lazyScreen.ts`'s chunks are overridden.
 */
export function loadControlsForTest(load: () => Promise<Code>): () => void {
  fetched = load;
  loading = null;
  chunk = { code: null, failed: false };
  return () => {
    fetched = fetchChunk;
    loading = null;
    chunk = { code: null, failed: false };
  };
}

/**
 * The phases a take of this tab's lives in, from its confirm until it is
 * handed back. The panel then offers no way to stop watching, since a hold
 * without its picture is blind.
 */
const HOLDS: Record<ControlState["phase"], boolean> = {
  idle: false,
  confirming: false,
  taking: true,
  held: true,
  suspended: true,
  handing_back: true,
  ended: false,
};

const NO_STORE = { subscribe: () => () => {}, state: () => null };

export interface Controls {
  /** What draws them beside the picture, or null where nothing of them is drawn. */
  Layer: Code["ControlLayer"] | null;
  /** A take of this tab's lives: asked, held, or being handed back. */
  holds: boolean;
  /** Their code did not load, for a browser that can be taken. */
  failed: boolean;
  /** Asks for it again. */
  retry: () => void;
}

/** The controls of the job watch shows: where it can be taken, or where this tab still keeps a store of it. */
export function useControls({ turnId, launchId, answer }: BrowserWatch): Controls {
  const { code, failed } = useSyncExternalStore(watchChunk, readChunk);
  const takeable = answer?.kind === "answer" && answer.answer.control !== null;
  useEffect(() => {
    if (takeable) load();
  }, [takeable]);

  const store = takeable ? code?.controlOf(turnId, launchId) : code?.keptControl(launchId);
  const { subscribe, state: read } = store ?? NO_STORE;
  const state = useSyncExternalStore<ControlState | null>(subscribe, read);
  return {
    Layer: store && code ? code.ControlLayer : null,
    holds: state !== null && HOLDS[state.phase],
    failed: takeable && failed,
    retry: load,
  };
}
