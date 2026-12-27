/**
 * Per-seat integration access: the read the Agents tab draws from, and the
 * writes it makes (`internal/api/setupapi`, the access routes).
 *
 * A save states the revision it edited (If-Match, the answer's revision id
 * as the entity tag the GET's ETag carries), so a colleague's save in between
 * is refused `revision_advanced` and read again rather than overwritten. A `step_up_required` never reaches here: the transport asks for
 * a fresh proof of identity and replays the request (`app/StepUp.tsx`).
 *
 * A WRITE IS SENT WITHOUT A SIGNAL, so it runs to its answer whatever happens
 * to the screen: a save stopped part way would leave the person unsure
 * whether an account was disabled.
 */

import { useCallback, useEffect, useState } from "react";
import { useStableValue } from "~/lib/useStableValue.ts";
import type {
  AccessAnswer,
  AccessCredentialAnswer,
  AccessDraftRequest,
  AccessGrantRequest,
  AccessInstallLink,
  AccessPlanAnswer,
  AccessRefusal,
  AccessRefusalField,
  AccessSeatAction,
} from "~/contract/access.ts";
import { pathSegment, rest, RestError } from "~/protocol/rest.ts";
import { useRest, type RestResult } from "~/lib/useRest.ts";
import { asSentence } from "~/lib/format.ts";
import { managedBlock } from "~/lib/useWriteAccess.ts";
import { useViewer } from "~/lib/viewer.ts";
import { engineWords, refusalText } from "~/lib/refusal.ts";

/** The line a read-only Agents tab shows when the Kubernetes operator manages access. */
export const OPERATOR_MANAGED =
  "Access settings are managed by the operator through each agent's Seat object.";

/** A draft: the desired state per seat and lane, only for what changed. */
export type AccessDraft = AccessDraftRequest["seats"];

/** How often the tab reads again while a sync runs. */
export const SYNC_POLL_MS = 1_500;

/** The revision a write edited, as the entity tag the read's ETag carries. */
const ifMatch = (revision: string) => ({ "If-Match": `"${revision}"` });

export const accessApi = {
  read: async (kind: string, signal?: AbortSignal) =>
    (await rest.get(`/setup/integrations/${pathSegment(kind)}/access`, signal)) as AccessAnswer,
  /** One agent's open request for a grant, which a request's options name by id. */
  request: async (id: string, signal?: AbortSignal) =>
    (await rest.get(`/setup/access/requests/${pathSegment(id)}`, signal)) as AccessGrantRequest,
  plan: async (kind: string, seats: AccessDraft) =>
    (await rest.post(`/setup/integrations/${pathSegment(kind)}/access/plan`, {
      seats: withoutIdentity(seats),
    } satisfies AccessDraftRequest)) as AccessPlanAnswer,
  save: async (kind: string, seats: AccessDraft, revision: string) =>
    (await rest.put(
      `/setup/integrations/${pathSegment(kind)}/access`,
      { seats: withoutIdentity(seats) } satisfies AccessDraftRequest,
      ifMatch(revision),
    )) as AccessAnswer,
  /**
   * One action on one seat's lane. Keep writes the vendor's setting into the
   * company document, so it states the revision it read, as a save does.
   * `stepUpRequestedBy` names who asked, where it was not the person's own
   * press (a plan Ask Crewlet works reading an identity again).
   */
  act: async (
    kind: string,
    handle: string,
    lane: string,
    action: AccessSeatAction,
    revision?: string,
    options: { stepUpRequestedBy?: string } = {},
  ) =>
    (
      await rest.request(
        "POST",
        `/setup/integrations/${pathSegment(kind)}/access/seats/${pathSegment(handle)}/${pathSegment(lane)}/${pathSegment(action)}`,
        {
          body: {},
          headers: revision === undefined ? undefined : ifMatch(revision),
          ...options,
        },
      )
    ).body as AccessAnswer,
  /**
   * A credential a person made at the vendor for a seat (a DigitalOcean
   * token), for the engine to check and seal. A refusal says why beside the
   * field; the value is never echoed.
   */
  credential: async (kind: string, handle: string, lane: string, value: string) =>
    (
      await rest.request(
        "POST",
        `/setup/integrations/${pathSegment(kind)}/access/seats/${pathSegment(handle)}/${pathSegment(lane)}/credential`,
        { body: { value } },
      )
    ).body as AccessCredentialAnswer,
  /**
   * An agent's own identity at the vendor, checked before Crewlet keeps it: a
   * key or token a person made there, or one Crewlet makes (`made`). The
   * engine writes the agent's identity setting as it goes; what was handed in
   * is never echoed.
   */
  identity: async (
    kind: string,
    handle: string,
    lane: string,
    body: IdentityRequest,
    options: { stepUpRequestedBy?: string } = {},
  ) =>
    (
      await rest.request(
        "POST",
        `/setup/integrations/${pathSegment(kind)}/access/seats/${pathSegment(handle)}/${pathSegment(lane)}/identity`,
        { body, ...options },
      )
    ).body as AccessCredentialAnswer,
  /** The agent back on the company's identity, its own given up. */
  useCompany: async (kind: string, handle: string, lane: string) =>
    (await rest.del(
      `/setup/integrations/${pathSegment(kind)}/access/seats/${pathSegment(handle)}/${pathSegment(lane)}/identity`,
    )) as AccessCredentialAnswer,
  /** A fresh, single-use link to install a seat's app at the vendor (Slack's approval). */
  install: async (kind: string, handle: string, lane: string) =>
    (await rest.post(
      `/setup/integrations/${pathSegment(kind)}/access/seats/${pathSegment(handle)}/${pathSegment(lane)}/install`,
      {},
    )) as AccessInstallLink,
  /** The page of the engine's own that a person leaves from on `trip`, for them alone and once. */
  trip: async (kind: string, handle: string, lane: string, trip: string) =>
    (await rest.post(
      `/setup/integrations/${pathSegment(kind)}/access/seats/${pathSegment(handle)}/${pathSegment(lane)}/trip`,
      { trip },
    )) as AccessInstallLink,
};

/**
 * A draft as the save route takes it: never an agent's identity, which only
 * the identity route changes, so a draft that copied the saved setting sends
 * none.
 */
export function withoutIdentity(seats: AccessDraft): AccessDraft {
  return Object.fromEntries(
    Object.entries(seats).map(([handle, lanes]) => [
      handle,
      Object.fromEntries(
        Object.entries(lanes ?? {}).map(([lane, d]) => {
          const { identity: _, ...rest } = d!;
          return [lane, rest];
        }),
      ),
    ]),
  );
}

/** What the identity route takes: how the identity was made, and what came back from the vendor. */
export interface IdentityRequest {
  way: "handed_in" | "invited" | "made";
  value?: string;
  file_name?: string;
  id?: string;
  /** The optional value the guide asks for beside a file (Apple's vendor number). */
  detail?: string;
}

/** The access routes' refusals, in the reader's words. */
const REFUSALS: Record<string, string> = {
  revision_advanced:
    "Somebody changed these agents since you opened the tab. Read the latest settings and save again.",
  pass_in_flight: "A sync is running. Try again when it finishes.",
  seat_still_on: "Turn this agent off and save before removing its account.",
  credential_external:
    "This credential was provided outside Crewlet. Rotate it where it was issued.",
  config_managed: OPERATOR_MANAGED,
};

/**
 * Whether a write was refused because somebody saved in between, so the tab
 * reads again: the ENGINE'S refusal alone ([RestError.unanswered]), since a
 * gateway's JSON naming the code says nothing of who saved.
 */
export function isStale(err: unknown): boolean {
  return err instanceof RestError && !err.unanswered && err.code === "revision_advanced";
}

/** A refusal in the reader's words: what was wrong, and what to do where the engine says. */
export interface RefusalParts {
  said: string;
  action?: string;
}

/** The two parts of a refusal, whatever shape it came in. */
export function refusalParts(err: unknown): RefusalParts {
  if (err instanceof RestError) {
    // WHO ANSWERED, where the engine did not ([RestError.unanswered]): a
    // gateway's code, words and hint are none of the engine's.
    if (err.unanswered) return { said: refusalText(err) };
    const words = REFUSALS[err.code];
    if (words) return { said: words };
    const said = asSentence(err.sentence || err.detail) || engineWords(err);
    return err.hint ? { said, action: asSentence(err.hint) } : { said };
  }
  return { said: err instanceof Error ? err.message : "Something went wrong." };
}

/** A refusal's words on one line, for a banner that has room for one. */
export function refusalWords(err: unknown): string {
  const { said, action } = refusalParts(err);
  return action ? `${said} ${action}` : said;
}

/** A refusal about one seat's control ([AccessRefusal]), in the reader's words, which the tab draws beside it. */
export interface PlacedRefusal extends Pick<AccessRefusal, "seat" | "field"> {
  lane: string;
  words: string;
}

/** Every control a refusal can name, as a record so a field the contract adds is a type error here. */
const REFUSAL_FIELDS: Record<AccessRefusalField, true> = {
  level: true,
  permissions: true,
  scope: true,
  grants: true,
};

const isRefusalField = (v: unknown): v is AccessRefusalField =>
  typeof v === "string" && Object.hasOwn(REFUSAL_FIELDS, v);

/**
 * Where a refusal belongs: the seat, lane and control an `access_not_offered`
 * refusal names. Null for any other refusal, one naming no control, or an
 * answer the engine did not write ([RestError.unanswered]), which the tab
 * says in its banner instead.
 */
export function placedRefusal(err: unknown): PlacedRefusal | null {
  if (!(err instanceof RestError) || err.unanswered || err.code !== "access_not_offered") {
    return null;
  }
  const { seat, lane, field } = err.body;
  if (typeof seat !== "string" || typeof lane !== "string" || !isRefusalField(field)) return null;
  return { seat, lane, field, words: refusalWords(err) };
}

export interface AccessRead extends RestResult<AccessAnswer> {
  /**
   * Draw the answer a write returned until the next read arrives: every
   * access write answers the whole tab as it now stands.
   */
  adopt: (answer: AccessAnswer) => void;
}

/**
 * One integration's access, read on mount and again every [SYNC_POLL_MS] while
 * a sync is running, so a row's Syncing settles on its own. Off (`kind` null)
 * for a tool that is not connected, which has no access to read.
 */
export function useAccess(kind: string | null): AccessRead {
  const [syncing, setSyncing] = useState(false);
  const read = useRest(
    kind === null ? null : `/setup/integrations/${pathSegment(kind)}/access`,
    (signal) => accessApi.read(kind!, signal),
    { pollMs: syncing ? SYNC_POLL_MS : undefined, refetchOnFocus: true },
  );
  // AN ADOPTED ANSWER IS NEWER than the read it was adopted over, and older
  // than any read that lands after it.
  const [adopted, setAdopted] = useState<{
    answer: AccessAnswer;
    over: AccessAnswer | null;
  } | null>(null);
  // AN UNCHANGED RE-READ IS THE SAME ANSWER, so the table is not drawn again for it.
  const fresh = useStableValue(read.data);
  const data = adopted && adopted.over === fresh ? adopted.answer : fresh;
  const running = data?.syncing ?? false;
  useEffect(() => setSyncing(running), [running]);
  const adopt = useCallback((answer: AccessAnswer) => setAdopted({ answer, over: fresh }), [fresh]);
  return { ...read, data, adopt };
}

/**
 * The line an Agents tab shows when the Kubernetes operator writes the company
 * document, or undefined: said by the access answer, or by the viewer's own
 * reading of the document. Access settings then live on each agent's Seat
 * object, so nothing that writes a revision is drawn; actions at the vendor,
 * which write none, still run.
 */
export function useOperatorManaged(answer: AccessAnswer | null | undefined): string | undefined {
  const viewer = useViewer();
  const operator =
    answer?.managed_by === "operator" ||
    (managedBlock(viewer) !== null && viewer.configManagedBy.includes("operator"));
  return operator ? OPERATOR_MANAGED : undefined;
}
