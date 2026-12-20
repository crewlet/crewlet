/**
 * Who used the agent's browser while the turn ran, hold by hold: the person,
 * when, in which launch where the turn had more than one, how it ended and
 * what they said of it, whether the agent was held off, how fast their input
 * showed, and the box's report of the sites and tabs. Read and worded by
 * `holds.ts`, which says why every word of the box's is said as its own.
 *
 * NEVER PART OF THE PAGE OUTLINE Ask Crewlet is sent, as the browser's panel
 * is not: a site, a tab's title or a person's note can carry what they read or
 * typed there.
 *
 * EVERY WORD OF A PAGE'S OR A PERSON'S IS TEXT, isolated so its direction turns
 * nothing of Crewlet's around it: a site is its host, never a link; a tab's
 * title stands apart from its site, so one spelling an address is not read as
 * one; and a note is quoted whole, each of its paragraphs in its own direction.
 */

import { Fragment, useId, type ReactNode } from "react";
import { PRIVATE_ATTRIBUTE } from "~/app/assistant/fields.ts";
import { useShown } from "~/components/useShown.tsx";
import { fmtDateTime, fmtTime, plural } from "~/lib/format.ts";
import { useSeatBadgeOf } from "~/lib/seats.ts";
// THE BROWSER PANEL'S SHEET, which holds this section's rules beside the tab
// rows it draws a tab as.
import "~/styles/browser.css";
import { displayOrigin } from "../browser/address.ts";
import { TAB_WORDS } from "../browser/words.ts";
import { Facts } from "./Facts.tsx";
import {
  agentSaid,
  callsWords,
  endWords,
  heldLength,
  timingWords,
  unreadWords,
  type BrowserHold,
  type HeldTab,
  type HoldReport,
  type HoldTiming,
  type Said,
  type TurnHolds,
} from "./holds.ts";

/** How many sites, and tabs each way, a hold draws before "Show more": a glance at each. */
const SITES_SHOWN = 8;
const TABS_SHOWN = 4;

export function BrowserHolds({
  holds,
  launches,
}: {
  holds: TurnHolds;
  /** Each launch's place among the turn's, by its id, where it has more than one. */
  launches: ReadonlyMap<string, string>;
}) {
  const headId = useId();
  // A SEAT BY ITS NAME, as a note's sender is drawn: the record carries its handle.
  const badgeOf = useSeatBadgeOf();
  return (
    <section className="waterfall-notes" aria-labelledby={headId} {...{ [PRIVATE_ATTRIBUTE]: "" }}>
      <h2 className="t-label waterfall-subhead" id={headId}>
        People who used the agent&rsquo;s browser
      </h2>
      {holds.read.length > 0 && (
        <ul>
          {holds.read.map((h) => (
            <Hold
              key={h.id}
              hold={h}
              name={badgeOf(h.person).name}
              launch={launches.get(h.launchId) ?? ""}
            />
          ))}
        </ul>
      )}
      {holds.unread > 0 && (
        <p className="browser-hold-line">{unreadWords(holds.unread, holds.read.length)}</p>
      )}
    </section>
  );
}

function Hold({ hold, name, launch }: { hold: BrowserHold; name: string; launch: string }) {
  const { report, onScreen, inBox } = hold;
  const length = heldLength(hold);
  return (
    <li className="browser-hold measure">
      <p className="browser-hold-line">
        <bdi className="browser-hold-who">{name}</bdi> <When at={hold.from} /> to{" "}
        <When at={hold.to} />
        {length && (
          <>
            {" · "}
            <span className="nowrap">{length}</span>
          </>
        )}
        {launch && (
          <>
            {" · "}
            <span className="nowrap">in {launch}</span>
          </>
        )}
      </p>
      <p className="browser-hold-line">{endWords(hold)}</p>
      {hold.note && <blockquote className="browser-hold-note">{hold.note}</blockquote>}
      <Facts
        rows={[
          ["Agent", <Words key="agent" said={agentSaid(hold)} />],
          [
            "Input shown",
            onScreen || inBox ? (
              <>
                <div>On their screen: {timed(onScreen)}</div>
                <div>
                  {inBox
                    ? `In the box, by its own account: ${timingWords(inBox)}`
                    : "In the box: not measured"}
                </div>
              </>
            ) : (
              "Not measured"
            ),
          ],
        ]}
      />
      {report ? (
        <>
          <p className="browser-hold-line">Its box reported:</p>
          <Facts rows={reportRows(report)} />
        </>
      ) : (
        <p className="browser-hold-line">
          No report came from its box, so the sites, the tabs and any calls it refused are not
          known.
        </p>
      )}
    </li>
  );
}

/** One measure of how fast the input showed, or that it was not measured. */
const timed = (t: HoldTiming | null) => (t ? timingWords(t) : "not measured");

/** An instant, in the reader's zone, its day a hover away. */
function When({ at }: { at: string }) {
  return (
    <time className="nowrap" dateTime={at} title={fmtDateTime(at)}>
      {fmtTime(at)}
    </time>
  );
}

/** Words with instants in them. */
function Words({ said }: { said: Said }) {
  return said.map((part, i) => (typeof part === "string" ? part : <When key={i} at={part.at} />));
}

/**
 * What the box says of the agent's calls, the sites and the tabs. NO TAB OPENED
 * OR CLOSED IS SAID ONLY WHERE THE REPORT LEFT NONE OUT: one past its bound
 * drops the tabs it names, the closed ones first, into a count, which is said
 * as the only one where it names none.
 */
function reportRows(report: HoldReport): [string, ReactNode][] {
  const { origins, opened, closed, more } = report;
  const named = opened.length > 0 || closed.length > 0;
  return [
    ["Agent's calls", callsWords(report)],
    ["Sites loaded", origins.length > 0 ? <Sites origins={origins} /> : "None"],
    ["Tabs opened", opened.length > 0 && <Tabs tabs={opened} />],
    ["Tabs closed", closed.length > 0 && <Tabs tabs={closed} />],
    named
      ? ["Other tabs", more > 0 && `Opened or closed ${plural(more, "more time")}`]
      : [
          "Tabs",
          more > 0
            ? `Opened or closed ${plural(more, "time")}, none named in the report`
            : "None opened or closed",
        ],
  ];
}

/** Sites the box says its tabs loaded, in the order it saw each first. */
function Sites({ origins }: { origins: readonly string[] }) {
  const { rows, more, listID } = useShown([...new Set(origins.map(displayOrigin))], SITES_SHOWN);
  return (
    <>
      <span id={listID}>
        {rows.map((site, i) => (
          <Fragment key={site}>
            <span className="browser-hold-site">
              <bdi>{site}</bdi>
              {i < rows.length - 1 && ","}
            </span>{" "}
          </Fragment>
        ))}
      </span>
      {more}
    </>
  );
}

/** Tabs the box says opened or closed, each its title, then its site. */
function Tabs({ tabs }: { tabs: readonly HeldTab[] }) {
  const { rows, more, listID } = useShown(tabs, TABS_SHOWN);
  return (
    <>
      <ul className="browser-tabs" id={listID}>
        {rows.map((tab, i) => (
          <li key={i} className="browser-tab">
            <span>{tab.title ? <bdi>{tab.title}</bdi> : TAB_WORDS.untitled}</span>
            <bdi className="t-caption">{displayOrigin(tab.origin)}</bdi>
          </li>
        ))}
      </ul>
      {more}
    </>
  );
}
