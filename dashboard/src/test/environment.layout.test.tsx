/**
 * THE LAYOUT SUITES' BOUNDS are the suite's (`bounds.ts`), held here as
 * `environment.test.tsx` holds them for the jsdom suites, rather than browser
 * mode's own, which nobody here sized.
 */
import { beforeEach, describe, expect, test, TestRunner } from "vitest";
import { CASE_BOUND_MS, HOOK_BOUND_MS, WAIT_BOUND_MS } from "./bounds.ts";

describe("the bounds", () => {
  // A hook registered with no bound of its own, so the runner records the
  // suite's: what the case below reads.
  beforeEach(() => {});

  test("a layout case and hook get the bounds the suite sized, a wait well inside the case", ({
    task,
  }) => {
    expect(task.timeout).toBe(CASE_BOUND_MS);
    // Read where the runner stamps it, as `environment.test.tsx` says.
    const [hook] = TestRunner.getSuiteHooks(task.suite!).beforeEach;
    expect((hook as unknown as Record<symbol, unknown>)[Symbol.for("VITEST_CLEANUP_TIMEOUT")]).toBe(
      HOOK_BOUND_MS,
    );
    // A hung wait fails as itself, at the wait's bound, before the case's
    // bound overtakes it in the runner's words; and a case holds several.
    expect(3 * WAIT_BOUND_MS).toBeLessThanOrEqual(CASE_BOUND_MS);
  });
});
