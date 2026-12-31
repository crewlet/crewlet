/**
 * Saying where the company's files are to be: what the form holds, what that
 * comes to as a change of the settings that say it together, and what is no
 * answer at all. Whether the store can be used, the engine judges.
 */

import type { FleetSettings } from "~/contract/nodeSettings.ts";
import { problemWords } from "~/lib/configRefusal.ts";
import { BROKER, FILES_AT } from "~/lib/fleetFiles.ts";
import { isWholeReference } from "~/lib/references.ts";
import { RestError, type ConfigProblem } from "~/protocol/index.ts";

/** The store that is a bucket somewhere else, `config.ObjectBackendS3`. */
export const BUCKET = "s3";

/** What says which bucket and how it is reached, by the last name of each one's setting. */
const TEXTS = [
  "bucket",
  "region",
  "endpoint",
  "prefix",
  "access_key_id",
  "secret_access_key",
] as const;

export type FilesField = (typeof TEXTS)[number];

/** The two that name one of the company's secrets. */
export type FilesKey = "access_key_id" | "secret_access_key";

/** What the form holds. */
export type FilesDraft = Record<FilesField, string> & {
  /** [BROKER] or [BUCKET]. */
  backend: string;
  path_style: boolean;
};

const settingOf = (field: FilesField | "path_style") => `store.objects.s3.${field}`;

/** What the form opens on: what the fleet is told, or else the kind of store that the files are in. */
export function openFiles({ settings, files }: FleetSettings): FilesDraft {
  const told = (path: string) => settings.find((s) => s.path === path)?.fleet?.value ?? null;
  const texts = TEXTS.map((field) => [field, String(told(settingOf(field)) ?? "")] as const);
  return {
    ...(Object.fromEntries(texts) as Record<FilesField, string>),
    backend: String(told(FILES_AT) ?? (files && files.in !== BROKER ? BUCKET : BROKER)),
    path_style: told(settingOf("path_style")) === true,
  };
}

/**
 * What is no answer in it, by its field. A KEY ITSELF IS NEVER SENT: whoever
 * may read these settings would read it.
 */
export function filesWrong(draft: FilesDraft): Partial<Record<FilesField, string>> {
  const wrong: Partial<Record<FilesField, string>> = {};
  if (draft.backend !== BUCKET) return wrong;
  if (!draft.bucket.trim()) wrong.bucket = "Say which bucket.";
  if (!draft.region.trim()) wrong.region = "Say which region it is in.";
  const [id, secret] = [draft.access_key_id.trim(), draft.secret_access_key.trim()];
  if (id !== "" && secret === "") wrong.secret_access_key = "Name this one as well, or neither.";
  if (secret !== "" && id === "") wrong.access_key_id = "Name this one as well, or neither.";
  for (const key of ["access_key_id", "secret_access_key"] as const) {
    if (draft[key].trim() !== "" && !isWholeReference(draft[key].trim())) {
      wrong[key] = "Name a secret here, as ${NAME}, and not the key itself.";
    }
  }
  return wrong;
}

/**
 * What it comes to, by the path of each setting. ALL THAT NAME THE BUCKET ARE
 * SAID, with null for what was left empty: one that stayed from the bucket
 * before would name another store.
 */
export function filesValues(draft: FilesDraft): Record<string, unknown> {
  if (draft.backend !== BUCKET) return { [FILES_AT]: draft.backend };
  const texts = TEXTS.map((field) => [settingOf(field), draft[field].trim() || null] as const);
  return {
    [FILES_AT]: BUCKET,
    ...Object.fromEntries(texts),
    [settingOf("path_style")]: draft.path_style || null,
  };
}

/** What the engine refused of it, by its field. */
export function filesRefused(err: unknown): Partial<Record<FilesField, string>> {
  const problems = err instanceof RestError ? err.body.problems : undefined;
  const refused: Partial<Record<FilesField, string>> = {};
  for (const problem of Array.isArray(problems) ? (problems as ConfigProblem[]) : []) {
    const field = TEXTS.find((name) => settingOf(name) === problem.path);
    const words = problemWords(problem);
    if (field) refused[field] = words.charAt(0).toUpperCase() + words.slice(1);
  }
  return refused;
}
