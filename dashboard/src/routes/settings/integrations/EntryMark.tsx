/** An entry's mark in the integrations' room: its app's own, or the logo an installed module brings. */

import { VendorMark } from "@crewlethq/icons";
import type { GlyphSize } from "@crewlethq/icons/glyphs";
import { ModuleLogo } from "~/components/AppMark.tsx";
import type { Entry } from "./entries.ts";

/** Hidden from a screen reader: the app's name always stands beside it. */
export function EntryMark({
  entry,
  size,
  className,
}: {
  entry: Entry;
  size: GlyphSize;
  className?: string;
}) {
  if (entry.vendor)
    return <VendorMark vendor={entry.vendor} size={size} aria-hidden className={className} />;
  return <ModuleLogo logo={entry.module?.logo ?? ""} size={size} />;
}
