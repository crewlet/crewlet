/**
 * The marks a change's row draws, wherever the row is mounted, and every
 * Gitlet screen draws the same way: who did something, as a face and a name,
 * a branch, and the look of a check's state. The marks only Gitlet's own
 * pages draw (a commit's id, a byline, a directory entry, a ref, a check's
 * verdict, a tag) are `pageMarks.tsx`'s.
 *
 * # Why each mark is written once, in one of two modules
 *
 * A code host is read by its small marks — a commit's seven characters, the
 * face beside a name, the folder beside a directory — and a reader learns
 * them once. Drawn per screen, the history drew a commit's id one way and
 * the blame another, and a seat was a face on one screen and a bare name on
 * the next. So each mark is written once, and every screen draws it.
 *
 * TWO MODULES, because a change's row (`ChangeRow.tsx`) is drawn in listings
 * other screens mount, Home's among them, and a module both Home and a page
 * read is bundled, with every mark either draws, into a chunk Home fetches.
 * The row's marks are here; the rest stay with the pages that draw them.
 *
 * ONLY A BRANCH IS COLOURED, in the kit's code-ref chip (the seventh
 * exception); faces, directories and files are told apart by drawing and name,
 * never by hue (`docs/reference/dashboard-design.md`, "The one rule").
 */

import "~/styles/gitlet.css";

import { Fragment, type ComponentType } from "react";
import type { AvatarVerdict } from "@crewlethq/ui";
import { ProductMark } from "@crewlethq/icons/product-mark";
import {
  CircleCheckGlyph,
  CircleDashedGlyph,
  CircleStopGlyph,
  CircleXGlyph,
  GitBranchGlyph,
  type GlyphProps,
} from "@crewlethq/icons/glyphs";
import { SeatAvatar } from "~/ui/SeatAvatar.tsx";
import { useSeatBadgeOf } from "~/lib/seats.ts";

/** Gitlet itself as a writer: a merge commit it built, a branch it moved. */
export const GITLET = Object.freeze({ product: "gitlet" as const });

/** Who did something: a seat's handle, a name, or Gitlet itself. */
export type Who = string | typeof GITLET;

/** The product mark's size at each face's: the kit avatar's 20, 26 and 32 px, or the words'. */
const MARK_SIZE = { xs: 20, sm: 26, md: 32, text: "1.15em" } as const;

/**
 * Who someone is, as a face: a seat by its handle or its name, off the chart —
 * an agent as its own character, a person as initials on the neutral badge —
 * or, for a name the chart does not hold (a git author line written by
 * somebody's own git), that name's initials; Gitlet, its product mark.
 * Decorative: the name is always printed beside it.
 */
export function Face({
  who,
  size = "xs",
  verdict,
  ring,
}: {
  who: Who;
  /** A step, or `text`: a face inside a line of code or prose, sized by the words around it. */
  size?: "xs" | "sm" | "md" | "text";
  /** A reviewer's verdict on the kit's corner, in a change's row alone. */
  verdict?: AvatarVerdict | undefined;
  /** The reader's own face. */
  ring?: "brand" | undefined;
}) {
  const badge = useSeatBadgeOf();
  if (typeof who !== "string") {
    return (
      <span className="code-face" aria-hidden="true">
        <ProductMark
          product={who.product}
          size={MARK_SIZE[size]}
          drawing={size === "text" ? "small" : "auto"}
        />
      </span>
    );
  }
  const seat = badge(who);
  return (
    <SeatAvatar
      name={seat.name || who}
      size={size}
      kind={seat.kind === "human" ? "human" : "agent"}
      avatar={seat.avatar}
      verdict={verdict}
      ring={ring}
      decorative
    />
  );
}

/** A seat's name off the chart, the words it was given where the chart has none, or "Gitlet". */
export function useWhoName(): (who: Who) => string {
  const badge = useSeatBadgeOf();
  return (who) => (typeof who === "string" ? badge(who).name || who : "Gitlet");
}

/**
 * A branch as Gitlet names it: the kit's code-ref chip with its glyph (the
 * seventh exception), a link where the host gives one, which keeps `.prose-link`.
 */
export function BranchChip({ name, href }: { name: string; href?: string | undefined }) {
  const inner = (
    <>
      <GitBranchGlyph size="xs" />
      <span>
        <SlashBreaks text={name} />
      </span>
    </>
  );
  return href ? (
    <a className="code-branch-chip prose-link" href={href}>
      {inner}
    </a>
  ) : (
    <span className="code-branch-chip">{inner}</span>
  );
}

/** A branch or a path that wraps after its slashes, so a narrow column breaks it between its
 *  parts, never mid-word. */
export function SlashBreaks({ text }: { text: string }) {
  const parts = text.split("/");
  return (
    <>
      {parts.map((part, i) => (
        <Fragment key={i}>
          {part}
          {i < parts.length - 1 && (
            <>
              /<wbr />
            </>
          )}
        </Fragment>
      ))}
    </>
  );
}

/** Each rollup state's glyph and ink: a cross only for a failure, never for an absence. */
export const ROLLUP_LOOK: Readonly<
  Record<string, { glyph: ComponentType<GlyphProps> | "spinner"; tone: string }>
> = {
  passed: { glyph: CircleCheckGlyph, tone: "success" },
  failing: { glyph: CircleXGlyph, tone: "danger" },
  running: { glyph: "spinner", tone: "info" },
  pending: { glyph: CircleDashedGlyph, tone: "neutral" },
  cancelled: { glyph: CircleStopGlyph, tone: "neutral" },
};
