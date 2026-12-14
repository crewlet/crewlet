/**
 * Copy text that is still being read when the press asks for it.
 *
 * ITS OWN MODULE, not `lib/pageLink.ts`'s: the command palette imports that
 * one, so whatever it holds is fetched with the palette, and only a screen
 * that copies what it must read first needs this.
 */
import { writeClipboard } from "@crewlethq/ui";

/**
 * Write what `read` answers. Where `ClipboardItem` takes a promise the write is made
 * at the press, so a browser that ties the clipboard to it keeps it; a failed read throws.
 */
export async function copyWhole(read: () => Promise<string>): Promise<boolean> {
  const clipboard = typeof navigator === "undefined" ? undefined : navigator.clipboard;
  const Item = typeof ClipboardItem === "undefined" ? undefined : ClipboardItem;
  if (Item?.supports?.("text/plain") && clipboard?.write) {
    const text = read();
    const blob = text.then((t) => new Blob([t], { type: "text/plain" }));
    try {
      await clipboard.write([new Item({ "text/plain": blob })]);
      return true;
    } catch {
      // The item, not the read: a browser that refuses before it reads the item, as a
      // permission check does, leaves the item's failure, the read's own, unhandled.
      await blob;
      return false;
    }
  }
  return writeClipboard(await read());
}
