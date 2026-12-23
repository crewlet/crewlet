/**
 * What a held browser's page comes to in the panel's words: what the page
 * asks (a dialog, a select's list, a file), what the box asks before the
 * person's typing goes where it cannot answer for it, what became of their
 * input, the page's bar, the text field, and how a copy went.
 *
 * A PAGE'S OWN WORDS ARE NEVER AMONG THESE: a dialog's message, a prompt's
 * suggestion, an option's label and a tab's title are drawn apart, as the
 * page's (`PageAsks.tsx`), so nothing a page wrote reads as Crewlet's.
 *
 * `Record`s over the contract's lists, so a refusal or a dialog the box adds
 * is a type error here rather than drawn with no words; a refusal this build
 * does not know is said as one it cannot tell, never as another. Every figure
 * is the contract's. How long a person's word on their typing lasts is the
 * box's (docs/concepts/code-sandbox.md, "Acting in a seat's browser").
 */

import { keyRow } from "~/app/keymap.ts";
import {
  BROWSER_TEXT_MAX_CHARS,
  type BROWSER_DIALOG_ACTIONS,
  type BROWSER_DIALOG_TYPES,
  type BROWSER_INPUT_REFUSALS,
  type BROWSER_NAV_ACTIONS,
} from "~/contract/browser.ts";
import { plural } from "~/lib/format.ts";
import type { AskedAbout } from "./outbox.ts";
import { RESTARTED_WORDS } from "./words.ts";

/** The most characters one text holds, or a copy hands back, as a bound is said. */
const MOST = plural(BROWSER_TEXT_MAX_CHARS, "character");

type DialogType = (typeof BROWSER_DIALOG_TYPES)[number];
type DialogAction = (typeof BROWSER_DIALOG_ACTIONS)[number];
type Refusal = (typeof BROWSER_INPUT_REFUSALS)[number];

/** What a dialog asks, as its title says it. */
export const DIALOG_TITLES: Record<DialogType, string> = {
  alert: "The page shows a message",
  confirm: "The page asks you to confirm",
  prompt: "The page asks for an answer",
  beforeunload: "Leave the page?",
};

/**
 * Each dialog's answers, in the order they are drawn, and what they do. An
 * alert's one answer closes it; a leave dialog's are named by what they do,
 * since its page did not word the question.
 */
export const DIALOG_ANSWERS: Record<DialogType, readonly [DialogAction, string][]> = {
  alert: [["accept", "OK"]],
  confirm: [
    ["accept", "OK"],
    ["dismiss", "Cancel"],
  ],
  prompt: [
    ["accept", "OK"],
    ["dismiss", "Cancel"],
  ],
  beforeunload: [
    ["accept", "Leave"],
    ["dismiss", "Stay"],
  ],
};

export const DIALOG_DOES: Record<DialogType, string> = {
  alert: "The page waits until you press OK.",
  confirm: "OK answers yes, and Cancel answers no.",
  prompt: "OK sends your answer to the page, and Cancel sends none.",
  beforeunload: "What was entered on it may not be saved. Stay keeps the page open.",
};

/** What leads a page's own words, and what follows words the box cut to fit. */
export const PAGE_WROTE = "Written by the page:";
export const PAGE_WROTE_CUT = "The page wrote more: this is its start.";
/** A message the page left empty. */
export const PAGE_WROTE_NOTHING = "The page gave no message.";

/** Where the page asking is not the one in view: the tab's title and host follow. */
export const ON_TAB = "On another tab:";

/** A prompt's answer field: its label, what leads the page's suggestion, and what an empty one answers. */
export const PROMPT_LABEL = "Your answer";
export const PROMPT_SUGGESTED = "Suggested by the page:";
export const PROMPT_EMPTY = {
  suggested: "Left empty, your answer is the page's suggestion.",
  none: "Left empty, your answer is empty.",
} as const;
export const PROMPT_WARNING =
  "The agent can read it. Never type a password, a code, card details or your Crewlet credentials.";
export const PROMPT_LONG = `Shorten your answer to ${MOST}.`;

/** Why an ask's other answers are held while the one pressed is on its way. */
export const ANSWER_OUT = "Your answer is on its way to the page.";

/** The select a page offers in place of the list the picture cannot show. */
export const SELECT_TITLE = "Choose from the page's list";
export const SELECT_WORDS =
  "Your choice goes to the page. Doing anything else on the page closes the list.";
export const SELECT_LIST = "The page's options";
export const SELECT_CUT = "The list is too long to show whole: some options are left out.";
/** Marks on an option, beside its label. */
export const OPTION_CHOSEN = "chosen";
export const OPTION_UNAVAILABLE = "unavailable";
/** An option the page left without a label. */
export const OPTION_BLANK = "(blank)";

/** A file chooser the page opened: nothing of the person's reaches the box. */
export function fileWords(multiple: boolean): string {
  return multiple
    ? "The page asked for files. The agent can attach them after you hand back."
    : "The page asked for a file. The agent can attach one after you hand back.";
}

/**
 * The box's ask before typing, by what the person's word lets their typing
 * into: what it is, and how long a yes lasts, as the box keeps it. A yes
 * never promises the person will not be asked again.
 */
export const TYPING_ASKS: Record<AskedAbout, { title: string; words: string; lasts: string }> = {
  field: {
    title: "Type into this field?",
    words:
      "Crewlet cannot tell what this field is for. Let your typing through only if it holds no password, code or card details.",
    lasts:
      "A yes lasts until this page goes to another, or you hand back. You may be asked again sooner.",
  },
  page: {
    title: "Type into the page itself?",
    words:
      "No field is selected, so the page itself gets what you type, and Crewlet cannot tell where it goes. Let it through only if it is not a password, a code or card details.",
    lasts:
      "A yes lasts until this page goes to another, or you hand back. A page embedded in it asks on its own, and you may be asked again sooner.",
  },
  prompt: {
    title: "Answer the page's prompt with your typing?",
    words:
      "Crewlet cannot tell what the prompt asks for. Let your typing through only if it is not a password, a code or card details.",
    lasts: "A yes lasts while the prompt is open, and until you hand back at most.",
  },
};

/** What waits on the person's word, and how much of it already went. */
export function typingWaits(typed: number): string {
  return typed > 0
    ? `${typedWords(typed)} The rest waits for your answer.`
    : "What you typed waits for your answer.";
}

function typedWords(typed: number): string {
  return `The first ${plural(typed, "character")} you typed went in before Crewlet stopped.`;
}

/** The answers to the box's ask. */
export const TYPING_ANSWERS = { through: "Let it through", out: "Keep it out" } as const;

/**
 * Why the box refused what the person did, each with what to do next. A
 * `sensitive_field` is said of a copy as of typing, since the box refuses
 * both; `unknown_field` is said here only for an id this build cannot read,
 * which it never asks about.
 */
export const REFUSED_WORDS: Record<Refusal, string> = {
  dialog_open: "The page is showing a dialog, so that was not done. Answer it first.",
  tab_changed: "Another tab came in front before that reached the browser. Try again on this one.",
  frame_unknown: "The picture had moved on before that reached the browser. Try again.",
  out_of_view: "That was outside the page, so it was not done. Try again inside the picture.",
  sensitive_field:
    "This looks like a password, code or card field, so nothing is typed into it or copied from it.",
  unknown_field:
    "Crewlet cannot tell where your typing would go, so it was stopped. Click into a field, then type.",
  keys_only:
    "Here the page takes keys, not text: only unaccented letters, digits, spaces and punctuation go in, and nothing pasted except into a date or time. Type the rest into a field that takes text.",
  no_selection: "Nothing is selected on the page, so nothing was copied. Select something first.",
  picker_hidden:
    "That would open a picker the picture cannot show, so it was not done. Click a list in the picture to choose from it here, and type a date or time into its field without spaces. A colour cannot be set here.",
  no_dialog: "That dialog had already closed, so your answer did nothing.",
  no_select: "The page's list had already closed, so nothing was chosen. Open it again.",
  option_unknown: "The page no longer offers that option. Choose another.",
  no_tab:
    "That tab had already closed, or no page was in view, so it was not done. Choose one of the tabs, then try again.",
  nav_failed: "The page did not go back, forward or reload. Try again.",
  page_crashed: "The page crashed, so that was not done. Reload it.",
  boot_changed: RESTARTED_WORDS,
  not_held:
    "The agent's box did not have your control when that reached it, so it was not done. Try again in a moment.",
  no_answer:
    "The page, or a part of it from another site, did not answer, so that was not sent. Click into a field and try again, or reload the page.",
  page_unresponsive:
    "The page did not finish that in time, and may still be working on it. Look at the picture before you go on.",
  undeclared:
    "The agent's box cannot play that, so it was not done: its build is older. Hand the browser back, and tell the agent what you came to do.",
};

/** A refusal this build cannot name. */
export const REFUSED_UNKNOWN =
  "The agent's browser did not do that, and this version of the dashboard cannot say why. Reload the dashboard for its newest version.";

/** What the person did, past what is refused, as a refusal says how much went first. */
export function refusedWords(words: string, typed: number): string {
  return typed > 0 ? `${words} ${typedWords(typed)}` : words;
}

/** What the person kept out, and how much of it had already gone. */
export function keptOutWords(typed: number): string {
  return refusedWords("Your typing was kept out of the page.", typed);
}

/** What became of input the box never played, or Crewlet could not send. */
export const INPUT_WORDS = {
  lost: "Some of what you did may not have reached the browser. Look at the picture, and do again what did not happen.",
  unplayed: "That did not reach the browser.",
  unreadable:
    "That did not reach the browser: Crewlet could not read what this dashboard sent. Reload the dashboard.",
  tooLong: `That text is too long to send at once. Send at most ${MOST} at a time.`,
  restarted: RESTARTED_WORDS,
  moved:
    "The picture moved as you pressed or let go, so that did not reach the page where you aimed. Look where it is now, and do it again.",
} as const;

/** A hold whose box plays no input: only Hand back is left. */
export const UNAVAILABLE_TITLE = "You can only watch this browser";
export const UNAVAILABLE_WORDS =
  "The agent's box takes no input from the dashboard. Hand the browser back, and tell the agent what you came to do.";

/**
 * Why what the person does is not sent now, while they hold the browser: the
 * hold being checked, the page not read, or read in a form this build cannot
 * read, its picture live meanwhile, which reloading the dashboard would cure
 * but lets go; or, its picture not live, all but the answers to what the page
 * asks, which need no picture.
 */
export const PAUSED_WORDS = {
  checking: "Making sure you still control the browser. Nothing you do reaches it until then.",
  waiting: "Nothing you do reaches the browser until its picture is live again.",
  unreadable:
    "This version of the dashboard cannot read what the browser reports now, so nothing you do reaches it. Reloading the dashboard lets go of the browser.",
  blind:
    "Until the picture is live again, only your answers to what the page asks reach the browser.",
} as const;

/** The page's bar: going back, forward and again, copying, and reaching the page by keyboard. */
export const NAV_WORDS: Record<(typeof BROWSER_NAV_ACTIONS)[number], string> = {
  back: "Back",
  forward: "Forward",
  reload: "Reload",
};
export const COPY_PRESS = "Copy";
export const KEYS_PRESS = "Type into the page";
export const BAR_LABEL = "The page";
export const TABS_LABEL = "Tabs";

/** How the keyboard leaves the page, said beside the bar for everyone: the keymap's own row. */
export const KEYS_HELP = `${keyRow("browser.leave").does}.`;

/** The sink, where keys go to the page, as a screen reader names it, and where Tab goes from it. */
export const SINK_LABEL = "Keys to the agent's page";
export const SINK_HELP =
  "Your keys go to the page. While it shows a dialog, or Crewlet asks before your typing goes in, Tab goes to that question instead.";

/** The text field, for an input method or a phone. */
export const TEXT_LABEL = "Text to send";
export const TEXT_HELP =
  "For an input method or a phone: goes into the page's field in focus as you press Enter or Send.";
export const TEXT_SEND = "Send";

/** What a blocking ask adds as it is heard, so the keyboard finds it. */
export const ASK_HEARD = "Press Tab from the page to answer it.";

/** How many more of the page's asks wait behind the one drawn. */
export function moreWords(n: number): string {
  return n === 1 ? "1 more waits after this one." : `${n} more wait after this one.`;
}

/**
 * How a copy went: written whole; written as far as the box read it; refused
 * as nothing was selected, said as the box's refusal; or not made at all, said
 * only where nothing beside it says why.
 */
export const COPY_WORDS = {
  whole: "Copied.",
  cut: `Only the first ${MOST} were copied.`,
  unselected: REFUSED_WORDS.no_selection,
  none: "Nothing was copied. Try again.",
} as const;

/** A copy the person's own web browser would not write, shown for them to copy by hand. */
export const BY_HAND = {
  label: "Text to copy",
  words: "Your web browser did not let Crewlet write this to your clipboard. Copy it from here.",
  cut: `It is only the first ${MOST} of what you selected.`,
  done: "Done",
} as const;
