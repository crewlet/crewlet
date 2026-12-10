/**
 * The dashboard's one path onto the company document: `/config`.
 *
 * A change to the COMPANY — a seat, a budget ceiling, an MCP server, a model —
 * is a new configuration revision, not an act: it is validated whole, stored,
 * and activated by the fleet at a new epoch. So it does not go through
 * `protocol/act.ts`, and every screen that makes one goes through here:
 *
 *  - [getConfig] reads the active document and the entity tag that names its
 *    revision, for a press, and [readConfig] the same for a screen that draws
 *    it (a dialog opening on it, a section);
 *  - [dryRunPatch] validates a merge patch against that revision and stores
 *    nothing;
 *  - [savePatch] stores it, carrying the audit `_summary` every revision needs;
 *  - [getEntity] reads one addressable entity (a seat, a unit, a provider, an
 *    MCP server) with the tag of its revision, [readEntity] the same for a
 *    screen, [dryRunEntity] checks a replacement of it, and [putEntity]
 *    stores one — each with the same validation of the whole document behind
 *    it;
 *  - [dryRunCreate] and [createEntity] ADD an MCP server or a provider: the
 *    same PUT at the new entity's own address, create-only;
 *  - [readConfigText], [dryRunDocument] and [saveDocument] read, check and
 *    replace the WHOLE document as the YAML a person edits;
 *  - [reloadConfig] re-publishes the active document unchanged and
 *    [revertRevision] re-activates an earlier one, each as a new revision.
 *
 * EVERY WRITE STATES THE REVISION IT EDITED (`If-Match`), so a colleague's
 * save in between is a `conflict` to re-read rather than an overwrite. And
 * every answer is a VALUE — a success, or one of the refusals
 * `configAnswer.ts` reads — never a throw, except the caller's own abort.
 *
 * A SCREEN'S READ (`read…`) WAITS OUT A WAIT THE ENGINE NAMED on a `503`
 * refusing it and reads again ([answerThroughWaits]), as the REST loader asks
 * again, so no screen draws such a refusal as its answer. A press's (`get…`)
 * is made once: its refusal is the press's to say, and the person's to
 * press again on.
 *
 * `configTransport` is the same requests at their lowest level, for the org
 * builder, whose model builds its own requests and settles its own unknown
 * saves (`routes/org/builder/model/`); the builder's own read of the document
 * it draws goes through [answerThroughWaits] as a screen's does.
 */

import {
  classifyConfigRefusal,
  engineWrote,
  type ConfigAnswer,
  type ConfigRefusal,
} from "./configAnswer.ts";
import {
  isAbort,
  pathSegment,
  rest,
  RestError,
  waitOut,
  type QueryValue,
  type RequestOptions,
  type RestResponse,
  type SetTimer,
} from "./rest.ts";
import { retryAfterMs } from "./retry.ts";
import type { CompanyDocument, ConfigWarning, Derived } from "./types.ts";

/**
 * Runs one REST call and resolves with the answer, refusal or not. An abort
 * rejects, because a superseded request is not an engine that answered.
 */
export async function answerOf(call: Promise<RestResponse>): Promise<ConfigAnswer> {
  try {
    const { status, body, etag, marked } = await call;
    return { status, body, etag, fromEngine: marked };
  } catch (err) {
    if (isAbort(err)) throw err;
    if (err instanceof RestError) {
      return {
        status: err.status,
        body: err.body,
        etag: null,
        fromEngine: err.marked,
        unread: err.unread,
        retryHint: err.retryHint,
      };
    }
    // NOTHING CAME BACK, which status 0 says: no code, the engine's to write.
    return {
      status: 0,
      body: { detail: err instanceof Error ? err.message : "The engine could not be reached." },
      etag: null,
      fromEngine: false,
    };
  }
}

/**
 * One request as a caller built it: a whole-document write or dry run to
 * `/config`, or — the org builder's lead mode — a read, write or dry run of
 * one unit at its own path.
 */
export interface ConfigWriteRequest {
  readonly method: "GET" | "PUT" | "PATCH";
  readonly path: string;
  readonly query: Readonly<Record<string, QueryValue>>;
  readonly contentType: string;
  readonly headers: Readonly<Record<string, string>>;
  /** Absent on a read. */
  readonly body?: unknown;
}

/**
 * The configuration requests at their lowest level. Every method RESOLVES
 * with the answer, refusals included, and rejects only on an abort.
 */
export const configTransport = {
  send: (request: ConfigWriteRequest, signal: AbortSignal): Promise<ConfigAnswer> =>
    answerOf(
      rest.request(request.method, request.path, {
        query: request.query,
        ...(request.method === "GET" ? {} : { contentType: request.contentType }),
        headers: request.headers,
        ...(request.body === undefined ? {} : { body: request.body }),
        signal,
      }),
    ),
  /** `GET /config`. Its entity tag names the active revision. */
  current: (signal?: AbortSignal): Promise<ConfigAnswer> =>
    answerOf(rest.request("GET", "/config", signal ? { signal } : {})),
  /** `GET /config/revisions/{id}`. */
  revision: (id: string, signal: AbortSignal): Promise<ConfigAnswer> =>
    answerOf(rest.request("GET", `/config/revisions/${pathSegment(id)}`, { signal })),
};

/** The active document, or why there is none to read. */
export type ConfigRead =
  | {
      readonly kind: "document";
      readonly document: CompanyDocument;
      /** The entity tag, verbatim, to hand back as `If-Match`. */
      readonly etag: string;
    }
  /** No company has been configured yet. */
  | { readonly kind: "none" }
  | ConfigRefusal;

/** What a write or a dry run came to. */
export type ConfigWriteOutcome =
  | ConfigCheckOutcome
  /**
   * A save of part of the document ([savePatch], [putEntity]) that left it
   * exactly as it was (`UnchangedResult`): nothing stored or activated, and
   * `revisionId` is the revision that already says it.
   */
  | {
      readonly kind: "unchanged";
      readonly revisionId: string;
      readonly warnings: readonly ConfigWarning[];
      readonly derived: Derived | null;
    };

/**
 * What a check or a write of the WHOLE document answers: never "unchanged",
 * which only a write of part of it is answered with (`writeUnchanged` in the
 * engine). A whole document sent back as it stands is published again, as a
 * reload is.
 */
export type ConfigCheckOutcome =
  /** A dry run: valid against `baseRevisionId`, stored nowhere. */
  | {
      readonly kind: "valid";
      readonly baseRevisionId: string;
      readonly warnings: readonly ConfigWarning[];
      readonly derived: Derived | null;
    }
  /** A save: stored as `revisionId` and activated at `epoch`. */
  | {
      readonly kind: "saved";
      readonly revisionId: string;
      readonly epoch: number;
      readonly warnings: readonly ConfigWarning[];
      readonly derived: Derived | null;
    }
  | ConfigRefusal;

/**
 * `read`, made again after the wait the engine named on a `503` refusing it
 * ([ConfigAnswer.retryHint], read by `retryAfterMs`), as often as it names
 * one: `readThroughWaits` for a read whose refusal is an answer, for a screen
 * that draws what it reads. The wait runs on `setTimer` ([waitOut]), the
 * browser's timer unless the reader keeps a clock of its own; `signal` ends a
 * wait as it ends a read, rejecting as an abort.
 */
export async function answerThroughWaits(
  read: (signal: AbortSignal) => Promise<ConfigAnswer>,
  signal: AbortSignal,
  setTimer?: SetTimer,
): Promise<ConfigAnswer> {
  for (;;) {
    const answer = await read(signal);
    const hint = answer.retryHint ?? null;
    const wait = hint === null ? null : retryAfterMs(hint);
    if (wait === null) return answer;
    await waitOut(wait, signal, setTimer);
  }
}

/** A GET of `path` for a screen that draws what it reads ([answerThroughWaits]). */
function screenRead(
  path: string,
  options: Omit<RequestOptions, "signal">,
  signal: AbortSignal,
): Promise<ConfigAnswer> {
  return answerThroughWaits(
    (s) => answerOf(rest.request("GET", path, { ...options, signal: s })),
    signal,
  );
}

/** Read the active company document and the tag naming its revision, for a press. */
export async function getConfig(signal?: AbortSignal): Promise<ConfigRead> {
  return documentOf(await configTransport.current(signal));
}

/** [getConfig] for a screen that draws the document ([screenRead]). */
export async function readConfig(signal: AbortSignal): Promise<ConfigRead> {
  return documentOf(await screenRead("/config", {}, signal));
}

/** What a read of the document answered. */
function documentOf(answer: ConfigAnswer): ConfigRead {
  if (answer.status === 200 && isRecord(answer.body) && answer.etag) {
    return {
      kind: "document",
      document: answer.body as unknown as CompanyDocument,
      etag: answer.etag,
    };
  }
  if (answer.status === 404 && engineWrote(answer)) return { kind: "none" };
  if (answer.status >= 200 && answer.status < 300) {
    // A SUCCESS WITH NO TAG is one no write can be conditional on, and a
    // write that is not conditional is an overwrite of whatever landed
    // in between. Read as a refusal of the request rather than a document.
    return {
      kind: "problems",
      problems: [
        {
          path: "",
          segments: null,
          kind: "invalid",
          message: "The engine answered the configuration without naming its revision.",
        },
      ],
      derived: null,
      code: "",
      hint: "",
    };
  }
  return classifyConfigRefusal(answer);
}

/** Validate a merge patch against the revision `etag` names. Stores nothing. */
export async function dryRunPatch(
  patch: Record<string, unknown>,
  etag: string,
  signal: AbortSignal,
): Promise<ConfigCheckOutcome> {
  // A check carries no summary: a dry run stores nothing, so there is nothing
  // to attribute, and the engine does not ask for one.
  return outcomeOf(
    await configTransport.send(
      {
        method: "PATCH",
        path: "/config",
        query: { dry_run: "true" },
        contentType: "application/merge-patch+json",
        headers: { "If-Match": etag },
        body: patch,
      },
      signal,
    ),
  );
}

/** Store a merge patch onto the revision `etag` names, with its audit summary. */
export async function savePatch(
  patch: Record<string, unknown>,
  etag: string,
  summary: string,
  signal: AbortSignal,
): Promise<ConfigWriteOutcome> {
  return outcomeOf(
    await configTransport.send(
      {
        method: "PATCH",
        path: "/config",
        query: {},
        contentType: "application/merge-patch+json",
        headers: { "If-Match": etag },
        body: { ...patch, _summary: summary },
      },
      signal,
    ),
    "partial",
  );
}

/** The collections `PUT /config/{kind}/{id}` addresses (`contract/config.ts` holds the list). */
export type EntityPath = "roles" | "units" | "llm-providers" | "llm-fleets" | "mcp-servers";

/** One entity of the active revision, or why there is none to read. */
export type EntityRead =
  | {
      readonly kind: "entity";
      /** The entity itself, redacted — the body the write takes back. */
      readonly entity: Record<string, unknown>;
      /**
       * THE ENTITY'S OWN TAG, as its GET answers it: the precondition a write
       * of this entity (a replacement, a removal) takes back. Not the
       * document's: a removal sent the document's tag and was refused 412 for
       * every model, since the engine decides it on the entry it removes.
       */
      readonly etag: string;
    }
  /** Nothing in the active revision carries this id, or nothing is active. */
  | { readonly kind: "missing" }
  | ConfigRefusal;

/**
 * Read one entity of the active revision, with its own tag, for a press: the
 * pair [putEntity], [dryRunEntity] and a removal take back.
 */
export async function getEntity(
  kind: EntityPath,
  id: string,
  signal: AbortSignal,
): Promise<EntityRead> {
  return entityOf(
    await answerOf(
      rest.request("GET", `/config/${pathSegment(kind)}/${pathSegment(id)}`, { signal }),
    ),
  );
}

/** [getEntity] for a screen that draws the entity ([screenRead]). */
export async function readEntity(
  kind: EntityPath,
  id: string,
  signal: AbortSignal,
): Promise<EntityRead> {
  return entityOf(await screenRead(`/config/${pathSegment(kind)}/${pathSegment(id)}`, {}, signal));
}

/** What a read of an entity answered. */
function entityOf(answer: ConfigAnswer): EntityRead {
  if (answer.status === 200 && isRecord(answer.body) && answer.etag) {
    return { kind: "entity", entity: answer.body, etag: answer.etag };
  }
  if (answer.status === 404 && engineWrote(answer)) return { kind: "missing" };
  if (answer.status >= 200 && answer.status < 300) {
    // The same reading as [documentOf]'s: a success no write can be
    // conditional on is refused rather than taken as the entity.
    return {
      kind: "problems",
      problems: [
        {
          path: "",
          segments: null,
          kind: "invalid",
          message: "The engine answered the entity without naming its revision.",
        },
      ],
      derived: null,
      code: "",
      hint: "",
    };
  }
  return classifyConfigRefusal(answer);
}

/**
 * Validate a replacement of one entity against the revision `etag` names —
 * the whole company, as [putEntity] would store it. Stores nothing, and
 * carries no summary for the reason [dryRunPatch] gives.
 */
export async function dryRunEntity(
  kind: EntityPath,
  id: string,
  entity: Record<string, unknown>,
  etag: string,
  signal: AbortSignal,
): Promise<ConfigCheckOutcome> {
  return outcomeOf(
    await answerOf(
      rest.request("PUT", `/config/${pathSegment(kind)}/${pathSegment(id)}`, {
        query: { dry_run: "true" },
        headers: { "If-Match": etag },
        body: entity,
        signal,
      }),
    ),
  );
}

/**
 * Replace one entity of the revision `etag` names. The engine splices it in
 * and validates the whole document, so an entity that is fine on its own and
 * breaks a reference elsewhere is refused like any other invalid write.
 */
export async function putEntity(
  kind: EntityPath,
  id: string,
  entity: Record<string, unknown>,
  etag: string,
  summary: string,
  signal: AbortSignal,
): Promise<ConfigWriteOutcome> {
  return outcomeOf(
    await answerOf(
      rest.request("PUT", `/config/${pathSegment(kind)}/${pathSegment(id)}`, {
        headers: { "If-Match": etag },
        body: { ...entity, _summary: summary },
        signal,
      }),
    ),
    "partial",
  );
}

/** The collections an entity can be ADDED to by its address: the flat ones. */
export type CreatablePath = Extract<EntityPath, "llm-providers" | "llm-fleets" | "mcp-servers">;

/**
 * The create-only condition: `If-None-Match: *` at the new entity's address.
 *
 * NOT `If-Match` BESIDE IT — the engine refuses the pair. The document tag
 * names a revision an EDIT was read from, and an address with nothing at it
 * has no representation for that tag to describe; the create lands on the
 * revision active when it commits, compare-and-set, and is validated whole
 * against it. A taken name is `412 entity_exists` — a conflict whose reason
 * says so — rather than a replacement of an entity the form never showed.
 */
const CREATE_ONLY = { "If-None-Match": "*" } as const;

/**
 * Check that adding `entity` under `id` would be accepted — the whole company
 * validated with it in. Stores nothing, carries no summary.
 */
export async function dryRunCreate(
  kind: CreatablePath,
  id: string,
  entity: Record<string, unknown>,
  signal: AbortSignal,
): Promise<ConfigCheckOutcome> {
  return outcomeOf(
    await answerOf(
      rest.request("PUT", `/config/${pathSegment(kind)}/${pathSegment(id)}`, {
        query: { dry_run: "true" },
        headers: CREATE_ONLY,
        body: entity,
        signal,
      }),
    ),
  );
}

/** Add `entity` under `id`, with its audit summary. */
export async function createEntity(
  kind: CreatablePath,
  id: string,
  entity: Record<string, unknown>,
  summary: string,
  signal: AbortSignal,
): Promise<ConfigCheckOutcome> {
  return outcomeOf(
    await answerOf(
      rest.request("PUT", `/config/${pathSegment(kind)}/${pathSegment(id)}`, {
        headers: CREATE_ONLY,
        body: { ...entity, _summary: summary },
        signal,
      }),
    ),
  );
}

/**
 * `POST /config/reload`: re-publish the active document unchanged, as a new
 * revision every node applies again, re-reading the secret store as it does.
 *
 * NO `If-Match`: it changes nothing, so there is no edit to lose a race with,
 * and the engine reads none. The summary travels in `X-Summary`, the one
 * channel a route with no body has.
 */
export async function reloadConfig(
  summary: string,
  signal: AbortSignal,
): Promise<ConfigCheckOutcome> {
  return outcomeOf(
    await answerOf(
      rest.request("POST", "/config/reload", { headers: summaryHeader(summary), signal }),
    ),
  );
}

/**
 * `POST /config/revisions/{id}/revert`: store a new revision carrying the
 * document revision `id` holds, and activate it. The history stays
 * append-only, so the revert is itself a revision with its own summary.
 */
export async function revertRevision(
  id: string,
  summary: string,
  signal: AbortSignal,
): Promise<ConfigCheckOutcome> {
  return outcomeOf(
    await answerOf(
      rest.request("POST", `/config/revisions/${pathSegment(id)}/revert`, {
        headers: summaryHeader(summary),
        signal,
      }),
    ),
  );
}

/**
 * A summary as the `X-Summary` header carries it: one line, since a header
 * holds no line break (the transport sends its text as UTF-8 bytes,
 * `rest.headerBytes`). Empty sends no header, and the engine names the
 * revision itself where the route lets it.
 */
function summaryHeader(summary: string): Record<string, string> {
  const line = summary.replace(/[\s\x00-\x1f\x7f]+/g, " ").trim();
  return line === "" ? {} : { "X-Summary": line };
}

/** The active document as the text a person edits, or why there is none. */
export type ConfigTextRead =
  | {
      readonly kind: "text";
      /** The document as YAML, credentials masked, as `GET /config?format=yaml` writes it. */
      readonly text: string;
      /** The entity tag, verbatim, to hand back as `If-Match`. */
      readonly etag: string;
    }
  | { readonly kind: "none" }
  | ConfigRefusal;

/**
 * Read the active company document as YAML with the tag naming its revision,
 * for the screen that edits it ([screenRead]): the pair [dryRunDocument] and
 * [saveDocument] take back.
 */
export async function readConfigText(signal: AbortSignal): Promise<ConfigTextRead> {
  const answer = await screenRead("/config", { query: { format: "yaml" }, read: "text" }, signal);
  if (answer.status === 200 && typeof answer.body === "string" && answer.etag) {
    return { kind: "text", text: answer.body, etag: answer.etag };
  }
  if (answer.status === 404 && engineWrote(answer)) return { kind: "none" };
  if (answer.status >= 200 && answer.status < 300) {
    // [documentOf]'s reading: a success no write can be conditional on.
    return {
      kind: "problems",
      problems: [
        {
          path: "",
          segments: null,
          kind: "invalid",
          message: "The engine answered the configuration without naming its revision.",
        },
      ],
      derived: null,
      code: "",
      hint: "",
    };
  }
  return classifyConfigRefusal(answer);
}

/**
 * The entity tag naming revision `id`, as `GET /config` writes it: the
 * condition a whole document replacing a revision nobody can read is sent
 * under, since that revision answers no read to take the tag from.
 */
export function revisionTag(id: string): string {
  return `"${id}"`;
}

/** The media type a whole document is sent as: the text a person edited. */
const YAML = "application/yaml";

/**
 * Validate a whole document as the replacement of the revision `etag` names.
 * Stores nothing, and carries no summary for the reason [dryRunPatch] gives.
 */
export async function dryRunDocument(
  text: string,
  etag: string,
  signal: AbortSignal,
): Promise<ConfigCheckOutcome> {
  return outcomeOf(
    await answerOf(
      rest.request("PUT", "/config", {
        query: { dry_run: "true" },
        contentType: YAML,
        headers: { "If-Match": etag },
        body: text,
        signal,
      }),
    ),
  );
}

/**
 * Replace the revision `etag` names with a whole document. The engine restores
 * the credential masks the read showed against that revision, validates the
 * document whole and stores it under `summary`.
 */
export async function saveDocument(
  text: string,
  etag: string,
  summary: string,
  signal: AbortSignal,
): Promise<ConfigCheckOutcome> {
  return outcomeOf(
    await answerOf(
      rest.request("PUT", "/config", {
        contentType: YAML,
        headers: { "If-Match": etag, ...summaryHeader(summary) },
        body: text,
        signal,
      }),
    ),
  );
}

/**
 * What one answer to a write or a dry run means. `partial` is a write of PART
 * of the document (a merge patch, one entity's replacement), the one kind of
 * write the engine answers "unchanged" (`200 changed: false`) when it leaves
 * the document as it was.
 */
export function outcomeOf(answer: ConfigAnswer): ConfigCheckOutcome;
export function outcomeOf(answer: ConfigAnswer, partial: "partial"): ConfigWriteOutcome;
export function outcomeOf(answer: ConfigAnswer, partial?: "partial"): ConfigWriteOutcome {
  const body = isRecord(answer.body) ? answer.body : {};
  const warnings = Array.isArray(body.warnings) ? (body.warnings as ConfigWarning[]) : [];
  const derived = isRecord(body.derived) ? (body.derived as unknown as Derived) : null;
  if (answer.status === 201) {
    return {
      kind: "saved",
      revisionId: typeof body.revision_id === "string" ? body.revision_id : "",
      epoch: typeof body.epoch === "number" ? body.epoch : 0,
      warnings,
      derived,
    };
  }
  // A WRITE THAT CHANGED NOTHING is a 200 too, and not a check: it names the
  // revision that already says what it asked for, where a check names the one
  // it was built on and says it is valid.
  if (partial && answer.status === 200 && body.changed === false && body.valid !== true) {
    return {
      kind: "unchanged",
      revisionId: typeof body.revision_id === "string" ? body.revision_id : "",
      warnings,
      derived,
    };
  }
  if (answer.status === 200) {
    return {
      kind: "valid",
      baseRevisionId: typeof body.base_revision_id === "string" ? body.base_revision_id : "",
      warnings,
      derived,
    };
  }
  return classifyConfigRefusal(answer);
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}
