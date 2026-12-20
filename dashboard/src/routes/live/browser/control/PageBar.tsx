/**
 * The page's bar while a person holds a seat's browser: the keyboard's way
 * into the page, back, forward, reload and a copy of the selection
 * ([PagePresses]); and the page's tabs, each put in front by its press
 * ([PageTabs]). The bar stands above everything the page brings by itself,
 * and the tabs below it; what the controls say above the bar (the idle
 * warning, for one) moves it, as what comes above the tabs moves them, so
 * each takes a pointer's press only once it has stood where it is
 * (`presses.ts`).
 *
 * A TAB IS THE PAGE'S WORDS: its title isolated for direction and set apart
 * by the rule a quotation takes, as a page's words are in what it asks, under
 * a heading that names the list, so a title written as one of Crewlet's
 * presses reads as a tab; and its host, the part of an address a page cannot
 * fake, as the panel shows one (`address.ts`), so a page titled as Crewlet
 * still says where it is. So is a tab named anywhere else ([TabName],
 * [tabWords]). The tabs keep the box's order rather than the panel's, which
 * puts the one in front first (docs/reference/dashboard-design.md): a press
 * never finds another tab where it aimed as the one in front changes. On a
 * phone they fold under their count, as the panel's do.
 */

import { useId, useRef, type Ref } from "react";
import { Button, Disclosure, Tag, cx, useScreenBelow } from "@crewlethq/ui";

import { PHONE_BREAKPOINT } from "~/app/layout.ts";
import { BROWSER_NAV_ACTIONS } from "~/contract/browser.ts";
import { plural } from "~/lib/format.ts";
import type { BrowserTab } from "~/protocol/types.ts";
import { displayAddress } from "../address.ts";
import { TAB_WORDS } from "../words.ts";
import { BAR_LABEL, COPY_PRESS, KEYS_PRESS, NAV_WORDS, TABS_LABEL } from "./pageWords.ts";
import { useStillPresses } from "./presses.ts";

type Nav = (typeof BROWSER_NAV_ACTIONS)[number];

export interface PagePressesProps {
  /** Why the page takes no press now, the keyboard's way into it among them, or undefined where it does. */
  held: string | undefined;
  keysRef: Ref<HTMLButtonElement>;
  onKeys: () => void;
  /** A press of action, at the instant its click says (`timeStamp`). */
  onNav: (action: Nav, at: number) => void;
  /** A press of Copy, at the instant its click says. */
  onCopy: (at: number) => void;
}

/** The bar's presses, each held with the one reason while the page takes none. */
export function PagePresses({ held, keysRef, onKeys, onNav, onCopy }: PagePressesProps) {
  const own = useRef<HTMLDivElement>(null);
  const presses = useStillPresses(own);
  return (
    <div
      ref={own}
      role="group"
      aria-label={BAR_LABEL}
      className="browser-control-presses"
      {...presses.watch}
    >
      <Button
        ref={keysRef}
        variant="secondary"
        size="small"
        disabledReason={held}
        title={held}
        onClick={(e) => {
          if (presses.taken(e)) onKeys();
        }}
      >
        {KEYS_PRESS}
      </Button>
      {BROWSER_NAV_ACTIONS.map((action) => (
        <Button
          key={action}
          variant="secondary"
          size="small"
          disabledReason={held}
          title={held}
          onClick={(e) => {
            if (presses.taken(e)) onNav(action, e.timeStamp);
          }}
        >
          {NAV_WORDS[action]}
        </Button>
      ))}
      <Button
        variant="secondary"
        size="small"
        disabledReason={held}
        title={held}
        onClick={(e) => {
          if (presses.taken(e)) onCopy(e.timeStamp);
        }}
      >
        {COPY_PRESS}
      </Button>
    </div>
  );
}

export interface PageTabsProps {
  tabs: readonly BrowserTab[];
  /** Why no tab is put in front now, or undefined where one is. */
  held: string | undefined;
  /** A press putting tab in front, at the instant its click says (`timeStamp`). */
  onTab: (tab: string, at: number) => void;
}

/** The page's tabs, in the box's order, under their heading: each but the one in front put there by its press. */
export function PageTabs({ tabs, held, onTab }: PageTabsProps) {
  const phone = useScreenBelow(PHONE_BREAKPOINT);
  const own = useRef<HTMLDivElement>(null);
  const presses = useStillPresses(own);
  const heading = useId();
  if (tabs.length === 0) return null;
  const list = (
    <ul aria-labelledby={heading} className="browser-control-tabs">
      {tabs.map((tab) => (
        <li key={tab.id}>
          <Button
            variant="ghost"
            size="small"
            wrap
            block
            aria-current={tab.front ? "true" : undefined}
            disabledReason={tab.front ? undefined : held}
            title={tab.front ? undefined : held}
            className="browser-control-tab"
            onClick={
              tab.front
                ? undefined
                : (e) => {
                    if (presses.taken(e)) onTab(tab.id, e.timeStamp);
                  }
            }
          >
            <TabWords tab={tab} />
          </Button>
        </li>
      ))}
    </ul>
  );
  return (
    <div ref={own} {...presses.watch}>
      {phone ? (
        <Disclosure lazy title={plural(tabs.length, "tab")} size="compact" headingLevel="none">
          <p id={heading} className="sr-only">
            {TABS_LABEL}
          </p>
          {list}
        </Disclosure>
      ) : (
        <>
          <p id={heading} className="browser-control-tabs-heading">
            {TABS_LABEL}
          </p>
          {list}
        </>
      )}
    </div>
  );
}

/** A tab's host as the panel shows it: a web address's host, or words for any other. */
function hostOf(tab: BrowserTab): { web: string } | { words: string } {
  const shown = displayAddress(tab.url, tab.url_cut);
  return shown.kind === "web" ? { web: shown.host } : { words: shown.words };
}

/** A tab's title as the page wrote it, isolated for direction, marked where the box cut it. */
function Title({ tab }: { tab: BrowserTab }) {
  if (!tab.title) return <>{TAB_WORDS.untitled}</>;
  return (
    <bdi className="browser-control-page-text">
      {tab.title}
      {tab.title_cut ? "…" : ""}
    </bdi>
  );
}

/** A tab named inline, in a sentence: its title, then its host. */
export function TabName({ tab }: { tab: BrowserTab }) {
  const host = hostOf(tab);
  return (
    <>
      <Title tab={tab} />, {"web" in host ? <bdi>{host.web}</bdi> : host.words}
    </>
  );
}

/** A tab named in words a screen reader hears: its title, then its host. */
export function tabWords(tab: BrowserTab): string {
  const host = hostOf(tab);
  const title = tab.title ? `${tab.title}${tab.title_cut ? "…" : ""}` : TAB_WORDS.untitled;
  return `${title}, ${"web" in host ? host.web : host.words}`;
}

/** A tab's title, its marks, and its host. */
function TabWords({ tab }: { tab: BrowserTab }) {
  const host = hostOf(tab);
  const marks = [
    tab.front && (
      <Tag key="front" size="xs" variant="info">
        {TAB_WORDS.front}
      </Tag>
    ),
    tab.loading && (
      <Tag key="loading" size="xs">
        {TAB_WORDS.loading}
      </Tag>
    ),
    tab.crashed && (
      <Tag key="crashed" size="xs" variant="danger">
        {TAB_WORDS.crashed}
      </Tag>
    ),
  ].filter(Boolean);
  return (
    <span className="browser-control-tab-words">
      <span
        className={cx("browser-control-tab-title clamp", tab.title && "browser-control-tab-quote")}
      >
        <Title tab={tab} />
      </span>{" "}
      {marks.length > 0 && (
        <>
          <span className="browser-control-tab-marks">{marks}</span>{" "}
        </>
      )}
      <span className="browser-control-tab-host">
        {"web" in host ? <bdi>{host.web}</bdi> : host.words}
      </span>
    </span>
  );
}
