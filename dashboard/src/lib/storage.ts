/**
 * Every key this dashboard keeps in the browser's storage, in one table.
 *
 * # Why a registry rather than a constant beside each reader
 *
 * Browser storage outlives every build. A key a module stops reading is not
 * deleted by deleting the module: it sits in every reader's profile forever,
 * and the next module to pick a similar name reads somebody else's stale value
 * as its own. Only a list of every key says which ones a build still reads.
 *
 * So a key is declared HERE, with who owns it and what it holds, and a reader
 * imports it by name. `storage.test.ts` holds the other half: no source file
 * outside this one spells a `crewlet_…` or `crewlet.…` key literal, so a new
 * key cannot be added without being written down.
 *
 * AND A KEY NOTHING READS ANY MORE IS DELETED, not left behind. When a build
 * stops reading one of these keys it moves to [RETIRED_STORAGE_KEYS], and
 * `main.tsx` removes each at boot — so a stale value leaves a reader's profile
 * the first time they open a build that no longer reads it, and a later module
 * that picks the same name starts from nothing rather than from somebody
 * else's value.
 *
 * # What storage is for in this product
 *
 * Per-browser conveniences and nothing else: a mode and a theme, the stars and
 * recents a reader keeps, the width they dragged a panel to, an org draft not
 * yet saved, and which person a tab was last read by. Nothing the COMPANY
 * agrees on lives here (that is the engine's), and every reader wraps each
 * access in a try/catch, because a private window throws on the accessor and a
 * cleared profile answers nothing.
 *
 * AND NEVER A CREDENTIAL. The session is a cookie no script can read, and a
 * bearer kept here is one any script injected into the page reads too.
 *
 * A KEY MAY BE A PREFIX, for a list kept PER READER (`lib/recents.ts`,
 * `lib/starred.ts`): the reader's id follows it, so one browser shared by two
 * people holds two lists, and the sign-in that hands the browser on deletes
 * every one but the signing-in person's (`lib/reader.ts`).
 */

export const STORAGE_KEYS = {
  /** The mode: light, dark or the system's (`lib/prefs.ts`). */
  theme: "crewlet_theme",
  /**
   * The theme, one of `themeRegistry`'s ids (`lib/prefs.ts`); anything else
   * reads as no choice, which is the default theme.
   */
  palette: "crewlet_palette",
  /** Compact, normal or comfortable (`lib/prefs.ts`). */
  density: "crewlet_density",
  /**
   * The PREFIX of each reader's list of objects they opened, for the palette
   * (`lib/recents.ts`): the reader's id follows it.
   */
  recents: "crewlet_recents/",
  /**
   * The PREFIX of each reader's starred pages, for the sidebar
   * (`lib/starred.ts`): the reader's id follows it.
   */
  starred: "crewlet_starred/",
  /**
   * The PREFIX of each reader's Home board as the engine last answered it,
   * drawn on a cold load until it answers again, or kept here alone for a
   * sign-in holding no seat (`routes/home/board/kept.ts`): the reader's id follows it.
   */
  homeBoard: "crewlet_home_board/",
  /**
   * The PREFIX of each reader's sidebar shape, `full` or `compact`
   * (`app/sidebar/railShape.ts`): the reader's id follows it.
   */
  railShape: "crewlet_rail_shape/",
  /**
   * The plan steps this TAB started in the desktop app's browser, by scope:
   * which integration and which form field a file the step downloads goes to,
   * and the scopes it saw end (`lib/desktop/scopes.ts`). Session storage, so a
   * reload keeps it and another tab never reads it.
   */
  desktopScopes: "crewlet_desktop_scopes",
  /**
   * Where each file a plan step downloaded goes and where it is now (held by
   * the desktop app, or in the person's Downloads), by the app's id for it
   * (`lib/desktop/handoff.ts`). Never a file's bytes, which the app holds.
   * Session storage, so a reload keeps it and another tab never reads it.
   */
  desktopFiles: "crewlet_desktop_files",
  /**
   * The plan steps whose downloaded key this TAB's plan runner saved, until
   * the plan reads each done (`app/assistant/chunk/planRunner.ts`), so a
   * reload still says the key is saved rather than missing. Plan and step ids
   * only. Session storage, so a reload keeps it and another tab never reads it.
   */
  planKeysSaved: "crewlet_plan_keys_saved",
  /**
   * The plan steps whose agent's own identity this TAB's plan runner read
   * again at the vendor after the browser run that did each
   * (`app/assistant/chunk/planRunner.ts`), so a card drawn again or a reload
   * never asks the vendor, or the person's step-up, again without a press.
   * Plan, step and turn ids only. Session storage, so a reload keeps it and
   * another tab never reads it.
   */
  planSeatsReread: "crewlet_plan_seats_reread",
  /**
   * The id THIS TAB's plan runner names itself by in the claim it takes on a
   * plan step (`app/assistant/chunk/planLease.ts`), so a reload says a step
   * it started is its own. An id it minted, nothing else. Session storage, so
   * a reload keeps it and another tab mints its own.
   */
  planTab: "crewlet_plan_tab",
  /**
   * The PREFIX of each reader's platform notices put off on this browser,
   * each until when and as it stood (`lib/putOff.ts`): the reader's id
   * follows it.
   */
  putOff: "crewlet_put_off/",
  /**
   * The PREFIX of each reader's last chosen range per screen, Home's and
   * every `window=` screen's (`lib/keptRange.ts`): the reader's id follows it.
   */
  keptRanges: "crewlet_ranges/",
  /**
   * Which principal this TAB was last read by, in `sessionStorage` rather
   * than `localStorage` — it describes one tab, and goes with everything else
   * the tab holds (`lib/reader.ts`).
   */
  reader: "crewlet_reader",
  /**
   * The page this TAB was going to when it left for the company's single
   * sign-on, in `sessionStorage`: the next page the tab boots takes it
   * (`lib/issuerReturn.ts`).
   */
  issuerNext: "crewlet_issuer_next",
  /**
   * Whose notifications this browser gets, the device the engine files it as
   * and what it is told (`lib/push.ts`). One for the browser rather than one per
   * reader: it holds one subscription, whoever uses it.
   */
  push: "crewlet_push",
  /** The width the reader dragged the detail rail to (`app/frame/PeekHost.tsx`). */
  peekWidth: "crewlet.peek.width",
  /** The width the reader dragged the assistant to (`app/assistant/AssistantFrame.tsx`). */
  assistantWidth: "crewlet.assistant.width",
  /**
   * Whether the assistant is open in THIS TAB, which conversation it shows
   * and on which page, in `sessionStorage` (`app/assistant/tab.ts`): a reload comes back
   * to it, and the hand-over that empties the tab's storage when somebody
   * else signs in (`lib/session.ts`) takes it with everything else, so a
   * shared browser never shows one person's conversation to the next.
   */
  assistantTab: "crewlet_assistant_tab",
  /**
   * The company's name and which services it runs, as this browser last heard
   * them (`lib/services.ts`): the rail is drawn from it on a cold load until the
   * engine answers, so rows do not appear and vanish under the pointer.
   */
  company: "crewlet_company",
  /** An org draft not yet saved (`routes/org/builder/model/persistence.ts`). */
  orgDraft: "crewlet_org_draft",
  /**
   * The PREFIX of a change's drafted findings, in `sessionStorage`: the
   * change's id and the revision follow it (`lib/reviewDrafts.ts`). The tab's
   * until a review sends them, and gone with it.
   */
  reviewDrafts: "crewlet.code.review_drafts/",
  /**
   * The New task sheet's unsent draft and the door it was opened from, in
   * `sessionStorage` (`routes/worklet/newTaskDraft.ts`): a reload keeps what
   * was typed, and filing it, discarding it or closing the tab lets it go.
   */
  newTaskDraft: "crewlet.worklet.new_task_draft",
  /**
   * The PREFIX of an issue drafted for a likely bug in Crewlet, once somebody
   * changed it, in `sessionStorage`: what it is about follows
   * (`lib/issueDraft.ts`). Discarding it or closing the tab lets it go.
   */
  issueDrafts: "crewlet.issue_drafts/",
  /** How the Artifacts gallery is drawn, `grid` or `list` (`routes/artifacts/Gallery.tsx`). */
  artifactsShape: "crewlet.artifacts.shape",
  /**
   * Whether Chatlet's Rooms panel is pinned beside the conversation rather
   * than slid in from Menu (`routes/chatlet/nav.tsx`).
   */
  chatletRoomsDocked: "crewlet.chatlet.rooms-docked",
  /**
   * The width the reader dragged Chatlet's pinned Rooms panel to, in px
   * (`routes/chatlet/Chat.tsx`); absent until they do.
   */
  chatletRoomsWidth: "crewlet.chatlet.rooms-width",
  /**
   * Whether Chatlet's message boxes show their formatting row, one choice for
   * every box (`routes/chatlet/Composer.tsx`).
   */
  chatletFormatting: "crewlet.chatlet.formatting",
  /**
   * The Home notices about delegated decisions this browser put away: the
   * digest by its company day, the flagged denials by the newest one
   * (`lib/delegation.ts`).
   */
  delegatedNotices: "crewlet.delegated.notices",
  /**
   * The PREFIX of whether a page's standing warnings are open, `open` or
   * `closed` (`components/ConfigWarnings.tsx`): the surface's name follows it.
   */
  warningsOpen: "crewlet.warnings.open/",
  /**
   * How many charts the Advisor's numbers drew last (`routes/advisor/Numbers.tsx`),
   * the cards its page holds room for while the next answer is read.
   */
  advisorCharts: "crewlet.advisor.charts",
} as const;

export type StorageKey = (typeof STORAGE_KEYS)[keyof typeof STORAGE_KEYS];

/**
 * Keys a released build wrote and this one never reads, removed at boot.
 * Empty until a build stops reading a key a release declared in
 * [STORAGE_KEYS]; that build moves the key here, with what it held.
 */
export const RETIRED_STORAGE_KEYS: readonly string[] = [];

/**
 * Remove every retired key — `retired` is [RETIRED_STORAGE_KEYS] at boot, and
 * a parameter so the sweep can be held to what it removes while the list is
 * empty. NEVER THROWS: a private window, blocked site data or a sandboxed frame
 * makes the accessor itself throw, and a stale key is not a reason for the
 * dashboard not to boot.
 */
export function forgetRetiredKeys(
  storage: () => Pick<Storage, "removeItem">,
  retired: readonly string[] = RETIRED_STORAGE_KEYS,
): void {
  try {
    const store = storage();
    for (const key of retired) store.removeItem(key);
  } catch {
    // Storage is refused; there is nothing to clean and nothing to stale.
  }
}
