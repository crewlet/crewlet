/** An app's mark wherever one is drawn: its vendor's, or the logo an installed module brings. */

import { VendorMark } from "@crewlethq/icons";
import { PlugGlyph } from "@crewlethq/icons/glyphs";
import type { Entry } from "./entries.ts";

/** What the kit's named mark sizes come to, for a logo, which is sized in pixels. */
const PIXELS = { sm: 14, md: 16 } as const;

/**
 * A module's logo. ALWAYS THROUGH AN IMAGE, whose document runs no script and
 * loads nothing: the file is its author's, and put into the page it would be
 * the page's own.
 */
export function ModuleLogo({ logo, size }: { logo: string; size: number }) {
  if (!logo) return <PlugGlyph size={size} aria-hidden />;
  return (
    <img
      className="int-module-logo"
      // A `#` would end the picture and start a fragment, and encodeURI leaves it.
      src={`data:image/svg+xml,${encodeURI(logo).replaceAll("#", "%23")}`}
      width={size}
      height={size}
      alt=""
    />
  );
}

/** Hidden from a screen reader: the app's name always stands beside it. */
export function EntryMark({
  entry,
  size,
  className,
}: {
  entry: Entry;
  size: number | keyof typeof PIXELS;
  className?: string;
}) {
  if (entry.vendor)
    return <VendorMark vendor={entry.vendor} size={size} aria-hidden className={className} />;
  return (
    <ModuleLogo
      logo={entry.module?.logo ?? ""}
      size={typeof size === "number" ? size : PIXELS[size]}
    />
  );
}
