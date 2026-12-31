/**
 * Connecting an integration, from the requirement list the engine answers.
 *
 * NOTHING ABOUT ANY THIRD-PARTY APP IS IN THIS FILE. Every label, every help
 * line, every link to an app's own page arrives on the requirement, so adding
 * an integration is a Go change and no screen work at all. That is the one
 * structural difference from the console, where each app's fields are inline
 * in a single very long component and the seventh cost as much as the first.
 *
 * # A secret is never rendered
 *
 * No route here returns a credential, so there is no masked value to show and
 * nothing to reveal. What a field shows instead depends on how the value is
 * kept:
 *
 *   - A field pointing at the sealed store opens showing the `${VAR}` it
 *     names, because that IS what the document holds.
 *   - A field holding a hand-written LITERAL opens EMPTY, with the dots as
 *     its placeholder — the box says a credential is held and contains
 *     nothing, so typing produces exactly what was typed. See [HELD] for
 *     what putting the dots in the value cost.
 *   - A MINTABLE credential has no row at all: it is dropped from the form
 *     by shownField, because asking a person to invent a shared token is
 *     asking them to invent a password, and the engine generates it on
 *     submit. The one exception is a minted value with a PUBLIC half a person
 *     has to carry to the app (a key whose public half the app must be
 *     given): once minted, its row shows the engine's rendering of that half,
 *     never an input.
 *
 * There is no Replace control. Typing over a field is what replaces what it
 * holds, and an untouched one is not submitted.
 *
 * # It submits what changed, once per surface
 *
 * A section with nothing new is not written at all: seed() fills the form
 * from what the engine reports, so a value equal to that is one nobody
 * changed — and every submitted section is a revision and an epoch, because
 * nothing on the write path compares before writing. Each section that DOES
 * have something goes in one request, in which the engine seals the
 * credentials, patches the document and advances the epoch in that order, so
 * there is no state where this dialog holds a credential across two calls and
 * no way for a closed tab to leave the write half done.
 */

import {
  Fragment,
  useCallback,
  useEffect,
  useId,
  useMemo,
  useRef,
  useState,
  type ReactNode,
} from "react";
import {
  ASIDE_LAYOUT_SPLIT_REM,
  AsideLayout,
  Button,
  Callout,
  CodeBlock,
  Disclosure,
  FormField,
  InlineCode,
  Link,
  Tag,
  useToast,
  ValueField,
  type ValueFieldKind,
} from "@crewlethq/ui";
import { marked, paths, Problems, withProblems } from "~/ui/Problems.tsx";
import { FixAtVendor, VerdictResult } from "./VerdictResult.tsx";
import { untilReady } from "./untilReady.ts";
import { pathSegment, rest, RestError } from "~/protocol/index.ts";
import type { SetupConsentSignIn } from "~/contract/setup.ts";
import { useAfterPress } from "~/lib/afterPress.ts";
import { useLeaveGuard } from "~/app/router.tsx";
import { ConfirmModal } from "~/components/Modal.tsx";
import { isWholeReference } from "~/lib/references.ts";
import { alongTo, movedFrom } from "./moved.ts";
import { wrongForm } from "./wrongForm.ts";
import { asSentence, listed } from "~/lib/format.ts";
import { refusalText } from "~/lib/refusal.ts";
import { useSecretNames } from "~/lib/useSecretNames.ts";
import type {
  SetupRequirement,
  SetupRequirementKind,
  SetupSeatState,
  SetupToolState,
  SetupVerdict,
} from "~/protocol/index.ts";
import type { ConfigProblem } from "~/protocol/types.ts";
import { href } from "~/app/router.tsx";
import { useAssistantDraft, useDraftState, writeVia } from "~/app/assistant/draft.ts";
import { clearSpotlight, useSpotlight } from "~/app/assistant/spotlight.ts";
import {
  fileFilled,
  formSlot,
  fileSaved,
  heldFile,
  letGo,
  onHandedFile,
  readFile,
  type HandedFile,
} from "~/lib/desktop/handoff.ts";
import { Spotlit } from "~/components/Spotlit.tsx";
import { SETUP_ASSISTANT_HELP, setupDraftFields } from "./setupDraft.ts";
import { VendorWords } from "~/ui/VendorWords.tsx";
import { fillTemplate, midSentence, placesIn, settledBy, vendorLink } from "./places.ts";
import { LiveBlock, useMintFirst } from "./LiveBlock.tsx";
import { NeedsFirst, SetupStepsAside, SetupStepsSheet } from "./SetupSteps.tsx";
import { RedirectStep } from "./RedirectStep.tsx";
import { useNarrowerThan } from "~/lib/useNarrowerThan.ts";
import { useWaiting } from "~/lib/waiting.ts";
import { agentAddress, type ConnectionTo } from "./integrations/address.ts";
import "~/styles/integrations.css";

/** What the engine answers a submission with. */
interface Submitted {
  revision_id: string;
  wrote_secrets?: string[];
  reloaded?: boolean;
  state?: SetupToolState;
}

/**
 * Which requirements a dialog shows, and in what order.
 *
 * ONE LIST, whether somebody is connecting the app or changing it afterwards.
 * It used to be two — the connect fields alone while connecting, everything
 * once configured — and the two forms behind one dialog were the bug: the
 * settings form of an app was a screen its operator had never seen, with
 * fields that appeared from nowhere and a title still reading Connect.
 *
 * CONNECT FIELDS COME FIRST. That is what the split was really protecting: a
 * form that opens by asking which seat an alert wakes asks the second
 * question before the first is answered. Ordering answers it without hiding
 * anything, so the person pasting an API key still finds it at the top and
 * the person changing the fallback seat can reach it at all.
 *
 * IT DOES NOT NARROW TO ONE FINDING, and that is a decision rather than a
 * gap. This took a `blocks` argument and filtered to the requirements whose
 * own `blocks` named that finding, so pressing Fix on a failing row opened the
 * two inputs that mattered. The Fix control is gone: a tile's one action —
 * Continue for a form left unfinished, Rotate token for a credential the
 * vendor refused or is about to — opens the same settings, never a narrowed
 * copy (see `actionFor` in integrations/catalogue.tsx). A rotation changes the words the
 * dialog opens with (`rotate`), not which fields it shows.
 *
 * So nothing ever passed an argument, and the branch could not be reached.
 * Collapsed rather than left half-wired: a knob with no caller is
 * indistinguishable to the next reader from one whose caller nobody found, and
 * this one read as a feature somebody had merely failed to hook up.
 *
 * The SERVER's join is untouched and is not this: `setup.Requirement.Blocks`
 * has its own caller in setupapi's own suite, which checks that every vendor
 * has a credential field claiming `credential_missing` so that a row asking
 * for a credential cannot offer every field except the credential. That
 * invariant is worth keeping whether or not a screen narrows on it, and it is
 * what a Fix control would be rebuilt on.
 */
export function fieldsFor(reqs: SetupRequirement[]): SetupRequirement[] {
  // A STABLE PARTITION, so within each group the app's own declared order
  // survives. An app that declares no connect fields is one whose every
  // field is part of connecting, and this is then the list unchanged.
  return [...reqs.filter((r) => r.connect), ...reqs.filter((r) => !r.connect)];
}

/**
 * A refusal about one field, by the config path the engine names, and what to
 * say beside it: a literal where a `${VAR}` belongs, or a value the engine
 * will not store as typed (`invalid_input`, said in the engine's words).
 */
function fieldRefusal(err: RestError): { path: string; said: string } | undefined {
  const path = String(err.body.path ?? "");
  if (path === "") return undefined;
  if (err.code === "literal_in_config") {
    return {
      path,
      said:
        "The company configuration holds a value at " +
        path +
        " rather than a ${VAR} reference, so there is no variable to store the " +
        "credential in. Clear it in Configuration, then try again.",
    };
  }
  if (err.code === "invalid_input") {
    return { path, said: err.detail || err.hint || "This value cannot be stored as typed." };
  }
  return undefined;
}

/** The languages of a text that prints its answer as it runs (`module.Language.Prints`). */
const SCRIPTS: ReadonlySet<string> = new Set(["sh", "sql"]);

/**
 * A field's words: its hint, then More and the check note behind a disclosure.
 * One renderer for an input and a minted key's shell block alike.
 */
export function FieldHelp({
  r,
  fill,
  resolveUrl,
}: {
  r: SetupRequirement;
  /** The form's `{field}` filling ([fillTemplate]). */
  fill: (text: string) => string;
  /** A link's address with the form's values filled in, "" until it can be ([vendorLink]). */
  resolveUrl: (url: string) => string;
}) {
  const more = (r.more ?? []).length > 0;
  // THE SAME WORDS WHATEVER THE FIELD HOLDS: a connected app's settings are
  // the form its operator connected it with, and what a field holds is said
  // by the box, never by its help.
  return (
    <span className="int-help">
      <span>
        <VendorWords text={r.hint} fill={fill} resolveUrl={resolveUrl} />
      </span>
      {(more || r.check_note) && (
        <Disclosure title="More" size="compact" flush headingLevel="none">
          <span>
            {more && <VendorWords text={r.more} fill={fill} resolveUrl={resolveUrl} />}
            {more && r.check_note && " "}
            {r.check_note && marked(fill(r.check_note))}
          </span>
        </Disclosure>
      )}
    </span>
  );
}

/** The kit's input for a requirement's kind: a toggle is a two-way choice. A
 * `consent` requirement is a sign-in and a `redirect` one an address to
 * register, never a value ([ConsentSignIn], [RedirectStep]). */
export function valueKind(
  kind: Exclude<SetupRequirementKind, "consent" | "redirect">,
): ValueFieldKind {
  return kind === "toggle" ? "choice" : kind;
}

/**
 * The kit's input for one requirement: [valueKind], except that a value
 * spanning lines (a PEM key, a list, `multiline`) is a box that keeps them. A
 * password input strips every line break from a paste, which is how a pasted
 * .p8 key reached the engine as one line and was refused.
 */
export function fieldKind(r: SetupRequirement): ValueFieldKind {
  if (r.multiline) return r.kind === "secret" ? "secret-multiline" : "multiline";
  return valueKind(r.kind as Exclude<SetupRequirementKind, "consent" | "redirect">);
}

/**
 * What an empty box shows of the value the app writes. AN ADDRESS WITHOUT ITS
 * SCHEME, which the kit's box draws in front of it and would say twice.
 */
export function exampleIn(r: SetupRequirement): string | undefined {
  return fieldKind(r) === "url" ? r.example?.replace(/^https:\/\//i, "") : r.example;
}

/**
 * What a box now holds, as this form's answer. A SCHEME ALONE IS NO ADDRESS: the
 * kit's box draws `https://` in front of what is typed, and an emptied one
 * reports that and nothing after it.
 */
export function answerIn(r: SetupRequirement, held: string): string {
  return fieldKind(r) === "url" && held === "https://" ? "" : held;
}

/** The root font size in px, which the layout's rem split is read in. */
function remPx(): number {
  return Number.parseFloat(getComputedStyle(document.documentElement).fontSize) || 16;
}

/**
 * Whether a requirement is a row on the form at all.
 *
 * A HIDDEN field is written without being asked for, and a MINTABLE
 * credential has nothing for a person to type. Neither is rendered, and
 * neither may be COUNTED: the fold said "More settings (5)" over two inputs,
 * because the count came from the requirement list and the rendering from
 * this rule. Both read it now.
 */
export function shownField(r: SetupRequirement, answered: Answered): boolean {
  if (r.hidden) return false;
  if (r.kind === "secret" && r.mintable && !publicView(r)) return false;
  return gateOpen(r, answered);
}

/**
 * What a person may see of a minted value, or undefined: the engine's own
 * rendering of its public half, sent once the value is minted. Its row shows
 * that and is never an input.
 */
export function publicView(r: SetupRequirement): SetupRequirement["public"] {
  return r.kind === "secret" && r.mintable ? r.public : undefined;
}

/** Whether a requirement is a credential a person types, and may keep in Secrets instead. */
function keepable(r: SetupRequirement): boolean {
  return r.kind === "secret" && !r.sealed_only && !publicView(r);
}

/**
 * Where a credential may be kept instead. ONE LINE: a paragraph at a form's foot is
 * read once, and competes with the fields for the same attention.
 */
function KeptInSecrets() {
  return (
    <p className="int-form-note">
      <span>
        Tip: keep credentials in{" "}
        <a className="prose-link" href={href(["settings", "secrets"])}>
          Secrets
        </a>{" "}
        and reference them here as {"${NAME}"}.
      </span>
    </p>
  );
}

/** What another field currently holds on this form. See [gateOpen]. */
export type Answered = (field: string) => string;

/**
 * Whether a requirement is asked for, as the form's answers now stand.
 *
 * A FIELD ASKED UNDER AN ANSWER, not in general. An organization's token
 * is one: choose "every repository in the organization" and it is the one
 * thing standing between that answer and its being true; choose the other and
 * it is a credential the company never uses. Always asked, it blocked a
 * connect that needed nothing, and optional it let a choice be stored that
 * could not be carried out.
 *
 * READ FROM THE FORM, never from what is stored. The gating field is being
 * answered in this same dialog, so the stored value is the one being
 * replaced: gating on it would hide the token behind the choice the operator
 * just moved away from. (The server checks the same condition against the
 * submission, for the same reason — see refuseUngated.)
 *
 * THE RESOLVER IS NOT OPTIONAL, and it was. A default of "no answers, so the
 * gate is shut" looks harmless and is the bug it caused: one render site
 * asked whether to draw a field WITHOUT passing answers, read its own gate as
 * closed, and the organization token never appeared however the choice beside
 * it was set — while the list that decides the fold, a metre away, had the
 * answers and said show it. Two rules for one question, disagreeing silently.
 *
 * Required, every caller is a compile error until it says what the form
 * holds, which is the only way this question has an answer at all.
 */
export function gateOpen(r: SetupRequirement, answered: Answered): boolean {
  return !r.asked_when || r.asked_when.in.includes(answered(r.asked_when.field));
}

/** Whether a form offers a requirement's Test, given what it now holds. */
export function testOffered(r: SetupRequirement, answered: Answered): boolean {
  return !!r.checkable && (!r.check_when || r.check_when.in.includes(answered(r.check_when.field)));
}

/** Whether a kind is a step at the vendor, holding no value (`setup.Kind.AtVendor`). */
export function atVendor(kind: SetupRequirementKind): boolean {
  return kind === "consent" || kind === "redirect";
}

/** Whether a requirement must be answered, given what the form now holds. */
export function neededField(r: SetupRequirement, answered: Answered): boolean {
  // A STEP AT THE VENDOR IS NO ANSWER a save waits for: a sign-in, an address.
  return r.required && !atVendor(r.kind) && gateOpen(r, answered);
}

/**
 * Whether an empty answer here holds a save: needed, and not printed by a block
 * the person runs at the app, which is drawn from what is saved
 * (`setup.Requirement.PrintedBy`). Such a value is needed to finish only.
 */
export function holdsSave(r: SetupRequirement, answered: Answered): boolean {
  return neededField(r, answered) && !r.printed_by;
}

/**
 * What a save leaves to do at the app, from a section's requirements before and
 * after it: the blocks whose text changed under a printed value already pasted,
 * to run again (`rerun`, by field), and whether a printed value is still to
 * paste (`pending`). Either keeps the form open on the block.
 */
export function outsideAfterSave(
  before: SetupRequirement[],
  after: SetupRequirement[],
): { rerun: string[]; pending: boolean } {
  const pasted = (block: string) => after.some((p) => p.printed_by === block && p.present);
  const rerun = after
    .filter((b) => publicView(b) !== undefined && pasted(b.field))
    .filter((b) => before.find((o) => o.field === b.field)?.public?.text !== b.public?.text)
    .map((b) => b.field);
  return { rerun, pending: after.some((r) => !!r.printed_by && r.required && !r.present) };
}

/** The Test control's name, for what it checks: a connection, or one key or several. */
export function checkLabel(r: SetupRequirement): string {
  if (r.kind !== "secret") return "Test connection";
  return r.check_with && r.check_with.length > 0 ? "Test keys" : "Test key";
}

/** Why a Test cannot run yet, given the labels of what it still needs, or undefined. */
export function checkBlocked(r: SetupRequirement, missing: string[]): string | undefined {
  if (missing.length === 0) return undefined;
  if (r.kind !== "secret") return `Fill in ${listed(missing)} to test the connection`;
  if (r.check_with && r.check_with.length > 0)
    return `Fill in ${listed(missing)} to test the keys together`;
  return "Type or paste a key to test it";
}

/**
 * The two halves of a form: what connects the app, and what configures what
 * happens over the connection.
 *
 * THE SECOND HALF IS FOLDED AWAY, and that is the difference between this
 * dialog and the console's. An app that sends alerts asks for its keys to
 * connect, and then for what becomes of each delivery. Putting both in one
 * column made connecting an app look like filling
 * in a configuration file, whichever button opened it.
 *
 * An app that declares no connect fields has one group and no disclosure:
 * every field is part of connecting, so there is nothing to fold.
 */
export function splitFields(
  reqs: SetupRequirement[],
  answered: Answered,
  again: (r: SetupRequirement) => boolean = () => false,
): {
  connect: SetupRequirement[];
  more: SetupRequirement[];
} {
  // WHAT IS RENDERED, on both sides of the fold. See [shownField].
  const shown = reqs.filter((r) => shownField(r, answered) || again(r));
  if (!shown.some((r) => r.connect)) return { connect: shown, more: [] };
  // WHAT THE APP CANNOT WORK WITHOUT IS NEVER FOLDED. Folded, a needed field
  // was a closed "More settings" over a field the engine then refused the save
  // for, by a config path nobody could find on the form.
  const upFront = (r: SetupRequirement) => r.connect || neededField(r, answered) || again(r);
  return { connect: shown.filter(upFront), more: shown.filter((r) => !upFront(r)) };
}

/**
 * What a stored credential shows in its input when there is nothing true to
 * put there.
 *
 * A credential that lives in the sealed store is REFERENCED from the config
 * as `${NAME}`, and the engine sends that reference back: it is a name, not a
 * secret, and showing it is how an operator can tell they are editing a
 * pointer rather than about to replace the credential behind it. Everything
 * this dashboard writes takes that shape, so this placeholder is for the one
 * case that does not: a company that hand-wrote a LITERAL into its config
 * document. There the engine sends nothing, correctly, and an empty box under
 * a required label would read as an unanswered question on a form that is
 * already complete.
 *
 * A PLACEHOLDER, NEVER A VALUE. It used to be seeded into the form as the
 * field's actual value, with payloadFor guarding on an exact string compare
 * against these sixteen characters — so anything that left the box holding
 * something else submitted the WHOLE string as the credential. Two ordinary
 * gestures did: clicking into the masked box and typing without select-all,
 * which inserts at the caret; and the `${NAME}` completion, which keeps
 * everything before the `$` and so produces dots followed by a reference,
 * still rendered as dots because it is not a whole reference. The engine has
 * no net for either — a value that is not a whole reference is sealed as the
 * credential, by name.
 *
 * So the box is genuinely empty and this is what it shows when empty. Any
 * keystroke then produces exactly what was typed, and "nothing was typed" is
 * an empty string rather than a string that has to be recognised.
 */
export const HELD = "••••••••••••••••";

/** What an empty needed answer says under its field. */
const NEEDED = "Fill this in to continue.";

/**
 * How a field's value is addressed in this form: scoped to its section, because
 * a field NAME is not unique across a tool and its agents.
 */
function valueKey(section: SetupSection, r: SetupRequirement): string {
  return `${sectionKey(section)}:${r.field}`;
}

/** A section's identity: the vendor, plus the seat when there is one. */
function sectionKey(section: SetupSection): string {
  return section.seat ? `${section.tool.key}/${section.seat}` : section.tool.key;
}

/**
 * The roster row a seat section is for.
 *
 * The section names a handle; everything else about that agent, whether it is
 * finished and where its own deliveries arrive, is on the tool's roster.
 */
function seatOf(section: SetupSection): SetupSeatState | undefined {
  if (section.seat === undefined) return undefined;
  return (section.tool.seats ?? []).find((s) => s.handle === section.seat);
}

/**
 * Whether a credential is held that its box says nothing of but that: a literal
 * the engine never sends, or one kept for an agent alone, which takes no name.
 */
function onlyHeld(r: SetupRequirement): boolean {
  return r.kind === "secret" && r.present && (!r.value || r.sealed_only === true);
}

/** A section's requirements in a tool state a write answered, [] without one. */
function requirementsOf(
  section: SetupSection,
  state: SetupToolState | undefined,
): SetupRequirement[] {
  if (!state) return [];
  if (section.seat === undefined) return state.requirements;
  return (state.seats ?? []).find((s) => s.handle === section.seat)?.requirements ?? [];
}

/** One engine surface inside a tool's dialog. */
export interface SetupSection {
  /** The surface's own name, or the agent's in its section. */
  name: string;
  tool: SetupToolState;
  /**
   * The seat this section is for, on a third-party app whose credentials
   * live on the seat. Its requirements replace the tool's, and the
   * submission names it.
   */
  seat?: string;
}

export function SetupForm({
  sections,
  title,
  head,
  stepsOpen,
  onStepsOpen,
  rotate,
  rotateAt,
  atSignIn = false,
  signInOnly = false,
  to,
  onClose,
  onDone,
  onKeyMade = onDone,
}: {
  /**
   * The surfaces this tool is made of, usually one. Each section submits to
   * its own vendor block, which is what keeps every write atomic on the thing
   * it changes.
   */
  sections: SetupSection[];
  /** The tool's own name, which the catalogue has and the API does not. */
  title: string;
  /** The integration's header, drawn in the form's column so the steps start level with it. */
  head?: ReactNode;
  /** A person's choice of the Setup steps, null until made; held by the page for its view. */
  stepsOpen?: boolean | null;
  onStepsOpen?: (open: boolean) => void;
  /**
   * Set when the form was opened by Rotate token: the engine's sentence on
   * which credential the vendor refused or is about to (a
   * `credential_rejected` or `credential_expiring` finding).
   *
   * THE SAME FORM, NOT A NARROWED ONE — see [fieldsFor] on why the dialog no
   * longer filters to one finding. What a rotation changes is the WORDS: the
   * title names the gesture, the reason is said first, and the one thing to
   * do — type the new value over the held one — is said beside it, because a
   * credential field that opens empty over a held value looks like one that
   * holds nothing. Submitting is then the ordinary save, which seals the new
   * value and re-activates the revision; the engine answers `reloaded`, and
   * the toast says the credentials were rotated.
   */
  rotate?: string;
  /** Where the settings hold the key to replace, where the reason names one: its field is brought in view. */
  rotateAt?: string | undefined;
  /** Set when the form was opened to sign in: its row is brought in view, and its button focused. */
  atSignIn?: boolean;
  /**
   * The company's document is written elsewhere, so the sign-in is all there is to do here: it
   * changes nothing in the document, and everything else on the form would.
   */
  signInOnly?: boolean;
  /**
   * What the connection being made is to, where its name doesn't say it: until it
   * is made, the engine is told on every request.
   */
  to?: ConnectionTo;
  onClose: () => void;
  /**
   * The write landed. A returned promise is the wait for the page's readings
   * to show it: the form stays in its busy state until it settles, so the page
   * never redraws from a reading that predates the write.
   */
  onDone: () => void | Promise<void>;
  /**
   * A key a block needs was made as the form opened (`mint_first`), and nothing is
   * saved yet: read the form again. `onDone` where a write ends nothing.
   */
  onKeyMade?: () => void | Promise<void>;
}) {
  const waiting = useWaiting();
  const toast = useToast();
  const headingId = useId();
  // THE NAMES THIS COMPANY HOLDS, so typing `$` in any box offers them.
  const { names: secretNames, refresh: refreshSecrets } = useSecretNames();
  // CONNECTING is "no section here is configured yet". It no longer decides
  // which fields the form shows — that is one list either way — only what
  // the dialog is CALLED and what its button says, which have to agree: a
  // title reading Connect over a Save button is the wrong promise, and was
  // what this dialog did.
  //
  // `sections.length > 0` because EVERY() IS TRUE OF NOTHING: a tool whose
  // setup read was refused, or that this build has no requirements for,
  // arrives with no sections at all, and an empty list called itself
  // unconfigured. The dialog then said "Connect X" with a Connect button
  // over a connected integration.
  //
  // ONE AGENT'S OWN FORM AT A MODULE is a form of its own, about that agent
  // alone: what it says and asks is the agent's, and saving it turns the
  // agent on.
  const alone = sections.length === 1 && seatOf(sections[0]!)?.module ? sections[0]! : undefined;
  const agent = alone && seatOf(alone);
  const connecting = agent
    ? !agent.enrolled
    : sections.length > 0 && sections.every((section) => !section.tool.configured);

  // WHAT HAS TO BE CHOSEN ON THE AGENTS TAB FIRST, for an agent that can't be on
  // without it: the engine would refuse the save, so it is not offered.
  const turnsOn = agent?.module?.turns_on;
  const first = turnsOn?.held ? `Choose ${turnsOn.choose} on the Agents tab first` : undefined;

  // WHOSE THE FORM IS, in its heading and in what a save says.
  const called = alone ? `${alone.name} on ${title}` : title;

  // What each section asks.
  const ownBy = useMemo(() => {
    const out = new Map<string, SetupRequirement[]>();
    for (const section of sections) {
      const reqs =
        section.seat === undefined
          ? section.tool.requirements
          : ((section.tool.seats ?? []).find((s) => s.handle === section.seat)?.requirements ?? []);
      const asked = signInOnly ? reqs.filter((r) => r.kind === "consent") : reqs;
      out.set(sectionKey(section), fieldsFor(asked));
    }
    return out;
  }, [sections, signInOnly]);

  // ONE INTRO PER DISTINCT SENTENCE: two surfaces of one tool each carry
  // their own summary.
  const intros = useMemo(() => {
    const seen = new Set<string>();
    return (alone ? [] : sections)
      .map((section) => section.tool.summary ?? "")
      .filter((text) => text !== "" && !seen.has(text) && seen.add(text));
  }, [sections, alone]);
  // THE ONE RISK EACH TOOL'S CREDENTIAL CARRIES, said above the first field
  // rather than under the field it is about, where it was one more sentence
  // in a paragraph nobody finished.
  // WHAT TO DO AT THE APP FIRST, from the one surface that says it.
  const steps = useMemo(() => {
    const all = agent
      ? (agent.module?.steps ?? [])
      : (sections.find((section) => (section.tool.prepare ?? []).length > 0)?.tool.prepare ?? []);
    // NOTHING TO DO where all there is says what to connect first, and it is.
    return all.every((step) => step.needs && step.connected) ? [] : all;
  }, [sections, agent]);
  // OPEN UNTIL THE FORM IS FINISHED, put away once it is: the steps are the
  // work of connecting, half set up included, and noise to someone changing
  // a setting later. A person's own choice wins.
  const unfinished =
    connecting || (agent ? !agent.satisfied : sections.some((section) => !section.tool.satisfied));
  const [ownChoice, setOwnChoice] = useState<boolean | null>(null);
  const chosen = onStepsOpen ? (stepsOpen ?? null) : ownChoice;
  const chooseSteps = onStepsOpen ?? setOwnChoice;
  // BESIDE THE FORM WHERE THE PANE HAS ROOM, at the width the layout itself
  // splits at, so the two never disagree; a side sheet from the title row
  // where it has none.
  const formRef = useRef<HTMLFormElement | null>(null);
  const narrow = useNarrowerThan(formRef, ASIDE_LAYOUT_SPLIT_REM.pane * remPx());
  const beside = steps.length > 0 && !narrow;
  // The surfaces whose hooks a person has to register by hand.
  //
  // THE COMPANY'S ALONE: an agent's own address is in the steps of its form.
  const manual = useMemo(
    () =>
      sections.filter(
        (section) =>
          section.seat === undefined && section.tool.public_url && !section.tool.can_provision,
      ),
    [sections],
  );

  const spot = useSpotlight();
  const [values, setValues] = useDraftState<Record<string, string>>(() => {
    const initial: Record<string, string> = {};
    for (const section of sections) {
      for (const r of ownBy.get(sectionKey(section)) ?? []) {
        // AN AGENT'S HIDDEN SWITCH opens on, whatever it is now, since saving
        // its form is what turns it on.
        seed(initial, section, r, alone ? !r.hidden : section.tool.configured);
      }
    }
    return initial;
  });

  // WHAT WAS TYPED AND NOT SAVED asks before the page is left. Cancel says it itself, and
  // a form that opened with its defaults has nothing of anybody's in it.
  const [kept, setKept] = useState(values);
  const [leaving, setLeaving] = useState<null | (() => void)>(null);
  const typed = Object.keys(values).some(
    (key) => (values[key] ?? "").trim() !== (kept[key] ?? "").trim(),
  );
  useLeaveGuard(
    typed
      ? (_to, leave) => {
          setLeaving(() => leave);
          return true;
        }
      : null,
  );

  // WHAT ANOTHER FIELD HOLDS RIGHT NOW, for a gated requirement. See
  // [gateOpen]: the gating field is being answered in this same dialog, so
  // the stored value is the one being replaced and reading it would hide the
  // gated field behind the choice somebody just moved away from.
  //
  // Per section, because a gate names a field WITHIN its own surface and the
  // value map is keyed by section — two tools may both have a `token`.
  const answeredIn = useCallback(
    (section: SetupSection, reqs: SetupRequirement[]): Answered => {
      // A FIELD NOT ASKED FOR HAS NO ANSWER, whatever its box still holds, so a
      // gate behind a shut gate is shut (as `setup.Requirement.Asked` has it).
      const answered: Answered = (field) => {
        const r = reqs.find((other) => other.field === field);
        return r && gateOpen(r, answered) ? (values[valueKey(section, r)] ?? "") : "";
      };
      return answered;
    },
    [values],
  );
  // WHAT WAS GIVEN FOR ANOTHER ADDRESS than the form now holds, and is entered again: why, or
  // "". The raw boxes, since a key is held to it whether or not an answer asks for it now.
  const againIn = useCallback(
    (section: SetupSection, reqs: SetupRequirement[], r: SetupRequirement): string =>
      movedFrom(r, reqs, (field) => {
        const other = reqs.find((o) => o.field === field);
        return other ? (values[valueKey(section, other)] ?? "") : "";
      }),
    [values],
  );
  // WHAT A LIVE BLOCK IS DRAWN FROM, as typed: the engine redraws it from these.
  function typedIn(section: SetupSection, fields: string[]): Record<string, string> {
    const answered = answeredIn(section, ownBy.get(sectionKey(section)) ?? []);
    return Object.fromEntries(fields.map((field) => [field, answered(field).trim()]));
  }
  // A KEY A BLOCK NEEDS IS MADE WHEN THE FORM OPENS (`mint_first`), so the block
  // shows before anything is saved.
  const minting = useMemo(
    () =>
      sections.map((section) => ({
        kind: section.tool.key,
        ...(section.seat ? { seat: section.seat } : {}),
        requirements: ownBy.get(sectionKey(section)) ?? [],
      })),
    [sections, ownBy],
  );
  const refresh = useCallback(async () => {
    await onKeyMade();
  }, [onKeyMade]);
  const mintFailed = useMintFirst(minting, refresh, to);
  const grouped = useMemo(
    () =>
      sections
        .map((section) => {
          const own = ownBy.get(sectionKey(section)) ?? [];
          const again = (r: SetupRequirement) => againIn(section, own, r) !== "";
          return { section, ...splitFields(own, answeredIn(section, own), again) };
        })
        .filter((g) => g.connect.length > 0 || g.more.length > 0),
    [sections, ownBy, answeredIn, againIn],
  );
  const folded = useMemo(
    () => grouped.flatMap(({ section, more }) => more.map((r) => ({ section, r }))),
    [grouped],
  );
  const keptUpFront = grouped.some(({ connect }) => connect.some(keepable));

  /**
   * Whether this field still holds exactly what the engine reports.
   *
   * WHAT THE ENGINE HOLDS, not what the form shows. A DEFAULT is not an
   * unchanged value: seed offers one only where the company has answered
   * nothing, so submitting it is how the answer gets written — a hidden
   * `enabled: true` is the whole of what turns a block on, and treating it
   * as untouched would make a connect submit nothing at all.
   */
  function unchanged(r: SetupRequirement, value: string): boolean {
    return r.value !== "" && value === r.value;
  }

  function seed(
    initial: Record<string, string>,
    section: SetupSection,
    r: SetupRequirement,
    configured: boolean,
  ): void {
    {
      const key = valueKey(section, r);
      if (r.kind === "toggle") {
        // A configured app opens on ITS OWN STATE, so a paused integration
        // no longer opens showing On and re-enables itself on the next Save.
        // ONE NOBODY HAS CONFIGURED opens on what the engine declares: on
        // for the app itself, since nobody connects one to leave it off, and
        // off for what a person has to choose (agents reading an account's IAM).
        initial[key] = (configured ? r.value : r.default) === "false" ? "false" : "true";
        return;
      }
      // WHAT THIS COMPANY ALREADY ANSWERED, so the form is an edit of a
      // configuration rather than a blank one over it. Without this the
      // dialog offered "Choose one" over a region and a fallback seat the
      // document held, and saving it blanked both.
      //
      // A CREDENTIAL SHOWS ITS REFERENCE, or that it is held.
      //
      // `value` on a secret is a `${NAME}` and never the credential: the
      // engine puts a whole reference on the wire and nothing else, so a
      // field pointing at the sealed store opens naming the entry it reads.
      // Only a hand-written LITERAL arrives with no value, and that is what
      // the dots are for. See [HELD].
      if (onlyHeld(r)) {
        // NOTHING IN THE BOX. That a credential is held is shown by the
        // placeholder — see [HELD] for what seeding the dots as the value
        // cost.
        return;
      }
      if (r.value) {
        initial[key] = r.value;
        return;
      }
      // A DEFAULT ONLY WHERE THERE IS NOTHING. A field this company has
      // already answered keeps its answer; offering the default over it
      // would quietly propose changing a working setting to the common
      // one. And it is seeded into the form rather than assumed on the
      // far side, so what is submitted is what was on screen.
      if (r.default && !r.present) {
        initial[key] = r.default;
      }
    }
  }
  const [busy, setBusy] = useState(false);
  // The disclosure is closed until somebody opens it, or until a submission
  // is refused for a field inside it, unless what the form was opened for is there.
  const [moreOpen, setMoreOpen] = useState(() =>
    folded.some(({ r }) =>
      r.kind === "consent" ? atSignIn : rotateAt !== undefined && r.config_path === rotateAt,
    ),
  );
  const onMoreToggle = (e: React.SyntheticEvent<HTMLDetailsElement>) => {
    setMoreOpen(e.currentTarget.open);
  };
  const [error, setError] = useState("");
  // Where at the app the refusal in the banner is put right, "" where it names no page.
  const [fixAt, setFixAt] = useState("");
  // Whose key the refusal in the banner is about ([sectionKey]), "" for no one's.
  const [keyOf, setKeyOf] = useState("");
  // WHAT THE APP SAID about the value in each credential box, by value key.
  const [verdicts, setVerdicts] = useState<Record<string, SetupVerdict | Testing>>({});
  // THE CHECK EACH ANSWER IS WAITED FOR FROM, by value key: typing over what one was
  // sent with, or closing the form, lets go of it.
  const checking = useRef(new Map<string, symbol>());
  useEffect(() => {
    const all = checking.current;
    return () => all.clear();
  }, []);
  // Whether a save waits for the module's program, which is getting ready ([untilReady]).
  const [savesLater, setSavesLater] = useState(false);
  const closed = useRef(false);
  useEffect(() => {
    closed.current = false;
    return () => {
      closed.current = true;
    };
  }, []);
  // AN ANSWER IS BROUGHT IN VIEW WITH THE BUTTONS under it, which it moves down.
  const [tested, setTested] = useState(0);
  const footRef = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (tested > 0) footRef.current?.scrollIntoView?.({ block: "nearest" });
  }, [tested]);
  const [fieldErrors, setFieldErrors] = useState<Record<string, string>>({});
  // MARKS OF THE PAGE'S OWN, apart from what holds a save: they hold nothing.
  const [wrong, setWrong] = useState<Record<string, string>>({});
  const afterPress = useAfterPress();
  // Whether the banner counts the unanswered fields a submit marked. See [bannerText].
  const [counting, setCounting] = useState(false);
  // THE BLOCKS A SAVE CHANGED under a printed value already pasted, by value
  // key, until that value is edited. See [outsideAfterSave].
  const [rerun, setRerun] = useState<Record<string, true>>({});
  // The block a save left the next step at, brought into view once drawn.
  const [reveal, setReveal] = useState<string | null>(null);
  const blockIds = useId();
  useEffect(() => {
    if (reveal === null) return;
    const row = document.getElementById(`${blockIds}${reveal}`);
    row?.scrollIntoView?.({ block: "start" });
    row?.focus({ preventScroll: true });
    setReveal(null);
  }, [reveal, blockIds]);

  /**
   * Open whatever a refusal NAMES, so an error is never hidden behind a fold.
   *
   * The disclosure below promises exactly this — "it opens when a submission is
   * refused for something inside it" — and kept the promise for one error code
   * only. The ordinary one, a config refusal listing the values it will not
   * accept, went straight to the banner with the fold left shut. What the
   * operator saw was `integrations.<app>.route_to required value missing`
   * over a form with no such input on it: the field is real, required, and
   * behind "More settings", which nothing told them to open.
   *
   * The paths come from the same parser that renders them, so the thing this
   * matches on is the thing the reader sees in the banner. A seat's field is
   * matched on the suffix as well, because a refusal about one names it under
   * that seat's own row while the requirement carries the path relative to it.
   */
  const revealNamedBy = useCallback(
    (detail: string) => {
      const refused = paths(detail);
      if (refused.length === 0) return;
      const named = (r: SetupRequirement) =>
        refused.some((p) => p === r.config_path || p.endsWith("." + r.config_path));

      if (folded.some(({ r }) => named(r))) setMoreOpen(true);
    },
    [folded],
  );

  // A MINTABLE SECRET IS NOT ON THE FORM AT ALL, beyond the public view of
  // one that has a half a person carries to the app (see [publicView]).
  //
  // There is nothing for a person to type — the engine generates the value,
  // and it has a shape a person would get wrong — so the row was a label
  // over a sentence saying the engine would handle it. That is the engine
  // narrating its own plumbing in the middle of a form somebody is filling
  // in. It is still generated on submit; payloadFor reads the requirement,
  // not the rendering.
  // Both are still SUBMITTED, because payloadFor reads the requirement list
  // rather than the rendering.
  // ONE RULE FOR ONE QUESTION, and it cannot be asked without the answers.
  //
  // This was `shownField` itself, called at the render site with no resolver
  // — so it read every gate as closed and the organization token never
  // appeared, while [splitFields] a metre away had the answers and had
  // already decided to show it. Taking the section rather than a resolver is
  // what stops the next caller reaching for the cheap version: there is no
  // cheap version to reach for.
  const editable = useCallback(
    (section: SetupSection, r: SetupRequirement) => {
      const own = ownBy.get(sectionKey(section)) ?? [];
      // A STEP AT THE VENDOR: the form shows it and holds no value for it.
      if (atVendor(r.kind)) return false;
      return (
        publicView(r) === undefined &&
        (shownField(r, answeredIn(section, own)) || againIn(section, own, r) !== "")
      );
    },
    [ownBy, answeredIn, againIn],
  );

  // WHAT IS OPEN, for the assistant: every field the form shows, a
  // credential never, and the text and choice fields set through the same
  // `setValues` typing uses. Submitting stays the person's.
  useAssistantDraft<Readonly<Record<string, string>>>({
    kind: "client",
    scope: `${called} settings (not saved)`,
    help: SETUP_ASSISTANT_HELP,
    value: values,
    fields: setupDraftFields(
      sections.flatMap((section) =>
        (ownBy.get(sectionKey(section)) ?? [])
          .filter((r) => editable(section, r))
          .map((r) => ({ key: valueKey(section, r), r })),
      ),
    ),
    write: writeVia(setValues, (next: Readonly<Record<string, string>>) => ({ ...next })),
    blocked: () => (busy ? waiting.reason : null),
  });

  // A FILE THE PERSON'S BROWSER STEP DOWNLOADED (the desktop app's
  // `file.received`, `app/desktopSteps.ts`) goes on its field as a person
  // choosing it would; it stays held until this form's save lands.
  // An agent's own field at a module takes only what was routed to that agent.
  // ITS TEXT IS READ FROM THE APP, which holds the file (`file.get` after a
  // reload), and the field is filled once it answers.
  const handed = useRef(new Map<string, { file: HandedFile; key: string; text: string }>());
  const taking = useRef(new Set<string>());
  const takeFiles = useRef<() => void>(() => {});
  takeFiles.current = () => {
    for (const { section, r } of onForm()) {
      const file = heldFile(section.tool.key, formSlot(r.field, section.seat));
      if (!file || handed.current.has(file.fileId) || taking.current.has(file.fileId)) continue;
      taking.current.add(file.fileId);
      void readFile(file).then((text) => {
        taking.current.delete(file.fileId);
        if (text === null) return;
        handed.current.set(file.fileId, { file, key: valueKey(section, r), text });
        changeValue(section, r, text);
        fileFilled(file);
      });
    }
  };
  useEffect(() => {
    takeFiles.current();
    return onHandedFile(() => takeFiles.current());
  }, []);

  /** A value in the wrong form is marked as its field is left, not first at the save. */
  function judgeLeft(section: SetupSection, r: SetupRequirement): void {
    const key = valueKey(section, r);
    const said = wrongForm(r, values[key] ?? "");
    // ONCE THE PRESS THAT LEFT IT IS OVER, or the mark's line moves Save from under it.
    if (said) afterPress(() => setWrong((was) => ({ ...was, [key]: said })));
  }

  /** Put `v` in `r`'s box, as typing or choosing a file does. */
  function changeValue(section: SetupSection, r: SetupRequirement, v: string): void {
    const key = valueKey(section, r);
    setValues((c) => ({ ...c, [key]: v }));
    // AN ERROR IS ABOUT THE VALUE IT JUDGED, so a new value takes it off.
    setWrong(({ [key]: _, ...rest }) => rest);
    // So does a new address for the keys that go there ([movedFrom]).
    const judged = (ownBy.get(sectionKey(section)) ?? [])
      .filter((o) => o.sent_to?.includes(r.field))
      .map((o) => valueKey(section, o))
      .concat(key);
    setFieldErrors((was) => {
      if (!judged.some((k) => k in was)) return was;
      const next = { ...was };
      for (const k of judged) delete next[k];
      return next;
    });
    // A NEW PRINTED VALUE ANSWERS A BLOCK THAT CHANGED.
    if (r.printed_by) {
      const block = refKey(section, r.printed_by);
      setRerun((was) => {
        if (!(block in was)) return was;
        const next = { ...was };
        delete next[block];
        return next;
      });
    }
    // A VERDICT IS ABOUT THE VALUES IT CHECKED, and a check is sent all that is typed
    // in its section: typing over any of it makes the verdict one about something
    // no longer in the box.
    dropVerdicts(section);
  }

  /** Take off what a Test said of a section's values, and let go of one still asked. */
  function dropVerdicts(section: SetupSection): void {
    const stale = (ownBy.get(sectionKey(section)) ?? []).map((o) => valueKey(section, o));
    for (const k of stale) checking.current.delete(k);
    setVerdicts((was) => {
      if (!stale.some((k) => k in was)) return was;
      const next = { ...was };
      for (const k of stale) delete next[k];
      return next;
    });
  }

  /** Every requirement on the form, with the section it is answered in and its value key. */
  function onForm(): { section: SetupSection; r: SetupRequirement; key: string }[] {
    return sections.flatMap((section) =>
      (ownBy.get(sectionKey(section)) ?? [])
        .filter((r) => editable(section, r))
        .map((r) => ({ section, r, key: valueKey(section, r) })),
    );
  }

  /**
   * The banner: a refusal, or the count of marked answers still on the form.
   * Answered or gated away, an answer is off it.
   */
  function bannerText(): string {
    if (error || !counting) return error;
    const drawn = new Set(onForm().map(({ key }) => key));
    const n = Object.keys(fieldErrors).filter((k) => drawn.has(k)).length;
    if (n === 0) return "";
    return n === 1 ? "One answer is not filled in yet." : `${n} answers are not filled in yet.`;
  }

  /**
   * The needed answers still empty in the surfaces about to be written, by
   * value key. FROM WHAT EACH SECTION OWNS, so a shared answer drawn in one
   * section counts for every section that writes it.
   */
  function unansweredIn(writing: SetupSection[]): Record<string, string> {
    const drawn = new Set(onForm().map(({ key }) => key));
    const out: Record<string, string> = {};
    for (const section of writing) {
      const own = ownBy.get(sectionKey(section)) ?? [];
      const answered = answeredIn(section, own);
      for (const r of own) {
        const key = valueKey(section, r);
        const again = againIn(section, own, r);
        if (drawn.has(key) && again !== "") out[key] = again;
        if (!drawn.has(key) || !holdsSave(r, answered)) continue;
        if ((values[key] ?? "").trim() !== "" || r.present) continue;
        out[key] = r.asked_when ? "Needed by the answer above." : NEEDED;
      }
    }
    return out;
  }

  /** Open the fold where it holds one of these fields. */
  function revealFields(keys: string[]): void {
    const want = new Set(keys);
    if (folded.some(({ section, r }) => want.has(valueKey(section, r)))) setMoreOpen(true);
  }

  /**
   * A joined config refusal split into the lines a field on the form answers
   * (by the config path the line names) and the rest. A line in a person's words
   * names none, and its problem says where it is.
   */
  function placeRefusal(
    said: string,
    problems: readonly ConfigProblem[],
  ): { fields: Record<string, string>; rest: string } {
    const drawn = onForm();
    const fields: Record<string, string> = {};
    const rest: string[] = [];
    for (const line of said.split("\n")) {
      if (line.trim() === "") continue;
      const worded = problems.filter((p) => p.said === line).map((p) => p.path);
      const named = [...paths(line), ...worded];
      const hit = drawn.find(({ r }) =>
        named.some((p) => p === r.config_path || p.endsWith("." + r.config_path)),
      );
      if (!hit) {
        rest.push(line);
        continue;
      }
      // The engine's line is `path kind: detail`; the field keeps the detail.
      const text = (
        worded.length > 0
          ? line
          : line.slice(line.indexOf(hit.r.config_path) + hit.r.config_path.length)
      )
        .replace(/^[:\s]+/, "")
        .replace(/^[a-z ]+?:\s*/, "")
        .replace(/^required:\s*/, "");
      fields[hit.key] = text ? asSentence(text) : NEEDED;
    }
    return { fields, rest: rest.join("\n") };
  }

  /**
   * Put a refusal under the field it is about, and open the fold that field is in. False
   * where the form shows no such field.
   */
  function underItsField({ path, said }: { path: string; said: string }): boolean {
    const at = onForm().find(({ r }) => r.config_path === path);
    if (!at) return false;
    setFieldErrors((was) => ({ ...was, [at.key]: said }));
    if (!at.r.connect) setMoreOpen(true);
    return true;
  }

  /**
   * What one section would send: only what DIFFERS from what the engine
   * reports, plus its mints.
   *
   * Compared against the requirement rather than tracked as a dirty flag,
   * because seed() fills the form from the same source: a value equal to
   * what is stored is one nobody changed, whether they retyped it or never
   * touched it.
   */
  function payloadFor(
    section: SetupSection,
    reqs: SetupRequirement[],
  ): {
    values: Record<string, string>;
    generate: string[];
  } {
    const send: Record<string, string> = {};
    const generate: string[] = [];
    for (const r of reqs) {
      if (atVendor(r.kind)) continue;
      if (r.kind === "secret" && r.mintable) {
        // ONLY WHERE THERE IS NOTHING YET. A mintable credential this
        // company already holds is left alone: regenerating one is a
        // rotation, it revokes what every running seat is authenticating
        // with, and it is not something a form does as a side effect of
        // saving an unrelated field. That is the Secrets screen's job.
        if (!r.present) generate.push(r.field);
        continue;
      }
      const value = values[valueKey(section, r)];
      if (value === undefined) continue;
      // AN UNTOUCHED CREDENTIAL IS LEFT ALONE, and untouched now means
      // EMPTY — there is no sentinel in the box to recognise, so there is
      // no way to leave it holding something that is neither the sentinel
      // nor a credential. Typing is what replaces one.
      if (r.kind === "secret" && value.trim() === "") continue;
      // AND AN UNCHANGED VALUE IS NOT A WRITE. seed() puts every stored
      // value into the form, so every configured field passed this point
      // and every section was submitted: one revision per seat on a Save
      // that touched one of them, because the write path compares nothing
      // and the activation advances the epoch unconditionally. The
      // comments promising "only what was touched" and "only for the
      // surfaces that have something to send" were both untrue.
      if (r.kind !== "secret" && unchanged(r, value)) continue;
      send[r.field] = value;
    }
    return { values: send, generate };
  }

  async function submit(): Promise<void> {
    if (first) return;
    setBusy(true);
    setError("");
    setFixAt("");
    setKeyOf("");
    setFieldErrors({});
    setCounting(false);

    // A GATED FIELD ITS ANSWER NEEDS, CAUGHT HERE RATHER THAN AT THE ROUTE.
    //
    // The API refuses the same thing (refuseUngated) and that refusal is the
    // boundary; this is the courtesy, and it is worth having because the
    // route's answer arrives after a write to some other surface may already
    // have landed. Marking the field is also what tells somebody WHICH
    // answer is asking for it, where a banner names only the field.
    //
    // "Already held" counts as answered: a company re-saving the same choice
    // sends nothing for a credential nobody can read back, and demanding it
    // again would make the choice unre-submittable without retyping it.
    //
    // EVERY NEEDED ANSWER, NOT ONLY A GATED ONE, of each surface this submit
    // writes: the engine validates the whole block it writes, so a plain
    // required field left empty was refused after the request, in config
    // paths, with nothing on the form marked.
    // ONE REQUEST PER SURFACE, and only for the surfaces that have
    // something to send. Each is atomic on its own vendor block, so a
    // refusal on the second leaves the first landed rather than half
    // applied to one document.
    const work = sections
      // FROM WHAT THE SECTION OWNS, not from what it shows: a shared value is
      // rendered by one section and belongs to every section that declares
      // it, so writing only what is on screen would leave the second block
      // without the token the first one collected.
      .map((section) => ({
        section,
        body: payloadFor(section, ownBy.get(sectionKey(section)) ?? []),
      }))
      .filter(({ body }) => Object.keys(body.values).length > 0 || body.generate.length > 0);
    // WHILE CONNECTING, EVERY SURFACE ON THE FORM IS BEING CONNECTED, written
    // or not yet: an untouched form writes nothing, and checking only what it
    // writes skipped every empty answer.
    const unanswered = unansweredIn(connecting ? sections : work.map(({ section }) => section));
    if (Object.keys(unanswered).length > 0) {
      setFieldErrors(unanswered);
      revealFields(Object.keys(unanswered));
      setCounting(true);
      setBusy(false);
      return;
    }
    if (work.length === 0) {
      setError("Nothing to submit: change a field, or type over a credential to replace it.");
      setBusy(false);
      return;
    }
    let writing: SetupSection | undefined;
    try {
      let rotated = false;
      const answers: { section: SetupSection; state?: SetupToolState }[] = [];
      for (const { section, body } of work) {
        writing = section;
        const saved = await untilReady(
          () =>
            rest.request("POST", `/setup/integrations/${pathSegment(section.tool.key)}/inputs`, {
              ...(to ? { query: to } : {}),
              body: { ...body, ...(section.seat ? { seat: section.seat } : {}) },
            }),
          () => {
            setSavesLater(!closed.current);
            return !closed.current;
          },
        );
        setSavesLater(false);
        const answer = saved.body as Submitted;
        rotated = rotated || answer.reloaded === true;
        answers.push({ section, state: answer.state });
      }
      // A SAVE ENDS WHAT ASK CREWLET POINTED AT on this form, and lets go of
      // the files it filled.
      clearSpotlight();
      // ONLY A FILE SAVED AS HANDED is the app's to drop; one the person
      // replaced stays the app's, and is no longer held here.
      for (const { file, key, text } of handed.current.values()) {
        if (values[key] === text) fileSaved(file);
        else letGo(file);
      }
      handed.current.clear();
      setKept(values);
      await onDone();
      // WHAT IS LEFT AT THE APP keeps the form open on the block, redrawn from
      // what was just saved: closing it sent the person to reopen the form
      // to find the block their next step is.
      const again: Record<string, true> = {};
      let next: string | null = null;
      for (const { section, state } of answers) {
        const after = requirementsOf(section, state);
        const left = outsideAfterSave(ownBy.get(sectionKey(section)) ?? [], after);
        for (const field of left.rerun) again[refKey(section, field)] = true;
        const block = after.find(
          (b) => publicView(b) !== undefined && (left.pending || left.rerun.includes(b.field)),
        );
        if (next === null && block) next = refKey(section, block.field);
      }
      // CONNECTED ONCE NOTHING IS LEFT AT THE APP: a first save that mints a key
      // and draws its block is progress, and a save that finishes is a connect.
      const finished =
        !alone &&
        !sections.every((section) => section.tool.satisfied) &&
        answers.every(({ state }) => state?.satisfied === true);
      const connected = next === null && (connecting || finished);
      // WHAT THE BUTTON SAID. The title and the button already branch on
      // `connecting` — "a title reading Connect over a Save button is the
      // wrong promise" — and the toast did not, so a dialog headed "SSH
      // settings", submitted with Save, confirmed with "SSH connected".
      toast.ok(
        rotated
          ? `${title} credentials rotated and republished`
          : connected
            ? alone
              ? `${called} is set up`
              : `${title} connected`
            : alone
              ? `Settings saved for ${called}`
              : `${title} settings saved`,
      );
      if (next === null) {
        onClose();
        return;
      }
      setRerun(again);
      setReveal(next);
    } catch (err) {
      if (!(err instanceof RestError)) {
        setError(String(err));
        return;
      }
      // AN ANSWER THE ENGINE DID NOT WRITE ([RestError.unanswered]) names no
      // field and refuses nothing: it is said as the answer it is.
      if (err.unanswered) {
        setError(refusalText(err));
        return;
      }
      // The engine's refusals are specific, and the specific ones belong
      // beside the field rather than in a banner nobody connects to an
      // input.
      const located = fieldRefusal(err);
      if (located) {
        if (underItsField(located)) return;
        // A GENERATED CREDENTIAL HAS NO FIELD TO SIT UNDER, and it is
        // exactly the one the engine refuses this way, because the
        // operator never sees the slot it will not overwrite. Beside a
        // field that is not rendered, the refusal was invisible.
        const owned = sections.some((section) =>
          (ownBy.get(sectionKey(section)) ?? []).some((r) => r.config_path === located.path),
        );
        if (owned) {
          setError(located.said);
          return;
        }
      }
      if (err.code === "revision_advanced") {
        setError(
          "The configuration changed while this was open. Close and reopen to see " +
            "the current state, then submit again.",
        );
        return;
      }
      {
        const said = err.detail || err.hint || err.sentence || "The engine refused that.";
        // A LINE NAMING A FIELD ON THE FORM GOES UNDER THAT FIELD, in the
        // form's words where the engine says it is missing; the rest stays
        // in the banner, where a reader still sees every problem.
        const placed = placeRefusal(
          said,
          Array.isArray(err.body.problems) ? (err.body.problems as ConfigProblem[]) : [],
        );
        if (Object.keys(placed.fields).length > 0) {
          setFieldErrors(placed.fields);
          revealFields(Object.keys(placed.fields));
        }
        setError(placed.rest || (Object.keys(placed.fields).length > 0 ? "" : said));
        setFixAt(String(err.body.action_url ?? ""));
        // WHAT A SAVE SAYS OF A KEY IS WHAT A TEST SAYS OF IT, so the newer of the two
        // stands alone: the same sentence stood twice, or the older against it.
        if (writing && err.code === "invalid_input" && err.body.field) {
          dropVerdicts(writing);
          setKeyOf(sectionKey(writing));
        }
        revealNamedBy(placed.rest);
      }
    } finally {
      setSavesLater(false);
      setBusy(false);
    }
  }

  const banner = bannerText();
  const checks = onForm().filter(({ section, r }) =>
    testOffered(r, answeredIn(section, ownBy.get(sectionKey(section)) ?? [])),
  );
  const form = (
    // IN PLACE, in the tool's own pane: the directory stays beside it, and the
    // header above it already names the tool, so the form's heading names
    // the gesture. A form, so Enter in a field submits as the dialog did.
    <form
      ref={formRef}
      className={beside ? "int-setup int-setup--beside" : "int-setup"}
      aria-labelledby={headingId}
      onSubmit={(e) => {
        e.preventDefault();
        void submit();
      }}
    >
      {/* THE STEPS BESIDE THE WHOLE COLUMN, from the integration's header
          down, and the actions under both: the column holds what a person
          types, and the box beside it what they do at the app. */}
      <AsideLayout
        fit="pane"
        sticky
        asideLabel="Setup steps"
        aside={
          beside ? (
            <SetupStepsAside
              steps={steps}
              fill={stepFill}
              resolveUrl={stepUrl}
              open={chosen ?? unfinished}
              onOpenChange={chooseSteps}
            />
          ) : null
        }
      >
        {head}
        <div className="int-setup-body">
          <div className="int-setup-head">
            <h3 id={headingId} className="int-setup-title">
              {rotate !== undefined && !connecting
                ? `Replace the ${title} key`
                : agent
                  ? agent.enrolled && agent.satisfied
                    ? called
                    : `Set up ${called}`
                  : connecting
                    ? `Connect ${title}`
                    : `${title} settings`}
            </h3>
            {steps.length > 0 && narrow && (
              <SetupStepsSheet steps={steps} fill={stepFill} resolveUrl={stepUrl} />
            )}
          </div>
          <div className="int-form">
            {rotate !== undefined && !connecting && (
              <Callout variant="warning">
                <span className="col" style={{ gap: 4 }}>
                  {rotate && <span>{rotate}</span>}
                  <span className="t-caption">
                    Create a new token in {title}, paste it here and save. No restart needed.
                  </span>
                </span>
              </Callout>
            )}
            {intros.map((intro, i) => (
              <p key={i} className="int-form-intro">
                {intro}
              </p>
            ))}
            {/* WHAT SAVING IT GIVES THE AGENT, whose level this form has nothing to
            choose by: that is the Agents tab's, with its review. */}
            {alone && agent && turnsOn && !first && (
              <p className="int-form-intro">
                {turnsOn.says} To choose {turnsOn.choose}, open the{" "}
                <a className="prose-link" href={agentAddress(alone.tool.key, agent.handle)}>
                  Agents tab
                </a>{" "}
                first.
              </p>
            )}
            {alone && agent && turnsOn && first && (
              <Callout
                variant="warning"
                title={first}
                action={
                  <Link href={agentAddress(alone.tool.key, agent.handle)}>Open the Agents tab</Link>
                }
              >
                <span>{turnsOn.says}</span>
              </Callout>
            )}
            <NeedsFirst steps={steps} />
            {manual.map((section) => (
              // THE LINK MARK RATHER THAN THE NEUTRAL TONE'S INFO GLYPH: what this
              // strip carries IS an address, and the glyph is the half of the
              // sentence a reader sees first.
              <Callout key={sectionKey(section)} variant="neutral">
                <span>
                  Add <InlineCode>{section.tool.public_url}</InlineCode> to {section.name}’s webhook
                  settings.
                </span>
              </Callout>
            ))}

            {grouped.map(({ section, connect }) => (
              <Fragment key={sectionKey(section) + ":group"}>
                {renderList(section, connect)}
              </Fragment>
            ))}

            {/* ONE FOLD FOR THE WHOLE TOOL, for the same reason: two "More
            settings" rows in one dialog is the config's shape showing
            through. CLOSED in both directions — a disclosure that sprang
            open because a field inside it was unset would be the settings
            form differing from the connect form. It opens when a submission
            is refused for something inside it, so an error is never hidden
            behind it. */}
            {folded.length > 0 && (
              <details className="int-form-more" open={moreOpen} onToggle={onMoreToggle}>
                <summary className="int-summary">
                  More settings
                  <span className="muted"> ({folded.length})</span>
                </summary>
                <div className="int-form-more-fields">
                  {folded.map(({ section, r }) => (
                    <Fragment key={valueKey(section, r)}>{renderField(section, r)}</Fragment>
                  ))}
                  {!keptUpFront && folded.some(({ r }) => keepable(r)) && <KeptInSecrets />}
                </div>
              </details>
            )}

            {/* LAST, because it is an alternative to what the form just asked
            for rather than an instruction for filling it in. IN THE FOLD where
            the only credential is: outside it, it is about a box nobody sees. */}
            {keptUpFront && <KeptInSecrets />}
          </div>

          {mintFailed && (
            <Callout
              variant="danger"
              role="alert"
              title="Crewlet could not make the setup block's key"
            >
              {asSentence(mintFailed)} Close the form and open it again to retry.
            </Callout>
          )}
          {banner && (
            // The kit's banner around [Problems], which lays a refusal's several
            // problems out one per line rather than as one run.
            <Callout
              variant="danger"
              role="alert"
              action={
                error && fixAt && <FixAtVendor app={title} href={fixAt} variant="secondary" />
              }
            >
              <Problems detail={banner} />
            </Callout>
          )}
        </div>
      </AsideLayout>
      <div ref={footRef} className="int-setup-foot">
        {checks.map(({ section, key }) => {
          const verdict = verdicts[key];
          return verdict === undefined || isTesting(verdict) ? null : (
            <div key={key} className="int-setup-tested">
              {checks.length > 1 && <h4 className="t-label">{section.name}</h4>}
              <VerdictResult verdict={verdict} app={title} />
            </div>
          );
        })}
        {(savesLater || checks.some(({ key }) => verdicts[key] === "getting ready")) && (
          <Callout
            variant="neutral"
            title={`${title} is still getting ready on this server`}
            live="polite"
          >
            {savesLater ? "It is saved" : "The test goes on"} by itself as soon as it is ready.
          </Callout>
        )}
        <div className="int-setup-actions">
          {checks.length > 0 && (
            <div className="int-setup-test">
              <TestControl
                checks={checks.map(({ section, r }) => ({
                  label: checkLabel(r),
                  blocked: checkBlocked(r, missingFor(section, r)),
                  run: () => void check(section, r),
                }))}
                testing={checks.some(({ key }) => isTesting(verdicts[key]))}
              />
            </div>
          )}
          <Button
            variant="ghost"
            onClick={onClose}
            disabledReason={busy ? waiting.reason : undefined}
          >
            {signInOnly ? "Close" : "Cancel"}
          </Button>
          {!signInOnly && (
            <Button
              variant="primary"
              type="submit"
              disabled={busy}
              disabledReason={first && `${first}.`}
            >
              {busy
                ? connecting && !alone
                  ? "Connecting"
                  : "Saving"
                : connecting
                  ? alone
                    ? "Save and turn on"
                    : "Connect"
                  : "Save"}
            </Button>
          )}
        </div>
      </div>
    </form>
  );
  return (
    <>
      {form}
      {/* BESIDE THE FORM, NEVER IN IT: the question is a form of its own, whose
          submit React hands up through the portal, so in it "Leave" saved. */}
      <ConfirmModal
        open={leaving !== null}
        destructive
        title="Leave without saving?"
        message="What you typed here isn’t saved."
        cancelLabel="Keep editing"
        confirmLabel="Leave"
        onClose={() => setLeaving(null)}
        onConfirm={() => {
          setLeaving(null);
          leaving?.();
        }}
      />
    </>
  );

  /** The requirement a `{field}` reference in a section's words names. */
  function siblingOf(section: SetupSection, field: string): SetupRequirement | undefined {
    return (ownBy.get(sectionKey(section)) ?? []).find((r) => r.field === field);
  }

  /** The value key that reference resolves through. */
  function refKey(section: SetupSection, field: string): string {
    return `${sectionKey(section)}:${field}`;
  }

  /** What the engine reads for a field this company has left blank. */
  function defaultOf(section: SetupSection, field: string): string {
    return siblingOf(section, field)?.default ?? "";
  }

  /** What a place in a section's words is filled with: what the box holds, else the field's default. */
  function placed(section: SetupSection, field: string, settled?: string): string {
    const held = addressed(section, field) || defaultOf(section, field);
    return settled === undefined ? held : settledBy(siblingOf(section, field), held, settled);
  }

  /**
   * What a place in an address is filled with. WHAT IS TYPED WINS, so the link
   * follows the box. But a reference is not an address: `${ACCOUNT_ID}`
   * names the account rather than being it, so the path takes what the
   * engine reads for it. And a value in the wrong form is none yet: the words
   * keep their example, and a link waits, until it is right.
   */
  function addressed(section: SetupSection, field: string, settled?: string): string {
    if (settled !== undefined) return placed(section, field, settled);
    const typed = (values[refKey(section, field)] ?? "").trim();
    const asked = siblingOf(section, field);
    if (isWholeReference(typed)) return asked?.resolved_value ?? "";
    return asked && wrongForm(asked, typed) ? "" : typed;
  }

  /** A section's words with their places filled in. */
  function wordsIn(section: SetupSection, text: string): string {
    return fillTemplate(
      text,
      (field, settled) => placed(section, field, settled),
      (field) => siblingOf(section, field),
    );
  }

  /** A vendor link's address in a section, once each place has a value; "" until then. */
  function urlIn(section: SetupSection, url: string): string {
    return vendorLink(url, (field, settled) => addressed(section, field, settled));
  }

  /** The section whose answers a Setup step's words are about: whichever asks the field they name. */
  function stepSection(text: string): SetupSection | undefined {
    const [field] = placesIn(text);
    if (field === undefined) return sections[0];
    return sections.find((section) =>
      (ownBy.get(sectionKey(section)) ?? []).some((x) => x.field === field),
    );
  }

  function stepUrl(url: string): string {
    const owner = stepSection(url);
    return owner ? urlIn(owner, url) : "";
  }

  function stepFill(text: string): string {
    const owner = stepSection(text);
    return owner ? wordsIn(owner, text) : text;
  }

  /** A section's fields in order. */
  function renderList(section: SetupSection, list: SetupRequirement[]) {
    return list.map((r) => (
      <Fragment key={valueKey(section, r)}>{renderField(section, r)}</Fragment>
    ));
  }

  /** `control`, ringed while a setup plan points at its field. */
  function spotlit(section: SetupSection, r: SetupRequirement, control: ReactNode): ReactNode {
    if (spot === null || spot.kind !== section.tool.key || spot.field !== r.field) return control;
    return <Spotlit spot={spot}>{control}</Spotlit>;
  }

  function renderField(section: SetupSection, r: SetupRequirement) {
    const key = valueKey(section, r);
    const own = ownBy.get(sectionKey(section)) ?? [];
    const again = againIn(section, own, r);
    const along = alongTo(r, values[key] ?? "");
    const shown = publicView(r);
    const help = (
      <FieldHelp
        r={r}
        fill={(text) => wordsIn(section, text)}
        resolveUrl={(url) => urlIn(section, url)}
      />
    );
    return (
      <div
        key={key}
        className="col gap-1"
        onBlur={(e) => {
          // LEFT FOR ANOTHER, not moved within: a field is a box and its own buttons.
          if (!e.currentTarget.contains(e.relatedTarget)) judgeLeft(section, r);
        }}
        {...(shown ? { id: `${blockIds}${key}`, tabIndex: -1 } : {})}
      >
        {r.kind === "consent" ? (
          <ConsentSignIn
            kind={section.tool.key}
            label={r.label}
            optional={!r.required}
            signedIn={r.resolved === null ? null : r.present}
            first={
              r.before ?? (section.tool.configured ? undefined : `Connect ${section.name} first`)
            }
            help={help}
            focused={atSignIn}
          />
        ) : r.kind === "redirect" ? (
          <RedirectStep r={r} integrations={[section.tool.key]} />
        ) : shown ? (
          // WHAT THE ENGINE RENDERED, copied whole: a block a person pastes
          // into the app's own shell, which this form keeps no text of.
          <FormField as="fieldset" label={r.label} helper={help}>
            {renderBlock(section, r, key, shown)}
          </FormField>
        ) : editable(section, r) ? (
          spotlit(
            section,
            r,
            <ValueField
              // OUR OWN CLASS ON THE PACKAGE'S COMPONENT: `.int-form .field > label`
              // sets this form's questions in sentence case, and a class we write
              // is a better anchor for that rule than one the package owns.
              className="field"
              label={r.label}
              kind={fieldKind(r)}
              accept={r.accept}
              rows={r.multiline ? 4 : undefined}
              value={values[key] ?? ""}
              onChange={(v) => changeValue(section, r, answerIn(r, v))}
              // THE DOTS THAT SAY A CREDENTIAL IS HELD, and only that: a
              // placeholder is not a value, so any keystroke produces
              // exactly what was typed. See [HELD].
              placeholder={onlyHeld(r) ? HELD : exampleIn(r)}
              references={r.sealed_only ? [] : secretNames}
              onReferencesNeeded={refreshSecrets}
              // THE ENGINE'S GRAMMAR decides what reads as a sealed entry's name.
              isReference={isWholeReference}
              // WHAT THE APP SAYS, and nothing about which button opened the
              // form. Marking a connect field required while connecting and
              // optional afterwards made one field wear two labels in two
              // renderings of one form, and the app's own answer is the true
              // one, whoever is looking.
              // WHAT THE APP SAYS, and nothing about the state of this
              // company. A stored required secret read "(optional)" here and
              // required on the connect form, which is one field wearing two
              // labels in two renderings of what is meant to be one form.
              //
              // It does not force a re-entry: nothing here is an HTML
              // required attribute, and an empty credential field means keep
              // the stored one (see payloadFor).
              // WHAT THE APP SAYS, AND WHAT THIS FORM NOW HOLDS. A gated
              // field is required by an ANSWER, so the marker follows the
              // answer rather than a static flag: see [neededField].
              required={again !== "" || neededField(r, answeredIn(section, own))}
              // AND SAID OUT LOUD FOR A GATED FIELD, whose requiredness is
              // news: it was not on screen a moment ago, and it is now the one
              // thing standing between the answer above it and its working.
              // Required is the unmarked default everywhere else.
              markRequired={r.required && r.asked_when !== undefined}
              error={withProblems(fieldErrors[key] ?? (wrong[key] || again || undefined))}
              choices={
                r.kind === "toggle"
                  ? [
                      { value: "true", label: "On" },
                      { value: "false", label: "Off" },
                    ]
                  : r.choices?.map((c) => ({
                      value: c.value,
                      label: c.label,
                      hint: c.hint,
                    }))
              }
              help={help}
            />,
          )
        ) : null}
        {r.checkable &&
          editable(section, r) &&
          onlyHeld(r) &&
          again === "" &&
          (values[key] ?? "").trim() === "" && (
            <span className="t-caption">A key is stored. Leave this empty to keep it.</span>
          )}
        {along !== "" && <span className="t-caption">{along}</span>}
      </div>
    );
  }

  /**
   * A block the person runs at the app, or, while a field it is drawn from has
   * an unsaved change, why it is not shown: it is drawn from what is saved, and
   * a block for answers never saved would set up something Crewlet does not
   * know (`setup.PublicView.DrawnFrom`).
   */
  function renderBlock(
    section: SetupSection,
    r: SetupRequirement,
    key: string,
    shown: NonNullable<SetupRequirement["public"]>,
  ) {
    const own = ownBy.get(sectionKey(section)) ?? [];
    const printed = own.find((o) => o.printed_by === r.field);
    const changed = (shown.drawn_from ?? []).flatMap((field) => {
      const other = own.find((o) => o.field === field);
      if (!other || !editable(section, other)) return [];
      const value = values[valueKey(section, other)];
      return value !== undefined && value.trim() !== (other.value ?? "").trim()
        ? [other.label]
        : [];
    });
    // A LIVE BLOCK FOLLOWS WHAT IS TYPED, so a change never waits on a save;
    // after a run, the new block is still to run again.
    if (shown.live) {
      const called = midSentence(r.label);
      return (
        <LiveBlock
          kind={section.tool.key}
          field={r.field}
          called={called}
          view={shown}
          again={
            changed.length > 0 &&
            printed?.present && (
              <Callout variant="warning" title={`The ${called} changed`} live="polite">
                {`You changed ${listed(changed)}. ` +
                  (SCRIPTS.has(shown.language)
                    ? `Run the new ${called}, then paste its new last line into ${printed.label}.`
                    : `Paste the new ${called} at ${section.name}, then check ${printed.label}.`)}
              </Callout>
            )
          }
          typed={typedIn(section, shown.drawn_from ?? [])}
          to={to}
          onRefused={(field, said) => {
            const at = own.find((o) => o.field === field);
            if (at) setFieldErrors((was) => ({ ...was, [valueKey(section, at)]: said }));
          }}
        />
      );
    }
    if (changed.length > 0) {
      return (
        <Callout variant="neutral" title="Save to update this block" live="polite">
          {`You changed ${listed(changed)}. This block is drawn from what is saved, so save to update it` +
            (printed?.present
              ? `, then run it again and paste its new last line into ${printed.label}.`
              : ".")}
        </Callout>
      );
    }
    return (
      <>
        {rerun[key] && printed && (
          <Callout variant="warning" title="This block changed when you saved" live="polite">
            {`Run it again, then paste its new last line into ${printed.label}.`}
          </Callout>
        )}
        <CodeBlock code={shown.text} language={shown.language} wrap={false} />
      </>
    );
  }

  /**
   * The labels of the fields a check of `r` still needs, in form order: the
   * credential itself and every field it is checked with.
   *
   * A CREDENTIAL COUNTS ONLY WHEN TYPED, because the test is of the box,
   * never the store: a key held in the sealed store is not on screen, so a
   * result about it would read as one about a box that is empty. Any other
   * field (an app's region) counts when it holds a value OR has a default,
   * because the form shows that default as the field's answer and the
   * engine checks against exactly that value when the box is blank, so the
   * person can see what the test will use.
   *
   * AN OPTIONAL FIELD IS NEVER NEEDED, the checked one included: left out, it is
   * tested as left out. A stored optional key still is, for the reason above.
   */
  function missingFor(section: SetupSection, r: SetupRequirement): string[] {
    const own = ownBy.get(sectionKey(section)) ?? [];
    const needed = new Set([r.field, ...(r.check_with ?? [])]);
    const answered = answeredIn(section, own);
    return own
      .filter((other) => needed.has(other.field) && gateOpen(other, answered))
      .filter((other) => {
        if (againIn(section, own, other) !== "") return true;
        const typed = (values[valueKey(section, other)] ?? "").trim();
        if (typed !== "") return false;
        // A KEY CREWLET MADE has no box to type in, and the engine reads it from
        // the store, so it counts once it is held.
        if (other.kind === "secret" && other.mintable) return !other.present;
        if (other.kind === "secret") return other.required || other.present;
        return other.required && defaultOf(section, other.field).trim() === "";
      })
      .map((other) => other.label);
  }

  /**
   * Check one typed credential at the app WITHOUT STORING IT
   * (`POST /setup/integrations/{kind}/verify`), with the section's other typed
   * values beside it, since a key is checked against the site or region the
   * form names. The engine reads anything not sent from what is stored.
   */
  async function check(section: SetupSection, r: SetupRequirement): Promise<void> {
    const key = valueKey(section, r);
    const value = (values[key] ?? "").trim();
    if (missingFor(section, r).length > 0) return;
    const typed: Record<string, string> = {};
    for (const other of ownBy.get(sectionKey(section)) ?? []) {
      if (other.field === r.field) continue;
      const v = (values[valueKey(section, other)] ?? "").trim();
      // AN EMPTIED BOX IS SENT EMPTY, or the engine reads what is stored for it.
      if (v !== "" || (other.kind !== "secret" && other.value)) typed[other.field] = v;
    }
    const mine = Symbol(key);
    const wanted = () => checking.current.get(key) === mine;
    checking.current.set(key, mine);
    if (keyOf === sectionKey(section)) {
      setError("");
      setFixAt("");
      setKeyOf("");
    }
    setVerdicts((was) => ({ ...was, [key]: "checking" }));
    try {
      const checked = await untilReady(
        () =>
          rest.request("POST", `/setup/integrations/${pathSegment(section.tool.key)}/verify`, {
            ...(to ? { query: to } : {}),
            body: {
              field: r.field,
              value,
              ...(section.seat ? { seat: section.seat } : {}),
              ...(Object.keys(typed).length > 0 ? { values: typed } : {}),
            },
          }),
        () => {
          if (!wanted()) return false;
          setVerdicts((was) => ({ ...was, [key]: "getting ready" }));
          setTested((n) => n + 1);
          return true;
        },
      );
      if (!wanted()) return;
      const answer = checked.body as SetupVerdict;
      setVerdicts((was) => ({ ...was, [key]: answer }));
    } catch (err) {
      if (!wanted()) return;
      // THE CHECK DID NOT RUN, which is not the app refusing the key: a
      // request the engine turned away (a ${NAME} that names no secret, a
      // field the check needs left empty) says why and claims nothing, and
      // what to do where the engine says. An answer it did not write says who
      // answered ([RestError.unanswered]).
      const turned = err instanceof RestError && !err.unanswered ? err : null;
      // A VALUE REFUSED FOR ITS SHAPE is marked where a save marks it, so that the
      // same sentence does not stand twice once both were pressed.
      const located = turned && fieldRefusal(turned);
      if (located && underItsField(located)) {
        setVerdicts(({ [key]: _, ...others }) => others);
        return;
      }
      const action = turned?.detail ? turned.hint : undefined;
      setVerdicts((was) => ({
        ...was,
        [key]: {
          outcome: "unchecked",
          summary: turned
            ? turned.detail || turned.hint || turned.sentence || "The engine refused the check."
            : refusalText(err),
          ...(action ? { warnings: [{ action: asSentence(action) }] } : {}),
        },
      }));
    }
    setTested((n) => n + 1);
  }
}

/** A check that has no answer yet: it is asked, or waits for the module's program ([untilReady]). */
type Testing = "checking" | "getting ready";

function isTesting(v: SetupVerdict | Testing | undefined): v is Testing {
  return typeof v === "string";
}

/**
 * The Test control among the form's own buttons, named for what it checks
 * ([checkLabel]). What the app said about the values in the boxes stands above it
 * ([VerdictResult]).
 *
 * ONE CONTROL FOR THE WHOLE FORM, where a person has everything typed: beside
 * the field a check is told of, it was folded away with one the form asks last.
 * A form over several surfaces checks each of them that has what it needs.
 *
 * A TEST OF THE BOX, NEVER OF THE STORE: an empty box over a held key has
 * nothing to send, so the control waits for a value (`blocked`).
 */
function TestControl({
  checks,
  testing,
}: {
  checks: {
    /** What it checks ([checkLabel]). */
    label: string;
    /** Why it cannot run yet ([checkBlocked]), undefined once it can. */
    blocked: string | undefined;
    run: () => void;
  }[];
  testing: boolean;
}) {
  const ready = checks.filter((c) => c.blocked === undefined);
  return (
    <Button
      variant="secondary"
      disabledReason={ready.length === 0 ? checks[0]?.blocked : undefined}
      disabled={testing}
      onClick={() => ready.forEach((c) => c.run())}
    >
      {testing ? "Testing" : checks.length > 1 ? "Test" : checks[0]?.label}
    </Button>
  );
}

/**
 * A `consent` requirement: the person signs the company in at the vendor
 * (`POST /setup/integrations/{kind}/consent`), and the browser goes to the
 * address the engine answers. The engine keeps what the vendor grants, so the
 * form holds no value for it.
 */
export function ConsentSignIn({
  kind,
  label,
  optional,
  signedIn,
  first,
  help,
  focused = false,
}: {
  kind: string;
  label: string;
  /** Marked as the kit marks an optional field, never in the label's words. */
  optional: boolean;
  /** Whether somebody is, null where the engine could not read it: never told as nobody. */
  signedIn: boolean | null;
  /** What a person does before they can: the vendor is told what is saved, not what is typed. */
  first?: string;
  help: ReactNode;
  /** The form was opened for it, so the button is where the keyboard and the eye land. */
  focused?: boolean;
}) {
  const button = useRef<HTMLButtonElement>(null);
  useEffect(() => {
    if (focused) button.current?.focus();
  }, [focused]);
  const [busy, setBusy] = useState(false);
  const [refused, setRefused] = useState("");
  async function start() {
    setBusy(true);
    setRefused("");
    try {
      const answer = (await rest.post(
        `/setup/integrations/${pathSegment(kind)}/consent`,
        {},
      )) as SetupConsentSignIn;
      window.location.assign(answer.authorize_url ?? "");
    } catch (err) {
      // THE ENGINE'S WORDS, OR WHO ANSWERED ([refusalText]), never a body's
      // words or its bare code.
      setRefused(refusalText(err));
      setBusy(false);
    }
  }
  return (
    <FormField as="fieldset" label={label} optional={optional} helper={help}>
      <div className="row gap-2">
        <Button
          ref={button}
          onClick={() => !first && void start()}
          disabled={busy}
          disabledReason={first}
        >
          {signedIn ? "Sign in again" : "Sign in"}
        </Button>
        {signedIn && <Tag>Signed in</Tag>}
        {signedIn === null && !first && (
          <span className="t-caption">
            Crewlet can’t tell just now whether somebody is signed in.
          </span>
        )}
        {/* IN PLAIN SIGHT: a reason that only pointing at the button shows is one most never read. */}
        {first && <span className="t-caption">{first}.</span>}
      </div>
      {refused && <Callout variant="danger">{refused}</Callout>}
    </FormField>
  );
}
