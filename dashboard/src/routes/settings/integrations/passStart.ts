import { calledAuthor } from "~/lib/attribution.ts";
import type { SetupRun } from "~/protocol/types.ts";

/** What each cause of a pass is called (`setup.Cause`). */
const ACTS: Readonly<Record<string, string>> = {
  provision: "Provisioning",
  check: "Check now",
  save: "After a save",
  access: "An agent’s access",
  loop: "By itself",
};

/**
 * Who started a pass, and by what: the person, or Crewlet, whose loop runs
 * passes on a schedule and as soon as something changed. A cause this build
 * doesn't know is given in the engine's own word.
 */
export function startedBy(run: SetupRun): { who: string; act: string } {
  const cause = run.cause ?? "";
  const who = cause === "loop" ? "Crewlet" : calledAuthor(run.by ?? "");
  return { who, act: ACTS[cause] ?? cause.replace(/_/g, " ") };
}
