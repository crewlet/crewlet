// @vitest-environment node
/**
 * A BENCHMARK'S CASE BOUND is the one `bounds.ts` sized for a bench, held here
 * as `environment.layout.test.tsx` holds the layout suites', rather than
 * `vitest bench`'s floor of 60 s, which nobody here sized. No gate runs a
 * benchmark, so this runs with them: `npm run bench`.
 */
import { expect, test } from "vitest";
import { BENCH_CASE_BOUND_MS } from "./bounds.ts";

test("a benchmark's case gets the bound sized for a bench", ({ task }) => {
  expect(task.timeout).toBe(BENCH_CASE_BOUND_MS);
});
