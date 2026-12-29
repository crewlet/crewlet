/**
 * Remove a model, in as few words as the removal needs: one line saying what
 * uses it, one choice of where all of it moves, and a confirm only where the
 * removal leaves something with no model.
 *
 * THE ENGINE DRAWS THE LIST. A dry run with no repoints is refused with every
 * written reference (`references`, by a seat's handle and job, a helper's work
 * or a fleet), so the page never works out on its own which fields name the
 * model. The one choice fills a move for every one of
 * them; "Choose per seat" opens a row per place for the rare split. Each set
 * of moves is checked by another dry run as it changes, and the removal and
 * every move land as one revision under the entry's own tag (`If-Match`).
 *
 * NOTHING SAID TWICE, NO PATH (design QA M8). The dialog names what uses the
 * model and asks one question; it never lists the fields the revision writes
 * nor reads the choices back.
 *
 * ITS OWN SECRETS GO WITH IT by default, as the engine lists them; one another
 * model or setting still uses stays.
 */

import { Fragment, useEffect, useId, useMemo, useRef, useState, type ReactNode } from "react";
import {
  Button,
  Callout,
  ConsequenceList,
  FormField,
  ResourceName,
  Select,
  type ConsequenceItem,
  type SelectOption,
  Skeleton,
  Text,
  useToast,
} from "@crewlethq/ui";
import { Modal } from "~/components/Modal.tsx";
import { listed, plural } from "~/lib/format.ts";
import { removedSecretsWords, SECRETS_PLACE, someFailed } from "~/lib/removedSecrets.ts";
import { useLifetimeSignal } from "~/lib/useLifetimeSignal.ts";
import { configGuardedReason } from "~/lib/useWriteAccess.ts";
import { readEntity, type ConfigWriteOutcome } from "~/protocol/configWrite.ts";
import {
  managedSentence,
  notServingSentence,
  unsettledSentence,
  type ConfigRefusal,
} from "~/protocol/configAnswer.ts";
import type { Fleet } from "~/protocol/fleets.ts";
import type { ModelReference } from "~/protocol/models.ts";
import type { RemovalSecrets } from "~/contract/config.ts";
import { CATEGORY_OF, SEAT_JOBS, type SeatJob } from "~/lib/modelUses.ts";
import { modelReferences, removeModel, type Removal } from "../api.ts";
import type { ModelsData, ModelView } from "../data.ts";
import { JOB_WORDS, seatName } from "../places.ts";
import { modelLabel, modelMark } from "../modelPicker.tsx";
import { CATEGORY_WORDS, HEALTH } from "../words.ts";

/** What one place becomes: another model, or none (Ask Crewlet turned off, or the Advisor run with no model). */
export type Choice = { to: string } | { to: null };

const UNSET = "__unset__";

/** Whether a reference is Ask Crewlet's model, which pointing at nothing turns off. */
const askCrewlets = (ref: Pick<ModelReference, "at">) => ref.at.assistant === "chat";

/** Whether a reference is the Advisor's model, which pointing at nothing leaves its checks with no model. */
const advisors = (ref: Pick<ModelReference, "at">) => ref.at.advisor === "findings";

/** Whether a reference is a helper's (Ask Crewlet's, the Advisor's or a check of email), company-wide and no seat's. */
const helpers = (ref: Pick<ModelReference, "at">) =>
  askCrewlets(ref) || advisors(ref) || ref.at.email !== undefined;

/** The fleets, by the names a place is said by. */
type FleetNames = readonly Pick<Fleet, "key" | "name">[];

/** What a place that is no seat's is called in a sentence, or null for a seat's. */
function placeWords(ref: Pick<ModelReference, "at">, fleets: FleetNames): string | null {
  const { email, fleet } = ref.at;
  if (askCrewlets(ref)) return "Ask Crewlet";
  if (advisors(ref)) return "the Advisor";
  if (email) return JOB_WORDS[email === "check" ? "email_check" : "email_second_check"];
  if (fleet) return `the fleet ${fleets.find((f) => f.key === fleet)?.name || fleet}`;
  return null;
}

/** One reference's identity, as the choices are keyed. */
export const refId = (ref: Pick<ModelReference, "at">) =>
  JSON.stringify([
    ref.at.seat ?? "",
    ref.at.job ?? "",
    ref.at.assistant ?? "",
    ref.at.advisor ?? "",
    ref.at.email ?? "",
    ref.at.fleet ?? "",
  ]);

/**
 * Whether a place may move to a model: a seat's executor needs a harness that
 * can run one, and a helper a model a helper can run on, as the engine says of
 * each (`helper_problem`).
 */
function fits(ref: ModelReference, m: ModelView, removing: string): boolean {
  return (
    m.key !== removing &&
    (ref.at.job !== "executor" || m.executor) &&
    (!helpers(ref) || (m.admin !== null && m.admin.helper_problem === null))
  );
}

/** The models one place may move to. */
export function targetsFor(ref: ModelReference, removing: string, models: readonly ModelView[]) {
  return models.filter((m) => fits(ref, m, removing));
}

/** The models every place may move to: the one choice offers only these. */
export function commonTargets(
  refs: readonly ModelReference[],
  removing: string,
  models: readonly ModelView[],
): ModelView[] {
  return models.filter((m) => m.key !== removing && refs.every((ref) => fits(ref, m, removing)));
}

/**
 * Leaving a place unset drops the model from its field: a field that names
 * another keeps it, and one left empty is unset, so every place offers it.
 */
const LEAVE_UNSET: SelectOption = { value: UNSET, label: "Leave unset" };

/** Models as options: the key, and its health where it is not ready. */
function modelOptions(models: readonly ModelView[]): SelectOption[] {
  return models.map((m) => ({
    value: m.key,
    label: modelLabel(m),
    text: m.key,
    leading: modelMark(m),
    ...(m.entry.health !== "ready" ? { hint: HEALTH[m.entry.health].label } : {}),
  }));
}

/** The choices one place offers in the per-seat list. */
export function optionsFor(
  ref: ModelReference,
  removing: string,
  models: readonly ModelView[],
): SelectOption[] {
  return [...modelOptions(targetsFor(ref, removing, models)), LEAVE_UNSET];
}

/** How sure a model is to answer: ready first, a refused or sitting-out one last. */
const HEALTH_RANK: Record<ModelView["entry"]["health"], number> = {
  ready: 0,
  expiring: 1,
  untested: 2,
  sitting_out: 3,
  rejected: 4,
  no_sign_in: 4,
};

/** The model likeliest to answer, on the removed model's harness where one is as likely. */
function likeliest(
  eligible: readonly ModelView[],
  removing: string,
  models: readonly ModelView[],
): ModelView | undefined {
  const harness = models.find((m) => m.key === removing)?.harness;
  const rank = (m: ModelView) => HEALTH_RANK[m.entry.health] * 2 + (m.harness === harness ? 0 : 1);
  return [...eligible].sort((a, b) => rank(a) - rank(b))[0];
}

/**
 * The models a place already runs on besides the one removed: its own backups,
 * the seat's other jobs' models, and for a helper the other helper's. A
 * removal only moves a place to one of these unasked.
 */
export type AlreadyUsed = (ref: ModelReference) => ReadonlySet<string>;

/** What each place already runs on, from the engine's uses and the helpers' models. */
export function alreadyUsedIn(
  data: Pick<ModelsData, "models" | "assistant" | "advisor">,
  removing: string,
): AlreadyUsed {
  return (ref) => {
    const out = new Set(ref.chain.filter((k) => k !== removing));
    if (askCrewlets(ref) && data.advisor.key) out.add(data.advisor.key);
    else if (advisors(ref) && data.assistant.key) out.add(data.assistant.key);
    else if (ref.at.seat)
      for (const m of data.models)
        for (const job of SEAT_JOBS) if (m.uses.jobs[job].includes(ref.at.seat)) out.add(m.key);
    out.delete(removing);
    return out;
  };
}

/**
 * One place's own first choice: its backup where it can take the job, else a
 * model it already runs on that can, else none: the person chooses.
 */
export function defaultChoice(
  ref: ModelReference,
  removing: string,
  models: readonly ModelView[],
  used: AlreadyUsed = () => new Set(),
): Choice | undefined {
  const eligible = targetsFor(ref, removing, models);
  const backup = ref.chain.find((k) => k !== removing && eligible.some((m) => m.key === k));
  if (backup) return { to: backup };
  const known = used(ref);
  const best = likeliest(
    eligible.filter((m) => known.has(m.key)),
    removing,
    models,
  );
  return best ? { to: best.key } : undefined;
}

/**
 * The choices a removal opens with. NO SILENT MOVE: every place goes to one
 * model only where each of them already runs on it; else each place to its
 * own backup or a model it already runs on, and the rest wait for the
 * person's choice. Picking the healthiest model for all moved twelve seats to
 * a model only the Advisor used.
 */
export function firstChoices(
  refs: readonly ModelReference[],
  removing: string,
  models: readonly ModelView[],
  used: AlreadyUsed = () => new Set(),
): Record<string, Choice> {
  const one = likeliest(
    commonTargets(refs, removing, models).filter((m) => refs.every((r) => used(r).has(m.key))),
    removing,
    models,
  );
  const out: Record<string, Choice> = {};
  for (const ref of refs) {
    const choice = one ? { to: one.key } : defaultChoice(ref, removing, models, used);
    if (choice) out[refId(ref)] = choice;
  }
  return out;
}

/** A choice as its picker holds it: undefined while the person has not chosen. */
const valueOf = (c: Choice | undefined) =>
  c === undefined ? undefined : c.to === null ? UNSET : c.to;
const choiceOf = (value: string): Choice => (value === UNSET ? { to: null } : { to: value });

/** The request every choice makes, deleting the values named. */
export function removalOf(
  refs: readonly ModelReference[],
  choices: Record<string, Choice>,
  deleteSecrets: readonly string[] = [],
): Removal {
  return {
    repoint: refs.map((ref) => ({ at: ref.at, to: (choices[refId(ref)] ?? { to: null }).to })),
    deleteSecrets,
  };
}

/** Secret names as chips, listed as `listed` lists words: "A", "A and B", "A, B, and C". */
function namesListed(names: readonly string[]): ReactNode {
  const last = names.length - 1;
  return names.map((name, i) => (
    <Fragment key={name}>
      {i === 0 ? "" : i === last ? (last > 1 ? ", and " : " and ") : ", "}
      <ResourceName>{name}</ResourceName>
    </Fragment>
  ));
}

/**
 * What the dialog says of the model's stored values, as consequences: its own
 * secrets go with it (a choice), or, for a caller who may not delete secrets,
 * stay and where they are deleted; one something else uses stays.
 */
export function secretsConsequences(
  values: RemovalSecrets,
  keeping: boolean,
  choice: { checked: boolean; disabled: boolean; onCheckedChange: (on: boolean) => void },
): ConsequenceItem[] {
  const own = values.secrets;
  const kept = values.kept_secrets.map((k) => k.name);
  const one = (n: number, it: string, them: string) => (n === 1 ? it : them);
  const noun = one(own.length, "secret", "secrets");
  const out: ConsequenceItem[] = [];
  if (own.length > 0 && !keeping)
    out.push({
      kind: "choice",
      key: "delete",
      label: `Delete its ${noun}`,
      ...(own.length === 1 ? { name: own[0]! } : { description: namesListed(own) }),
      ...choice,
    });
  if (own.length > 0 && keeping)
    out.push({
      kind: "fact",
      key: "stay",
      tone: "info",
      text: (
        <>
          Its {noun} {namesListed(own)} {one(own.length, "stays", "stay")}: you can&apos;t delete
          secrets. An admin can delete {one(own.length, "it", "them")} in {SECRETS_PLACE}.
        </>
      ),
    });
  if (kept.length > 0)
    out.push({
      kind: "fact",
      key: "kept",
      tone: "kept",
      text: (
        <>
          {namesListed(kept)} {one(kept.length, "stays", "stay")}: something else still uses{" "}
          {one(kept.length, "it", "them")}.
        </>
      ),
    });
  return out;
}

/** What a check of email left with no model becomes, one entry for each. */
const uncheckedOf = (refs: readonly Pick<ModelReference, "at">[]) =>
  refs.filter((r) => r.at.email).map((r) => `leave ${placeWords(r, [])} with no model`);

/**
 * What a removal does, as the revision's audit summary: "Remove the model
 * sonnet, move 3 uses to default, and turn Ask Crewlet off". A fleet it leaves
 * goes on with its other members, which the removal itself says.
 */
export function summaryOf(key: string, removal: Removal): string {
  const moves = new Map<string, number>();
  let unset = 0;
  for (const r of removal.repoint) {
    if (r.to) moves.set(r.to, (moves.get(r.to) ?? 0) + 1);
    else if (r.at.seat) unset += 1;
  }
  const sentence = listed([
    `remove the model ${key}`,
    ...[...moves].map(([to, n]) => `move ${plural(n, "use")} to ${to}`),
    ...(unset ? [`leave ${unset} unset`] : []),
    ...(removal.repoint.some((r) => askCrewlets(r) && r.to === null)
      ? ["turn Ask Crewlet off"]
      : []),
    ...(removal.repoint.some((r) => advisors(r) && r.to === null)
      ? ["run the Advisor with no model"]
      : []),
    ...uncheckedOf(removal.repoint.filter((r) => r.to === null)),
  ]);
  return `${sentence.charAt(0).toUpperCase()}${sentence.slice(1)}`;
}

/** "Used by 9 seats, Ask Crewlet, and the Advisor.": counts and names only for what uses it. */
export function usedByWords(refs: readonly ModelReference[], fleets: FleetNames = []): string {
  const seats = new Set(refs.flatMap((r) => r.at.seat ?? [])).size;
  return `Used by ${listed([
    ...(seats > 0 ? [plural(seats, "seat")] : []),
    ...refs.flatMap((r) => placeWords(r, fleets) ?? []),
  ])}.`;
}

/**
 * Each place's name in the per-seat list: a seat by its name alone, its job
 * added only where the seat runs on the model for more than one, and a helper
 * and a fleet by theirs.
 */
export function placeNames(
  refs: readonly ModelReference[],
  seats: ModelsData["seats"],
  fleets: FleetNames = [],
): Map<string, string> {
  const jobs = new Map<string, number>();
  for (const { at } of refs) if (at.seat) jobs.set(at.seat, (jobs.get(at.seat) ?? 0) + 1);
  return new Map(
    refs.map((r) => {
      const own = placeWords(r, fleets);
      if (own) return [refId(r), `${own.charAt(0).toUpperCase()}${own.slice(1)}`];
      const name = seatName(seats, r.at.seat ?? "");
      const several = (jobs.get(r.at.seat ?? "") ?? 0) > 1 && r.at.job;
      return [refId(r), several ? `${name}, ${jobName(refs, r)}` : name];
    }),
  );
}

/**
 * A seat's job in the page's own categories ("routines"), the engine's job
 * beside it only where the seat has two of one category on the model.
 */
function jobName(refs: readonly ModelReference[], r: ModelReference): string {
  const job = r.at.job as SeatJob;
  const category = CATEGORY_OF[job];
  const word = CATEGORY_WORDS[category].short.toLowerCase();
  const twice =
    refs.filter(
      (o) => o.at.seat === r.at.seat && o.at.job && CATEGORY_OF[o.at.job as SeatJob] === category,
    ).length > 1;
  return twice ? `${word} (${JOB_DETAIL[job]})` : word;
}

/** What tells two jobs of one category apart, in the page's words. */
const JOB_DETAIL: Record<SeatJob, string> = {
  executor: "coding",
  review: "reviewing",
  intake: "deciding what a busy seat takes on",
};

/**
 * What the removal leaves with no model, as the one thing the person confirms:
 * Ask Crewlet left unset is off, the Advisor and a check of email run with no
 * model, a fleet whose only member it was has none, and a seat stops only where
 * no model is left for it to fall back on. A seat left unset while the company
 * has another model runs on the company's fallback, so it is no loss to confirm.
 * Null where nothing is left with no model.
 */
export function leftWithNoModel(
  refs: readonly ModelReference[],
  choices: Record<string, Choice>,
  removing: string,
  models: readonly ModelView[],
  fleets: FleetNames = [],
): string | null {
  // A PLACE NOT YET CHOSEN is no loss to confirm: it is not left unset yet.
  const left = refs.filter(
    (r) => choices[refId(r)] !== undefined && choices[refId(r)]!.to === null,
  );
  const nothingLeft = !models.some((m) => m.key !== removing);
  const seats = nothingLeft ? new Set(left.flatMap((r) => r.at.seat ?? [])).size : 0;
  const emptied = left.filter((r) => r.at.fleet && r.chain.every((k) => k === removing));
  const parts = [
    ...(left.some(askCrewlets) ? ["turn Ask Crewlet off"] : []),
    ...(left.some(advisors) ? ["run the Advisor with no model"] : []),
    ...uncheckedOf(left),
    ...emptied.map((r) => `leave ${placeWords(r, fleets)} with no model until one is added`),
    ...(seats > 0 ? [`leave ${plural(seats, "seat")} with no model until one is added`] : []),
  ];
  if (parts.length === 0) return null;
  const sentence = listed(parts);
  return `${sentence.charAt(0).toUpperCase()}${sentence.slice(1)}`;
}

/**
 * A refusal in one sentence a person can act on; an answer that refused
 * nothing says nothing. `stage` is what was asked: a dry run (`check`)
 * removes nothing whatever came back, and only the removal (`remove`) may
 * have landed when its answer did not.
 */
function refusalWords(
  refusal: ConfigWriteOutcome | ConfigRefusal,
  key: string,
  stage: "check" | "remove",
): string {
  switch (refusal.kind) {
    case "valid":
    case "saved":
    case "unchanged":
      return "";
    case "guarded":
      return configGuardedReason(refusal.code);
    case "managed":
      return managedSentence(refusal.managedBy);
    case "conflict":
      return refusal.reason === "no_active_revision"
        ? "No company is configured any more, so there is no model to remove."
        : `The configuration changed while this was open, so nothing was stored. Choose again and remove ${key} again.`;
    case "draining":
    case "starting":
    case "engine_failed":
    case "engine_stopped":
      return notServingSentence(refusal);
    case "unavailable":
      // CERTAIN, like a drain's: the engine refused before writing, and a wait clears it.
      return `Nothing was removed${refusal.detail ? `: ${refusal.detail}` : "."} Try again in a moment.`;
    case "unsettled":
      // A CHECK STORES NOTHING, whoever answered it; only the removal itself may have landed.
      return stage === "check"
        ? `${unsettledSentence(refusal)} Nothing was removed.`
        : `${unsettledSentence(refusal)} ${key} may or may not have been removed. Close this and look at the list before trying again.`;
    case "problems":
      return refusal.problems.map((p) => p.message).join(" ");
  }
}

type Load =
  | { kind: "loading" }
  | { kind: "failed"; message: string }
  | { kind: "ready"; etag: string; refs: ModelReference[]; values: RemovalSecrets };

type Check =
  | { kind: "checking" }
  /** A place still waits for the person's choice: nothing to check yet. */
  | { kind: "choosing" }
  | { kind: "valid" }
  | { kind: "refused"; message: string };

/** The check of a removal: valid, or the engine's refusal in words. */
export function checkOf(outcome: ConfigWriteOutcome, key: string): Check {
  if (outcome.kind === "valid" || outcome.kind === "saved") return { kind: "valid" };
  return { kind: "refused", message: refusalWords(outcome, key, "check") };
}

export function RemoveDialog({
  model,
  data,
  onClose,
  onDone,
  onRemoved,
}: {
  model: ModelView;
  data: ModelsData;
  onClose: () => void;
  onDone: () => void;
  /** Where the page goes once the model is gone: back to what opened the dialog, where that still exists. */
  onRemoved: () => void;
}) {
  const toast = useToast();
  const lifetime = useLifetimeSignal();
  const key = model.key;
  const [load, setLoad] = useState<Load>({ kind: "loading" });
  const [reads, setReads] = useState(0);
  const [choices, setChoices] = useState<Record<string, Choice>>({});
  /** Whether the per-seat list is open. */
  const [each, setEach] = useState(false);
  /** The consequence the person confirmed, so a different one asks again. */
  const [agreed, setAgreed] = useState<string | null>(null);
  /** Whether its own secrets go with it: by default. */
  const [deleting, setDeleting] = useState(true);
  /** The engine refused this caller deleting secrets, so they stay. */
  const [keeping, setKeeping] = useState(false);
  const [check, setCheck] = useState<Check>({ kind: "checking" });
  const [removing, setRemoving] = useState(false);
  /**
   * What the last removal came to, where it did not remove: its title says
   * "Not removed" only where the engine said so. An unsettled answer may have
   * removed it, and a title saying otherwise sent the person to remove it again.
   */
  const [notice, setNotice] = useState<{ readonly title: string; readonly words: string } | null>(
    null,
  );
  const models = data.models;
  const listId = useId();
  const modelsRef = useRef(models);
  modelsRef.current = models;
  const dataRef = useRef(data);
  dataRef.current = data;

  // READ THE ENTRY, THEN ASK THE ENGINE WHAT NAMES THE MODEL: a dry run
  // with no repoints answers every reference, or is valid when none does.
  useEffect(() => {
    const abort = new AbortController();
    setLoad({ kind: "loading" });
    void (async () => {
      // THE ENTRY'S OWN TAG is the precondition a removal takes, never the document's.
      const read = await readEntity("llm-providers", key, abort.signal);
      if (read.kind !== "entity") {
        setLoad({
          kind: "failed",
          message:
            read.kind === "missing"
              ? `${key} is no longer in the configuration, so there is nothing to remove.`
              : refusalWords(read, key, "check"),
        });
        return;
      }
      // READ, NOT REFUSED: the list comes from a read, so opening the dialog
      // logs no failed request; the moves are checked once chosen.
      const listed = await modelReferences(key, abort.signal);
      if ("refused" in listed) {
        setLoad({ kind: "failed", message: refusalWords(listed.refused, key, "check") });
        return;
      }
      const refs = listed.references;
      const current = modelsRef.current;
      setChoices(firstChoices(refs, key, current, alreadyUsedIn(dataRef.current, key)));
      // NO MODEL FITS THEM ALL: the list opens, since the one choice can only leave them unset.
      setEach(
        refs.length > 1 &&
          commonTargets(refs, key, current).length === 0 &&
          refs.some((ref) => targetsFor(ref, key, current).length > 0),
      );
      setLoad({ kind: "ready", etag: read.etag, refs, values: listed.values });
    })().catch(() => {
      // Only this dialog's own abort rejects.
    });
    return () => abort.abort();
  }, [key, reads]);

  const refs = useMemo(() => (load.kind === "ready" ? load.refs : []), [load]);
  const stored = load.kind === "ready" ? load.values : null;
  const removal = useMemo(
    () => removalOf(refs, choices, deleting && !keeping && stored ? stored.secrets : []),
    [refs, choices, deleting, keeping, stored],
  );
  const removalKey = JSON.stringify(removal);
  const etag = load.kind === "ready" ? load.etag : null;

  // EVERY SET OF MOVES IS CHECKED AS IT CHANGES, so the button below always
  // removes what the engine just accepted.
  const complete = refs.every((ref) => choices[refId(ref)] !== undefined);
  useEffect(() => {
    if (!etag) return;
    if (!complete) {
      setCheck({ kind: "choosing" });
      return;
    }
    const abort = new AbortController();
    setCheck({ kind: "checking" });
    const dry = { etag, summary: "", dryRun: true };
    void (async () => {
      const { outcome } = await removeModel(key, removal, dry, abort.signal);
      if (abort.signal.aborted) return;
      // REFUSED ONLY THE VALUES: the same removal keeping them is allowed, so they stay.
      if (outcome.kind === "guarded" && removal.deleteSecrets.length > 0) {
        const kept = await removeModel(key, { ...removal, deleteSecrets: [] }, dry, abort.signal);
        if (abort.signal.aborted) return;
        if (kept.outcome.kind === "valid") {
          setKeeping(true);
          return;
        }
      }
      setCheck(checkOf(outcome, key));
    })().catch(() => {
      // Superseded by the next choice, or the dialog closed.
    });
    return () => abort.abort();
    // The removal's content is the dependency, not its identity.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [key, etag, removalKey, complete]);

  async function remove() {
    if (!etag) return;
    setRemoving(true);
    setNotice(null);
    const summary = summaryOf(key, removal);
    // A REMOVAL THAT HAS STARTED FINISHES: it takes no signal, so closing
    // the dialog or leaving the page never leaves the person unsure whether
    // it happened. What the dialog does with the answer is what its lifetime
    // gates: one that answers after it closed neither toasts nor moves the
    // page the person has gone on to.
    const screen = lifetime();
    const answer = await removeModel(key, removal, { etag, summary, dryRun: false });
    if (screen.aborted) return;
    setRemoving(false);
    if (answer.outcome.kind === "saved") {
      const words = removedSecretsWords(answer.secrets);
      if (words)
        toast.show({
          variant: someFailed(answer.secrets) ? "warning" : "success",
          title: `Removed ${key}.`,
          message: words,
        });
      else toast.ok(`Removed ${key}.`);
      onDone();
      onRemoved();
      return;
    }
    setNotice({
      title:
        answer.outcome.kind === "unsettled" ? "Not known whether it was removed" : "Not removed",
      words: refusalWords(answer.outcome, key, "remove"),
    });
    if (answer.outcome.kind === "conflict") setReads((n) => n + 1);
  }

  const common = useMemo(() => commonTargets(refs, key, models), [refs, key, models]);
  const fleets = data.fleets?.fleets;
  const names = useMemo(() => placeNames(refs, data.seats, fleets), [refs, data.seats, fleets]);
  const values = refs.map((ref) => valueOf(choices[refId(ref)]));
  // ONE VALUE WHILE EVERY PLACE SHARES IT; a split made in the list reads as one.
  const shared = values.length > 0 && values.every((v) => v === values[0]) ? values[0] : undefined;
  const unchosen = values.every((v) => v === undefined);
  const consequence = leftWithNoModel(refs, choices, key, models, fleets);
  const confirmed = consequence === null || agreed === consequence;
  const ready = load.kind === "ready" && check.kind === "valid";
  const consequences: ConsequenceItem[] = [
    ...(consequence && refs.length > 0
      ? [
          {
            kind: "choice" as const,
            key: "left",
            label: consequence,
            tone: "danger" as const,
            required: true,
            checked: agreed === consequence,
            disabled: removing,
            onCheckedChange: (on: boolean) => setAgreed(on ? consequence : null),
          },
        ]
      : []),
    ...(stored
      ? secretsConsequences(stored, keeping, {
          checked: deleting,
          disabled: removing,
          onCheckedChange: setDeleting,
        })
      : []),
  ];

  return (
    <Modal
      open
      onClose={onClose}
      title={`Remove ${key}`}
      dismissable={!removing}
      footer={
        <>
          <Button variant="secondary" onClick={onClose} disabled={removing}>
            Cancel
          </Button>
          <Button
            variant="danger"
            onClick={() => void remove()}
            disabled={!ready || !confirmed}
            loading={removing}
          >
            Remove model
          </Button>
        </>
      }
      // WHAT THE LAST CHECK OF THE MOVES SAID, and what a removal came to.
      outcome={
        <div className="models-stack">
          {load.kind === "ready" && check.kind === "refused" ? (
            <Callout variant="danger" title="This cannot be removed as it stands" live="polite">
              {check.message}
            </Callout>
          ) : null}
          {notice ? (
            <Callout variant="danger" title={notice.title} live="polite">
              {notice.words}
            </Callout>
          ) : null}
        </div>
      }
    >
      {load.kind === "loading" ? (
        <Skeleton variant="text" rows={2} label={`Finding what uses ${key}`} />
      ) : load.kind === "failed" ? (
        <Callout variant="danger" title="The removal could not be prepared">
          {load.message}
        </Callout>
      ) : (
        <div className="models-stack">
          {refs.length === 0 ? (
            <Text as="p" variant="body">
              Nothing uses this model.
            </Text>
          ) : (
            <>
              <Text as="p" variant="body">
                {usedByWords(refs, fleets)}
              </Text>
              <FormField
                label={refs.length === 1 ? "Move it to" : "Move them to"}
                labelAction={
                  refs.length > 1 ? (
                    <Button
                      variant="ghost"
                      size="small"
                      aria-expanded={each}
                      aria-controls={listId}
                      onClick={() => setEach((open) => !open)}
                    >
                      {refs.some((r) => r.at.seat) ? "Choose per seat" : "Choose for each"}
                    </Button>
                  ) : undefined
                }
              >
                {(field) => (
                  <Select
                    id={field.id}
                    value={shared}
                    placeholder={unchosen ? "Choose a model" : "Different for each"}
                    options={[...modelOptions(common), LEAVE_UNSET]}
                    disabled={removing}
                    onChange={(next) =>
                      setChoices(
                        Object.fromEntries(refs.map((ref) => [refId(ref), choiceOf(String(next))])),
                      )
                    }
                  />
                )}
              </FormField>
              {each ? (
                <ul id={listId} className="models-repoint" aria-label="Each place">
                  {refs.map((ref) => {
                    const id = refId(ref);
                    const name = names.get(id) ?? "";
                    return (
                      <li key={id} className="models-repoint__row">
                        <span className="models-repoint__name">{name}</span>
                        <Select
                          ariaLabel={`Where ${name} moves`}
                          value={valueOf(choices[id])}
                          placeholder="Choose a model"
                          options={optionsFor(ref, key, models)}
                          disabled={removing}
                          onChange={(next) =>
                            setChoices((c) => ({ ...c, [id]: choiceOf(String(next)) }))
                          }
                        />
                      </li>
                    );
                  })}
                </ul>
              ) : null}
            </>
          )}
          {consequences.length > 0 ? (
            <ConsequenceList
              heading="When you remove it"
              divided={refs.length > 0}
              items={consequences}
            />
          ) : null}
        </div>
      )}
    </Modal>
  );
}
