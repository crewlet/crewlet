/**
 * THE BENCHMARKS, which `npm run bench` runs: the suite's own config, with a
 * benchmark's case bound in place of a suite case's.
 */
import { mergeConfig } from "vite";
import { defineConfig } from "vitest/config";
import suite from "./vitest.config.ts";
import { BENCH_CASE_BOUND_MS } from "./src/test/bounds.ts";

export default mergeConfig(
  suite,
  defineConfig({
    test: {
      // A BENCHMARK'S BOUND (`src/test/bounds.ts`), not `vitest bench`'s floor
      // of 60 s, which nobody here sized: a bench takes its count of runs
      // however long each takes, and the longest ran past it on a loaded
      // machine.
      testTimeout: BENCH_CASE_BOUND_MS,
    },
  }),
);
