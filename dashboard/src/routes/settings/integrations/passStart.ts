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
 * Who started a pass, and by what: the person, by the name `seat` has for them
 * on the chart, or Crewlet, whose loop runs passes on a schedule and as soon as
 * something changed. A cause this build doesn't know is given in the engine's
 * own word.
 */
export function startedBy(
  run: SetupRun,
  seat: (handle: string) => { name: string },
): { who: string; act: string } {
  const cause = run.cause ?? "";
  const who = cause === "loop" ? "Crewlet" : seat(calledAuthor(run.by ?? "")).name;
  return { who, act: ACTS[cause] ?? cause.replace(/_/g, " ") };
}
