/**
 * The settings that the whole fleet has one value of, as a person reads them:
 * what each is to be, and how far the fleet has come to it.
 *
 * THE SAME IS SAID by `crewlet fleet settings`, from the same answer.
 */

import type { FleetSettingSaid } from "~/contract/nodeSettings.ts";
import { plural } from "~/lib/format.ts";
import { settingWords } from "~/lib/nodeSettings.ts";

/** How one of them stands, in words. */
export interface FleetSettingStanding {
  /** What it is to be, or where nobody set it, what it is. */
  value: string;
  /** What there is to say beside that, "" for nothing: how far the fleet is, and what it waits for. */
  far: string;
  /** Something keeps the fleet from it that may need somebody. */
  stuck: boolean;
}

export function fleetSettingStanding(path: string, at: FleetSettingSaid): FleetSettingStanding {
  const { streams, done, waits } = at;
  const say = (value: string, far = "", stuck = false) => ({ value, far, stuck });
  const some = `${done.toLocaleString()} of ${plural(streams, "stream")}`;
  if (at.value === null) {
    if (at.looked && streams === 0) return say("No stream has it");
    if (at.is === null) return say("Not known yet");
    return say(settingWords(path, at.is), done < streams ? `in ${some}, more in the others` : "");
  }
  const value = settingWords(path, at.value);
  if (at.met) return say(value, at.looked && streams === 0 ? "no stream has it yet" : "");
  // NO NODE HAS BEGUN WITH IT, and the engine says which would: that is no trouble yet.
  if (at.since === null) return say(value, waits || "on its way");
  const have = `${some} ${done === 1 ? "has" : "have"} it`;
  if (waits === "") {
    if (streams > 1) return say(value, `on its way: ${have}`);
    return say(
      value,
      at.is === null ? "on its way" : `on its way from ${settingWords(path, at.is)}`,
    );
  }
  const still = at.is === null ? "not yet" : `still ${settingWords(path, at.is)}`;
  return say(value, `${streams > 1 ? have : still}: ${waits}`, !at.holds_more);
}

/** Whether `at` moves by itself just now, so that it is worth looking at again in a moment. */
export function onItsWay(at: FleetSettingSaid): boolean {
  return !at.met && (at.since === null || at.waits === "");
}
