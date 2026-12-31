/**
 * Where the company's files are, as a person reads it.
 *
 * ONE THING, which several settings of the whole fleet say together: no one of
 * them moves a file by itself, so they have one row between them. The same is
 * said by `crewlet fleet settings`, from the same answer.
 */

import type { FilesSaid } from "~/contract/nodeSettings.ts";
import type { FleetSettingStanding } from "~/lib/fleetSettings.ts";
import { fmtBytes, fmtMinute, plural } from "~/lib/format.ts";
import { andList } from "~/lib/words.ts";

/** The first of those settings, by which a link names them all. */
export const FILES_AT = "store.objects.backend";

/** Whether the setting at `path` is one of them, `config.OfFiles`. The room on the broker is a setting of its own. */
export function ofFiles(path: string): boolean {
  return path.startsWith("store.objects.") && path !== "store.objects.nats_max_bytes";
}

/** The store that is a bucket of the fleet's own broker. */
export const BROKER = "nats";
const BUCKET = "s3:";

/**
 * The store, in words: the fleet's own bucket, or the S3 bucket the identity
 * names.
 */
export function backendSummary(backend: string): string {
  // REPLICATED LIKE THE STREAM: the bucket is a stream of the fleet's broker,
  // kept in as many copies as every other one (`stream.replicas`). Named by
  // what it does for the reader, never by the broker it is built on; the key
  // that sets it is behind the row's copy control.
  if (backend === BROKER) return "Inside the fleet, copied like the rest of its data";
  if (backend.startsWith(BUCKET)) return `S3 bucket ${backend.slice(BUCKET.length)}`;
  // A store a newer engine names: shown as it is rather than guessed at.
  return backend;
}

/** The store as a sentence names it. */
function called(backend: string): string {
  return backend === BROKER ? "the fleet’s own store" : backendSummary(backend);
}

/** What they left in the fleet's own store, which is deleted a day after all of them went elsewhere. */
function leftBehind({ bytes, from, waits }: NonNullable<FilesSaid["emptying"]>): string {
  const what = `what they left in ${called(BROKER)} (${fmtBytes(bytes)})`;
  return waits === ""
    ? `${what} is deleted after ${fmtMinute(from)}`
    : `${what} stays for now: ${waits}`;
}

/** How they stand: the store that new ones go into, and beside it what there is to say of the others. */
export function filesStanding(files: FilesSaid | null): FleetSettingStanding {
  if (!files?.in) return { value: "Not known yet", far: "", stuck: false };
  const { count, emptying, given_up, goes_by, met, next, pass, waits } = files;
  const lost = pass?.lost.count ?? 0;
  let far = "";
  if (next !== "") {
    far = `to go to ${called(next)} once every node can use it`;
  } else if (files.also.length > 0) {
    far = "the older files are copied there";
    if (given_up.length > 0) {
      far += ` but for what ${andList(given_up.map(called))} doesn’t give back`;
    }
    if (pass && count) {
      // A WALK BEGINS ANEW once no node puts anything elsewhere, so this says how far that is and
      // never how many have come.
      const through = pass.held.files + pass.copied.files + pass.damaged.count + pass.failed.count;
      const of = Math.max(count.files, through);
      far += `, and about ${through.toLocaleString()} of ${plural(of, "file")} looked at`;
    }
  } else {
    const left: string[] = [];
    if (lost > 0) left.push(`no store had ${plural(lost, "file")} any more`);
    if (met && emptying) left.push(leftBehind(emptying));
    far = left.join(", and ");
  }
  if (waits !== "") far = far === "" ? waits : `${far}: ${waits}`;
  return { value: backendSummary(files.in), far, stuck: lost > 0 || (waits !== "" && !goes_by) };
}
