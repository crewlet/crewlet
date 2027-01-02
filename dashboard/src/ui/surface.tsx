/**
 * The parts a page is built from: a centred column of parts, and the three forms a part takes.
 * Which one is which question (docs/reference/dashboard-design.md, "Which form a page takes"):
 * things chosen between are cards (`SubjectCard` in the kit's `CardGrid`), things read by their
 * name or time are rows (`RowList`), settings are rows with the control at the end (`SetRow` in
 * the kit's `SettingsTable`), and things compared with each other stay a table (`DataGrid`).
 *
 * A SUBJECT HAS TWO LINES AT MOST: its name, and under it either quiet words or amber ones, which
 * say what waits for the reader or a limit that is near. `Second` refuses both at once.
 */

import {
  createContext,
  useContext,
  useId,
  useLayoutEffect,
  useReducer,
  useRef,
  useState,
  type ReactNode,
} from "react";
import {
  HeadingLevelProvider,
  RelativeTime,
  SettingsTable,
  cx,
  headingTag,
  nextHeadingLevel,
  useHeadingLevel,
  type SettingsTableRowProps,
} from "@crewlethq/ui";
import { useListKeys } from "~/app/frame/listKeys.ts";
import "~/styles/surface.css";

/** The line under a name: quiet words, or the amber ones that take their place. */
export type Second = { quiet?: ReactNode; waits?: never } | { waits: ReactNode; quiet?: never };

/** A page that is read down rather than across, centred at one width. */
export function Column({ children }: { children: ReactNode }) {
  return <div className="surface-column">{children}</div>;
}

/** A headed stretch of a page, its heading on the page and not on the surface under it. */
export function Part({
  title,
  end,
  held,
  children,
}: {
  title: ReactNode;
  /** One link or button at the heading's end. */
  end?: ReactNode;
  /** Why this reader can change nothing in it: said once here, and every control in it is held. */
  held?: string | undefined;
  children: ReactNode;
}) {
  const id = useId();
  const level = useHeadingLevel();
  const Heading = headingTag(level);
  return (
    <section className="surface-part" aria-labelledby={id}>
      <div className="surface-part-head">
        <Heading className="surface-part-title" id={id}>
          {title}
        </Heading>
        {end}
      </div>
      {held && <p className="surface-held">{held}</p>}
      <HeadingLevelProvider level={nextHeadingLevel(level)}>
        <HeldAll why={held}>{children}</HeldAll>
      </HeadingLevelProvider>
    </section>
  );
}

/** Tells the list that a row came or went, so `j` and `k` step the rows that are there. */
const RowsChanged = createContext<(() => void) | null>(null);

/** Things read by their name or their time: one surface of rows, stepped with `j`, `k` and Enter. */
export function RowList({
  label,
  beside = false,
  children,
}: {
  /** What the rows are, for a reader who hears the page. */
  label: string;
  /** Quiet words stand beside the name. Amber ones stay under it, as the one second line. */
  beside?: boolean;
  children: ReactNode;
}) {
  const root = useRef<HTMLUListElement>(null);
  const [keys, setKeys] = useState<readonly string[]>([]);
  const [, changed] = useReducer((n: number) => n + 1, 0);
  // READ OFF THE PAGE, since a row may be drawn by any component under the list: the order is the
  // document's. A list whose rows stand keeps its array, so this settles in one more pass.
  useLayoutEffect(() => {
    const rows = root.current?.querySelectorAll<HTMLElement>("[data-key]") ?? [];
    const now = [...rows].map((row) => row.getAttribute("data-key")!);
    setKeys((was) => (was.length === now.length && was.every((k, i) => k === now[i]) ? was : now));
  });
  useListKeys({ root, keys });
  return (
    <RowsChanged.Provider value={changed}>
      <ul
        ref={root}
        className={cx("surface-rows", beside && "surface-rows-beside")}
        aria-label={label}
      >
        {children}
      </ul>
    </RowsChanged.Provider>
  );
}

/** One thing in a `RowList`. With `href` the whole row is its link, and `end` stays pressable. */
export function Row({
  face,
  name,
  mark = false,
  quiet,
  waits,
  when,
  end,
  href,
}: {
  /** Who or what it is: an avatar, an app's mark, a sign. */
  face?: ReactNode;
  name: ReactNode;
  /** The amber diamond after the name: something in it waits for the reader. */
  mark?: boolean;
  when?: Date | undefined;
  /** At the row's end: a word, a button. */
  end?: ReactNode;
  href?: string | undefined;
} & Second) {
  const key = useId();
  const changed = useContext(RowsChanged);
  const steps = href !== undefined;
  useLayoutEffect(() => {
    changed?.();
    return () => changed?.();
  }, [changed, steps]);
  return (
    <li className="surface-row" data-key={steps ? key : undefined}>
      {face && <Face waits={Boolean(waits) && !mark}>{face}</Face>}
      <div className="surface-words">
        <NameLine name={name} href={href} mark={mark} waits={waits} />
        <SecondLine quiet={quiet} waits={waits} />
      </div>
      {when && <RelativeTime className="surface-when" value={when} />}
      {end && <div className="surface-end">{end}</div>}
    </li>
  );
}

/**
 * Something a reader chooses: a card of its own, in the kit's `CardGrid`. Its name and its second
 * line are one line each, cut where they are longer, so the cards of a grid are equally high.
 */
export function SubjectCard({
  face,
  name,
  code,
  mark = false,
  quiet,
  waits,
  href,
  children,
}: {
  face?: ReactNode;
  name: ReactNode;
  /** Its short key, which stays whole where the name is cut. */
  code?: string;
  /** The amber diamond after the name: something in it waits for the reader. */
  mark?: boolean;
  href?: string | undefined;
  /** What tells this one from the others, under its name. */
  children?: ReactNode;
} & Second) {
  const [cut, setCut] = useState<string>();
  return (
    // THE WHOLE OF A LINE THAT WAS CUT, in the card's own title: its link covers the words, so a title
    // of theirs would never show.
    <div
      className="surface-card"
      title={cut}
      onPointerEnter={(e) => setCut(cutLines(e.currentTarget))}
    >
      <div className="surface-card-head">
        {face && <Face>{face}</Face>}
        <div className="surface-words">
          <NameLine name={name} code={code} href={href} mark={mark} waits={waits} />
          <SecondLine quiet={quiet} waits={waits} />
        </div>
      </div>
      {children}
    </div>
  );
}

/** The name and the second line of a card, each whole, where the card has no room for it. */
function cutLines(card: HTMLElement): string | undefined {
  const lines = card.querySelectorAll<HTMLElement>(
    ".surface-card-head :is(.surface-cut, .surface-quiet, .surface-waits)",
  );
  const cut = [...lines].filter((line) => line.scrollWidth > line.clientWidth);
  return cut.map((line) => line.textContent).join("\n") || undefined;
}

/** Why what a control stands in can't be changed by this reader, undefined where it can. */
const Held = createContext<string | undefined>(undefined);

/** The reason of the `SetRow` or `Part` a control stands in, for it to draw itself held with. */
export function useHeld(): string | undefined {
  return useContext(Held);
}

/** Holds every control inside for one reason, which the page says itself, in a notice. */
export function HeldAll({ why, children }: { why: string | undefined; children: ReactNode }) {
  const around = useHeld();
  return <Held.Provider value={why || around}>{children}</Held.Provider>;
}

/**
 * One setting: what it is called, what it is set to, whose value that is and the control that
 * changes it. A reader who may not change it keeps the control, held, and reads the reason under
 * the name: a control hands itself the reason with `useHeld`. A reason that holds everything
 * around the row is said there and not again in it. The rest is the kit's row.
 */
export function SetRow({
  face,
  label,
  quiet,
  value,
  from,
  control,
  held,
  ...rest
}: {
  face?: ReactNode;
  label: ReactNode;
  /** One line on what it does. A reason of the row's own takes its place. */
  quiet?: ReactNode;
  value?: ReactNode;
  /** Whose value it is, as a link to where that is set. */
  from?: ReactNode;
  control?: ReactNode;
  /** Why this reader can't change it. */
  held?: string | undefined;
} & Omit<SettingsTableRowProps, "label" | "children" | "source" | "actions" | "resetHeld">) {
  const around = useHeld();
  const line = held && held !== around ? held : quiet;
  const why = held || around;
  return (
    <Held.Provider value={why}>
      <SettingsTable.Row
        {...rest}
        label={
          face || line ? (
            <span className="surface-set">
              {face && <Face>{face}</Face>}
              <span className="surface-words">
                <span>{label}</span>
                {line && <span className="surface-quiet">{line}</span>}
              </span>
            </span>
          ) : (
            label
          )
        }
        source={from}
        actions={control}
        resetHeld={why}
      >
        {value}
      </SettingsTable.Row>
    </Held.Provider>
  );
}

/** A subject's face, with the amber diamond at its corner where the subject waits. */
function Face({ waits = false, children }: { waits?: boolean; children: ReactNode }) {
  return (
    <span className="surface-face">
      {children}
      {waits && <span className="surface-diamond" aria-hidden="true" />}
    </span>
  );
}

/** A subject's name, as a link that covers its whole row or card, and its mark. */
function NameLine({
  name,
  code,
  href,
  mark,
  waits,
}: {
  name: ReactNode;
  code?: string | undefined;
  href: string | undefined;
  mark: boolean;
  waits: ReactNode;
}) {
  const words = (
    <>
      <span className="surface-cut">{name}</span>
      {code && (
        <>
          {" "}
          <span className="key-mark">{code}</span>
        </>
      )}
    </>
  );
  return (
    <span className="surface-name">
      {href === undefined ? (
        words
      ) : (
        <a className="surface-link" data-list-link="" href={href}>
          {words}
        </a>
      )}
      {mark && (
        <>
          <span className="surface-diamond" aria-hidden="true" />
          {/* THE AMBER WORDS SAY IT where there are any. */}
          {!waits && <span className="sr-only">Waits for you</span>}
        </>
      )}
    </span>
  );
}

function SecondLine({ quiet, waits }: { quiet?: ReactNode; waits?: ReactNode }) {
  if (waits) return <span className="surface-waits">{waits}</span>;
  return quiet ? <span className="surface-quiet">{quiet}</span> : null;
}
