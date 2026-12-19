/**
 * A seat's browser as its box reports it: the screen a stream shows, its tabs
 * as text, and one line saying what is shown and why; and, for a person who may
 * take it, its controls (`control/`). What it draws is composed by `watch.ts`,
 * once for each place that draws it.
 *
 * NEVER PART OF THE PAGE OUTLINE Ask Crewlet is sent: the root is marked
 * `data-assistant-private` (`app/assistant/fields.ts`), so the frame, the tabs,
 * the notices and every control inside stay out of the page context every
 * question carries. A page, a title or an address can show a credential in
 * clear, which no redaction finds in pixels.
 *
 * NOTHING OF CREWLET'S IS DRAWN OVER THE FRAME, since a page can draw what
 * looks like one of Crewlet's own dialogs: the label says whose account the
 * picture is, and every word and control stands beside it. A title is
 * isolated and an address shown host first, as text, never as a link.
 *
 * THE PICTURE DIMS WHENEVER IT IS NOT LIVE: no fresh frame of the open stream,
 * the stream not live or stopped, an outcome other than `ready`, or a presence
 * or run state the box card's row words, looked up in the row's own tables so
 * a value the engine adds dims exactly where the row words it.
 *
 * WATCHED, UNTIL THIS TAB TAKES IT. Wherever the browser can be taken, its
 * controls stand beside the picture for every reader of it (`controls.ts`):
 * who has it, and what the reader may do. Watched, the picture takes nothing,
 * and Stop watching ends the watch the engine records, as leaving the screen
 * does. While this tab takes or holds the browser, Stop watching gives way to
 * the controls' own ways out, since a hold without its picture is blind, and
 * the picture takes what the controls hand it: the pointer, and after a press
 * on it the keyboard, read on a sink of theirs; and the tabs, listed as text,
 * give way to the controls' own, which put a tab in view. The controls keep
 * the picture's box where the reader sees it meanwhile (`control/steady.ts`).
 * A panel whose browser cannot be taken loads none of them, and is drawn as
 * it always was.
 *
 * AN ESCAPE CLOSES NOTHING AROUND A BROWSER THIS TAB HOLDS, whatever is held
 * with it: pressed in the panel it is claimed, since it was meant for the
 * page, or is the hold that left the picture still down, while the span or
 * the peek it would close takes the panel with it, and the last panel going
 * lets go. Stop watching's place is kept meanwhile, unseen and out of reach,
 * so the label's row keeps its lines and the picture stays where the press
 * that took it was.
 *
 * FOCUS NEVER FALLS OUT OF THE PANEL, and moves for nothing else: a press
 * that shows or stops the picture and goes while it holds focus (Watch here
 * or Watch again with its line, Stop watching as the stream ends) hands it to
 * the one that takes its place, and any other control to the panel itself, a
 * notice's Try again as its load goes out among them. The controls keep the
 * same rule inside their own group first, and move focus besides only where a
 * press of theirs or on the picture, or Escape held in it, asks. Watch
 * becoming Stop watching keeps its node.
 */

import { useCallback, useLayoutEffect, useRef, useState, type ReactNode, type Ref } from "react";
import { Button, Disclosure, Tag, cx, useScreenBelow } from "@crewlethq/ui";
import { GlobeGlyph } from "@crewlethq/icons/glyphs";

import { PRIVATE_ATTRIBUTE } from "~/app/assistant/fields.ts";
import { isRowKey } from "~/app/keymap.ts";
import { PHONE_BREAKPOINT } from "~/app/layout.ts";
import { QueryState } from "~/components/common.tsx";
import { BROWSER_FRAME_MAX_HEIGHT, BROWSER_FRAME_MAX_WIDTH } from "~/contract/browser.ts";
import { focusOnPage, useKeptFocus } from "~/lib/focusLanding.ts";
import { plural } from "~/lib/format.ts";
import { restErrorCode } from "~/lib/useRest.ts";
import type { BrowserStreamStop } from "~/protocol/browserStream.ts";
import type { BrowserTab, ExecutorBrowserAnswer, RestError } from "~/protocol/index.ts";
// THE PANEL'S OWN SHEET, which arrives with the screens that draw it rather
// than in the first paint every reader loads.
import "~/styles/browser.css";
import { SHORTENED, displayAddress } from "./address.ts";
import type { PictureProps } from "./control/Holding.tsx";
import { useControls } from "./controls.ts";
import { outcomeOf, statusOf, type BrowserAnswer, type BrowserWatch } from "./watch.ts";
import {
  ASKING_WORDS,
  CONTROLS_FAILED_WORDS,
  HALTED_WORDS,
  KEPT_WORDS,
  LAUNCHING_WORDS,
  MALFORMED_WORDS,
  NO_BROWSER_WORDS,
  PANEL_ACTIONS,
  PANEL_PRESENCE_WORDS,
  PRESENCE_WORDS,
  RECONNECTING_WORDS,
  REFUSED_WORDS,
  RUN_STATE_WORDS,
  SILENT_BOX_WORDS,
  STREAM_WORDS,
  TAB_WORDS,
  UNLEARNED_WORDS,
  UNREADABLE_ANSWER,
  belowFloorWords,
  frameAlt,
  notRunningWords,
  panelLabel,
  runStateSentence,
  silentOwnerSentence,
  supersededWords,
  withheldWords,
} from "./words.ts";

/** The stops only a press undoes, silent while no stream can serve. */
const PRESSED: readonly BrowserStreamStop["code"][] = ["halted", "superseded"];

/**
 * Whether a presence or run state is one the row words: a supervisor that
 * does not answer, or a browser restarting or crashed out.
 */
function worded(answer: ExecutorBrowserAnswer): boolean {
  const presence = answer.checkin ? PRESENCE_WORDS[answer.checkin.supervisor] : "";
  const state = answer.running ? RUN_STATE_WORDS[answer.running] : "";
  return presence !== "" || state !== "";
}

/**
 * What the run's record says of the job's browser, from an answer or the
 * outcome a stop named: why it was withheld, and its Chromium against the
 * floor. A `not_running` outcome names none.
 */
function recordOf(answer: BrowserAnswer) {
  if (answer.kind === "answer") {
    const b = answer.answer.browser;
    return {
      reason: b?.reason ?? "",
      cause: b?.cause ?? "",
      chromiumMajor: b?.chromium_major ?? 0,
      floor: answer.answer.floor,
    };
  }
  const o = answer.outcome;
  return o.error === "no_browser"
    ? { reason: o.reason, cause: o.cause, chromiumMajor: o.chromium_major, floor: o.floor }
    : { reason: "" as const, cause: "" as const, chromiumMajor: 0, floor: 0 };
}

/** What a readable answer, or an outcome a stop named, says in the panel. */
function answerWords(answer: BrowserAnswer, framed: boolean): string {
  const said = answer.kind === "answer" ? answer.answer : null;
  switch (outcomeOf(answer)) {
    case "ready": {
      if (!said) return "";
      // A WORDED PRESENCE IS SAID IN PLACE OF THE RUN STATE, as the row says
      // its own: the run state is then the last the supervisor reported.
      if (said.checkin && PRESENCE_WORDS[said.checkin.supervisor]) {
        return PANEL_PRESENCE_WORDS[said.checkin.supervisor];
      }
      return said.running ? runStateSentence(said.running) : "";
    }
    case "launching":
      return LAUNCHING_WORDS;
    case "helper_silent":
      return said?.relay_seen ? SILENT_BOX_WORDS.heard : SILENT_BOX_WORDS.unheard;
    case "owner_silent":
      return silentOwnerSentence(said?.node ?? "");
    case "box_paused":
      return framed ? KEPT_WORDS.picture : KEPT_WORDS.none;
    case "not_running":
      return notRunningWords(statusOf(answer));
    case "no_browser":
      return NO_BROWSER_WORDS;
    case "withheld": {
      const { reason, cause } = recordOf(answer);
      return withheldWords(reason, cause);
    }
    case "live_view_unavailable": {
      const { chromiumMajor, floor } = recordOf(answer);
      return belowFloorWords(chromiumMajor, floor);
    }
  }
}

/**
 * Whether a refusal is one a press can change: a `503`, or a request's
 * refusal other than on authority, a malformed request or a missing job. An
 * answer the engine did not write ([RestError.unanswered]) says none of
 * those, its 401 included, which is no session the engine refused
 * ([RestError.needsSignIn]), so a press may change it.
 */
function retries(err: RestError): boolean {
  if (err.status === 503) return true;
  if (err.unanswered) return true;
  return (
    err.status >= 400 &&
    err.status < 500 &&
    !err.unauthorized &&
    err.status !== 400 &&
    err.status !== 404
  );
}

/** One line under the frame: what the panel says, and the press that answers it. */
interface Notice {
  /** Text, or the banner a refusal is drawn as. */
  said: ReactNode;
  /** What a screen reader is told of it: a sentence, never a time. */
  spoken: string;
  press?: "here" | "again" | "reload";
}

/** The line the panel says for what it shows now, one thing at a time. */
function noticeOf(watch: BrowserWatch, agent: string, framed: boolean): Notice | null {
  const { screen, answer } = watch;
  const stop = screen.stop;
  // A REPLACED LAUNCH'S LAST PICTURE says so until the later launch answers:
  // its own stop, and the later launch's read, are not what it shows.
  if (watch.replaced) {
    const words = notRunningWords("replaced");
    return { said: words, spoken: words };
  }
  // A STOP ONLY A PRESS UNDOES IS SILENT WHILE NO STREAM CAN SERVE: its press
  // would open nothing, so the answer's words are said until one can.
  if (stop && !(PRESSED.includes(stop.code) && !watch.mayOpen)) {
    switch (stop.code) {
      case "superseded": {
        const words = supersededWords(agent);
        return { said: words, spoken: words, press: "here" };
      }
      case "ended": {
        const words = answerWords(answer ?? { kind: "outcome", outcome: stop.outcome }, framed);
        return { said: words, spoken: words };
      }
      case "refused": {
        const err = stop.error;
        return {
          said: (
            <QueryState
              error={restErrorCode(err)}
              refusal={err.refusal}
              detail={err.detail}
              loading={false}
              ownRetry
            />
          ),
          spoken: REFUSED_WORDS,
          ...(watch.mayOpen && retries(err) ? { press: "again" as const } : {}),
        };
      }
      case "malformed":
        return {
          said: MALFORMED_WORDS,
          spoken: MALFORMED_WORDS,
          ...(watch.mayOpen ? { press: "again" as const } : {}),
        };
      case "protocol_mismatch":
        return { said: UNREADABLE_ANSWER, spoken: UNREADABLE_ANSWER, press: "reload" };
      case "unlearned":
        return { said: UNLEARNED_WORDS, spoken: UNLEARNED_WORDS, press: "reload" };
      case "halted": {
        const words = stop.motion ? HALTED_WORDS.motion : HALTED_WORDS.person;
        return { said: words, spoken: words };
      }
    }
  }
  if (watch.error) {
    return {
      said: (
        <QueryState
          error={watch.error}
          refusal={watch.refusal}
          detail={watch.detail}
          loading={false}
        />
      ),
      spoken: REFUSED_WORDS,
    };
  }
  if (screen.state === "reconnecting") {
    return { said: RECONNECTING_WORDS, spoken: RECONNECTING_WORDS };
  }
  if (answer) {
    const words = answerWords(answer, framed);
    if (words) return { said: words, spoken: words };
  } else if (watch.latest === null) {
    return { said: ASKING_WORDS, spoken: ASKING_WORDS };
  }
  return null;
}

/** A tab's address, host first: the host elided from its start, the rest from its end. */
function Address({ url, cut }: { url: string; cut: boolean }) {
  const shown = displayAddress(url, cut);
  if (shown.kind === "words") {
    return (
      <span className="browser-tab-address t-caption">
        <span className="browser-tab-rest">{shown.words}</span>
      </span>
    );
  }
  return (
    <span className="browser-tab-address t-caption">
      <span className="browser-tab-host">
        <bdi>{shown.host}</bdi>
      </span>
      {shown.cut ? (
        <span className="browser-tab-rest">{` · ${SHORTENED}`}</span>
      ) : (
        shown.rest && <span className="browser-tab-rest">{shown.rest}</span>
      )}
    </span>
  );
}

/** One tab, as text: its title isolated, its marks, its address. */
function TabRow({ tab }: { tab: BrowserTab }) {
  return (
    <li className="browser-tab">
      <span className="browser-tab-head">
        <span className="browser-tab-title">
          {tab.title ? <bdi>{tab.title}</bdi> : TAB_WORDS.untitled}
          {tab.title && tab.title_cut ? "…" : ""}
        </span>
        {tab.front && (
          <Tag size="xs" variant="info">
            {TAB_WORDS.front}
          </Tag>
        )}
        {tab.loading && <Tag size="xs">{TAB_WORDS.loading}</Tag>}
        {tab.crashed && (
          <Tag size="xs" variant="danger">
            {TAB_WORDS.crashed}
          </Tag>
        )}
      </span>
      <Address url={tab.url} cut={tab.url_cut} />
    </li>
  );
}

/** The newest view's tabs, the one in front first; folded under its count on a phone. */
function Tabs({ tabs }: { tabs: readonly BrowserTab[] }) {
  const phone = useScreenBelow(PHONE_BREAKPOINT);
  if (tabs.length === 0) return null;
  const ordered = [...tabs.filter((t) => t.front), ...tabs.filter((t) => !t.front)];
  const list = (
    <ul className="browser-tabs">
      {ordered.map((tab) => (
        <TabRow key={tab.id} tab={tab} />
      ))}
    </ul>
  );
  return phone ? (
    <Disclosure title={plural(tabs.length, "tab")} size="compact" headingLevel="none">
      {list}
    </Disclosure>
  ) : (
    list
  );
}

/** The outcomes a stream can serve, where a frame is expected before the first. */
const FRAMED: readonly string[] = ["ready", "launching", "helper_silent", "owner_silent"];

export function BrowserPanel({ watch, agent }: { watch: BrowserWatch; agent: string }) {
  const { screen, answer } = watch;
  const frame = screen.frame;
  const view = screen.view;
  const outcome = answer ? outcomeOf(answer) : null;
  const said = answer?.kind === "answer" ? answer.answer : null;
  const open = screen.state !== "closed";
  const stale =
    !screen.fresh ||
    screen.state !== "live" ||
    screen.stop !== null ||
    outcome !== "ready" ||
    (said !== null && worded(said));
  const notice = noticeOf(watch, agent, frame !== null);
  // THE PAGE IN VIEW, only where its tab is the one in front and the frame is
  // of it: a frame of a tab the view no longer lists is drawn untitled.
  const front = view?.tabs.find((t) => t.front) ?? null;
  const title = front && (!frame || frame.meta.tab === front.id) ? front.title : null;
  const ratio = frame
    ? `${frame.meta.width} / ${frame.meta.height}`
    : `${BROWSER_FRAME_MAX_WIDTH} / ${BROWSER_FRAME_MAX_HEIGHT}`;
  const expected = !frame && screen.stop === null && outcome !== null && FRAMED.includes(outcome);
  const label = panelLabel(agent);
  const controls = useControls(watch);
  const [picture, setPicture] = useState<PictureProps | null>(null);
  /** Whether the controls draw the browser's tabs, as presses, where the panel lists them. */
  const [tabsPressed, setTabsPressed] = useState(false);
  /** The press drawn that shows a stopped picture again: the notice's, or the label's own. */
  const watchAgain = screen.stop?.code === "halted" && watch.mayOpen;
  const again =
    notice?.press === "here" || notice?.press === "again"
      ? PANEL_ACTIONS[notice.press]
      : watchAgain
        ? PANEL_ACTIONS.watch
        : null;

  // FOCUS NEVER FALLS OUT OF THE PANEL. What last took focus in it (`held`,
  // kept while the window is behind) that a commit took away, or left unable
  // to hold it, hands focus to the control in its place, else to the panel:
  // the label's press and the notice's stand in each other's place.
  const root = useRef<HTMLElement | null>(null);
  /** The box the picture is drawn in, which the controls keep where the reader sees it while held. */
  const frameBox = useRef<HTMLDivElement | null>(null);
  const control = useRef<HTMLButtonElement | null>(null);
  const pressed = useRef<HTMLButtonElement | null>(null);
  /** Whether what last took focus here is a press that shows or stops the picture. */
  const watchPress = useRef(false);
  const held = useKeptFocus();
  useLayoutEffect(() => {
    if (!held.gone() || !focusOnPage()) return;
    const next = watchPress.current ? (control.current ?? pressed.current) : null;
    (next ?? root.current)?.focus({ preventScroll: true });
  });
  const watched = watch.ref;
  const attach = useCallback(
    (el: HTMLElement | null) => {
      root.current = el;
      watched(el);
    },
    [watched],
  );

  const press = (kind: NonNullable<Notice["press"]>, ref?: Ref<HTMLButtonElement>) => (
    <Button
      ref={ref}
      size="small"
      variant="secondary"
      onClick={kind === "reload" ? () => location.reload() : screen.again}
    >
      {PANEL_ACTIONS[kind]}
    </Button>
  );
  const reload = watch.unreadable && notice?.said !== UNREADABLE_ANSWER;
  return (
    <section
      ref={attach}
      tabIndex={-1}
      className="browser-panel"
      aria-label={label}
      onFocus={(event) => {
        held.onFocus(event);
        const target: EventTarget = event.target;
        watchPress.current = target === control.current || target === pressed.current;
      }}
      onBlur={held.onBlur}
      onKeyDown={(event) => {
        if (controls.holds && isRowKey("browser.leave", event.nativeEvent)) {
          event.preventDefault();
        }
      }}
      {...{ [PRIVATE_ATTRIBUTE]: "" }}
    >
      <div className="browser-panel-label">
        <span className="browser-panel-name">
          <GlobeGlyph size="sm" />
          <span className="t-label">{label}</span>
        </span>
        {open ? (
          controls.holds ? (
            <Button size="small" variant="secondary" inert style={{ visibility: "hidden" }}>
              {PANEL_ACTIONS.stop}
            </Button>
          ) : (
            <Button ref={control} size="small" variant="secondary" onClick={screen.halt}>
              {PANEL_ACTIONS.stop}
            </Button>
          )
        ) : watchAgain ? (
          <Button ref={control} size="small" variant="secondary" onClick={screen.again}>
            {PANEL_ACTIONS.watch}
          </Button>
        ) : null}
      </div>
      {frame ? (
        <div
          ref={frameBox}
          className={cx("browser-frame", stale && "is-stale")}
          style={{ aspectRatio: ratio }}
        >
          {/* NO DECODING HINT: every picture it is handed is decoded already
              (`lib/useBrowserStream.ts`), and `async` would let a browser
              paint the box before a picture it held was decoded, empty. */}
          <img {...picture} src={frame.url} alt={frameAlt(agent, title)} draggable={false} />
        </div>
      ) : (
        expected && <div ref={frameBox} className="browser-frame" style={{ aspectRatio: ratio }} />
      )}
      {controls.Layer && (
        <controls.Layer
          turnId={watch.turnId}
          launchId={watch.launchId}
          agent={agent}
          watch={watch}
          live={frame !== null && !stale}
          frame={frameBox}
          again={again}
          onPicture={setPicture}
          onTabs={setTabsPressed}
        />
      )}
      {notice && (
        <div className="browser-notice">
          {typeof notice.said === "string" ? (
            <span className="t-caption">{notice.said}</span>
          ) : (
            notice.said
          )}
          {notice.press && press(notice.press, pressed)}
        </div>
      )}
      {reload && (
        <div className="browser-notice">
          <span className="t-caption">{UNREADABLE_ANSWER}</span>
          {press("reload")}
        </div>
      )}
      {controls.failed && (
        <div className="browser-notice">
          <span className="t-caption">{CONTROLS_FAILED_WORDS}</span>
          {press("reload")}
          <Button size="small" variant="secondary" onClick={controls.retry}>
            {PANEL_ACTIONS.retry}
          </Button>
        </div>
      )}
      <span className="sr-only" role="status">
        {notice?.spoken ??
          (open ? STREAM_WORDS[screen.state === "live" ? "live" : "connecting"] : "")}
        {controls.failed && ` ${CONTROLS_FAILED_WORDS}`}
      </span>
      {view && !tabsPressed && <Tabs tabs={view.tabs} />}
    </section>
  );
}
