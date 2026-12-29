/**
 * Waiting for an installed module's program that has not begun on the node that
 * answers: each node compiles it once, which takes some seconds, and whoever waits
 * for it has it compiled next.
 */
import { RestError } from "~/protocol/index.ts";
import { retryAfterMs } from "~/protocol/retry.ts";

/** How the engine says so (`httpjson.CodeModuleNotReady`). */
const NOT_READY = "module_not_ready";

/**
 * Ask `ask` until the program can answer it, and no longer than `wanted` says that
 * somebody waits: it is called each time there is no answer yet, for the screen to
 * say what it waits for. Every other refusal is `ask`'s own.
 */
export async function untilReady<T>(ask: () => Promise<T>, wanted: () => boolean): Promise<T> {
  for (;;) {
    try {
      return await ask();
    } catch (err) {
      const again =
        err instanceof RestError && err.code === NOT_READY && err.retryHint !== null
          ? retryAfterMs(err.retryHint)
          : null;
      if (again === null || !wanted()) throw err;
      await new Promise((resolve) => setTimeout(resolve, again));
      if (!wanted()) throw err;
    }
  }
}
