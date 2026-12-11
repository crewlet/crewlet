/**
 * The company's exports as Settings › Export reads them: `GET /exports`,
 * `api.ExportsAnswer` in the engine.
 */

import { rest } from "~/protocol/index.ts";

export type ExportState = "building" | "ready" | "failed" | "expired";

export interface ExportRow {
  id: string;
  state: ExportState;
  failure?: string;
  requested_at: string;
  ended_at?: string;
  expires_at?: string;
  size_bytes: number;
  /** Whether the reader asked for it. */
  yours: boolean;
  /** The link, to its asker alone, where the deployment mails none. */
  link?: string;
}

export interface ExportsAnswer {
  exports: ExportRow[];
  /** Whether a ready export's link is mailed to whoever asked. */
  mailed: boolean;
}

export const EXPORT_STATE_WORDS: Record<ExportState, string> = {
  building: "Being built",
  ready: "Ready",
  failed: "Failed",
  expired: "Expired",
};

/** Why an export failed, in the engine's own word (`companyexport.Failure*`). */
export const FAILURE_WORDS: Partial<Record<string, string>> = {
  too_large: "larger than an export may be",
  node_lost: "every node building it stopped",
  timed_out: "not built in time",
  build_failed: "the build failed",
  no_room: "the file store has no room for it",
  lost: "its file store no longer holds it",
};

export async function readExports(signal: AbortSignal): Promise<ExportsAnswer> {
  const body = (await rest.get("/exports", signal)) as Partial<ExportsAnswer>;
  return { exports: body.exports ?? [], mailed: body.mailed === true };
}
