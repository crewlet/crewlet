/**
 * Why a take of a seat's harness memory left a file, or an entry of one, out, in a reader's words:
 * shared by a run's rail (what its take left out) and the seat's Memory tab
 * (what the set's takes left out, kept on the log).
 */

import type { HarnessLeftOutWhy } from "~/contract/harnessMemory.ts";
import { fmtBytes } from "~/lib/format.ts";

/** Each reason this build knows, in words. */
export const LEFT_OUT_WHY: Record<HarnessLeftOutWhy, string> = {
  too_large: "past the size a file may be",
  not_text: "not text",
  bad_path: "a path the memory cannot hold",
  over_set: "past what the seat's memory holds",
  no_room: "the object store had no room",
  delivered: "the launch's, the box's setup's or its harness's own, never kept as the seat's",
  unbased: "its box no longer said what it was given",
  unapplied: "it could not be applied and will not be, so the stored copy stands",
  pending: "waiting for a data node that can apply it",
  still_running: "the harness was still running when it was read",
  unkeyed:
    "its harness names it after the box's path in a way not measured for that path or for the harness's release",
  other_key: "its harness kept it for another working directory, not the box's",
  in_checkout: "in a repository's checkout, or leading to one, which keeps it",
  never_carried:
    "its harness's own state or configuration, or what a program fetched there (a node_modules folder), never carried with the seat",
  holds_secret:
    "it holds a secret, and would not work with the secret taken out, so none of it is kept",
  overrules_launch:
    "it would decide how the seat's runs are started, such as their model, sign-in or own tools, so none is given it",
  invalid: "its harness cannot read it, or would not start with it",
  same_name:
    "it has the name of another the seat's runs have, and its harness starts with no two of one name, so no run is given it while the other is there",
  setup_unknown:
    "shared with the box's setup, and what that left there could not be listed, so none of the seat's files were put there or taken from there; a new box gets them again, unless its setup leaves the same there",
  unlisted:
    "could not be read whole: too much in it, a file in its directory's place, or a link or a directory that did not open",
  evicted:
    "the oldest of the files its harness never loads, or can write again from its database, dropped for a newer file",
  outside_home:
    "a setting or a link keeps it outside the box's home, which the seat's memory does not hold",
  holds_harness_files:
    "it lies at or around, or leads to, the harness's own files or another directory the seat carries",
  place_unchecked:
    "its harness did not say where it kept it, so it was taken where the box placed it",
  held_by_seat:
    "the run changed it where its harness kept the memory, which the launch had not restored to, so the seat's version stands",
  place_untimed:
    "the box has no stat, so the run's notes where its harness kept them could not be told from the box's own",
  place_unusable:
    "its directory lies outside the box's home, is a link, lies below a file, or could not be emptied or made, so the launch did not restore it there",
  store_refused:
    "a database that could not be rebuilt without the run's secrets, or had no room to be, so the seat's stored copy stands",
  not_restored:
    "a database the launch could not write into the box, so the seat's stored copy stands",
  changed_meanwhile:
    "another run or a person changed or deleted it, or wrote the index line that names it, first, so this run's change to it is not kept",
  removal_held:
    "the run removed it, or text from it, while another file it changed was not kept, so the stored copy stands",
  state_file:
    "its harness's own state, with no note's text in it, whose change was not kept, so the stored copy stands",
  rebuilt:
    "its harness writes it again from the database kept with it, so the stored copy stands until then",
  untaken: "it was not taken out of the box, so what the run changed there is not kept",
  unanswered:
    "nothing answered whether what its harness left of its database may be kept, so the seat's stored copy stands",
  unmerged_evicted:
    "an earlier run's text that was not merged yet, the oldest kept, dropped for a newer one",
  changed_unkept:
    "another run or a person changed or deleted it first, and there was no room to keep this run's text beside it, so that text is lost",
};

/** Why a file, or an entry of one, was left out, in words, or as it came where a
 *  newer build named it, led by its size where the engine sent one. */
export function leftOutWords(file: { why: string; size: number | null }): string {
  const words = (LEFT_OUT_WHY as Record<string, string>)[file.why] ?? file.why;
  return file.size ? `${fmtBytes(file.size)}, ${words}` : words;
}
