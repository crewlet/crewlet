/**
 * WHOEVER APPROVES A TEXT GOES BY ITS PICTURE, so two texts that say different things are two pictures, wherever
 * their lines wrap; and nothing of a text is so far down that it is missed.
 */
import "~/test/layout.tsx";
import { afterEach, expect, test } from "vitest";
import { page } from "vitest/browser";
import { flushSync } from "react-dom";
import { createRoot, type Root } from "react-dom/client";
import { laidOut } from "~/test/laidOut.ts";
import { ExactText } from "./ExactText.tsx";

let root: Root | undefined;
let host: HTMLElement | undefined;

afterEach(() => {
  flushSync(() => root?.unmount());
  host?.remove();
  delete document.documentElement.dataset.theme;
});

/** One text in boxes of other widths, each a letter wider than the last, in cells that keep the next in its place. */
const WIDTHS = Array.from({ length: 24 }, (_, i) => 330 + i * 7.2);
const CELL = { width: 520, height: 130 };

async function drawn(text: string): Promise<ImageData[]> {
  flushSync(() => root?.unmount());
  host?.remove();
  host = document.createElement("div");
  host.style.cssText = `width: ${CELL.width}px; background: var(--color-surface-background);`;
  document.body.append(host);
  root = createRoot(host);
  flushSync(() =>
    root!.render(
      WIDTHS.map((width) => (
        <div key={width} style={{ height: CELL.height, overflow: "hidden" }}>
          <div style={{ width, overflow: "hidden" }}>
            <ExactText text={text} />
          </div>
        </div>
      )),
    ),
  );
  await document.fonts.ready;
  await laidOut();
  const image = new Image();
  image.src = `data:image/png;base64,${await page.screenshot({ element: host, save: false })}`;
  await image.decode();
  const canvas = document.createElement("canvas");
  canvas.width = image.naturalWidth;
  canvas.height = image.naturalHeight;
  const on = canvas.getContext("2d")!;
  on.drawImage(image, 0, 0);
  return WIDTHS.map((_, i) => on.getImageData(0, i * CELL.height, CELL.width, CELL.height));
}

/** How many pixels of two pictures differ by enough to be seen: an eighth of the way from black to white. */
function apart(one: ImageData, other: ImageData): number {
  let n = 0;
  for (let i = 0; i < one.data.length; i += 4) {
    const by = [0, 1, 2].map((c) => Math.abs(one.data[i + c]! - other.data[i + c]!));
    if (Math.max(...by) >= 32) n += 1;
  }
  return n;
}

// A SWEEP, since a width may hide what the next one shows: a blank, a break or a hyphen at the end of a row. Each
// pair stands behind words that bring it there at one of the widths. Mutation: leave out the numbers, the mark of a
// blank, the one of a tab, the codes or the order of the words, or let blanks hang over the end of a row, and a pair
// becomes one picture.
const LEAD = 'echo "the notes of the release" > /srv/notes';
test.each([
  [
    "a line that wraps and two lines",
    "# see: /srv/app/clean --all",
    "# see: \n/srv/app/clean --all",
  ],
  ["a break that a blank takes back", "echo \\\necho ran", "echo \\ \necho ran"],
  ["a break that a tab takes back", "echo \\\necho ran", "echo \\\t\necho ran"],
  ["a tab and its width in blanks", "cat <<-EOF\n\tEOF\nls", "cat <<-EOF\n        EOF\nls"],
  ["a word with a hyphen and two words", "rm -r /srv/app-old", "rm -r /srv/app- old"],
  ["a few blanks and many", `grep "a${" ".repeat(4)}b"`, `grep "a${" ".repeat(40)}b"`],
  ["a space and a blank that is none", "echo ok # ; halt", "echo ok\u00a0# ; halt"],
  ["a sign that nobody sees and none", "rm /srv/ap\u200bp", "rm /srv/app"],
  ["such a sign and its code", "rm /srv/ap\u200bp", "rm /srv/ap\\u200bp"],
  ["words from right to left", "mv \u05d0 1", "mv 1 \u05d0"],
  ["empty lines and words that say so", "ls\n\n\n\nid", "ls\n3 empty lines\nid"],
])("%s are two pictures at any width", async (_, one, other) => {
  await page.viewport(CELL.width, CELL.height * WIDTHS.length);
  const wrapped = (text: string) => `${LEAD} ; ${text}`;
  const [first, again, second] = [
    await drawn(wrapped(one)),
    await drawn(wrapped(one)),
    await drawn(wrapped(other)),
  ];
  // A FIFTH OF A LETTER'S CELL (7 by 15 pixels) is seen, and the same text twice is one picture.
  first.forEach((picture, i) => {
    expect(apart(picture, again[i]!), `${WIDTHS[i]}px, twice`).toBe(0);
    expect(apart(picture, second[i]!), `${WIDTHS[i]}px`).toBeGreaterThanOrEqual(21);
  });
});

// MANY A LETTER LOOKS LIKE ONE OF ASCII, by whichever font has it. Mutation: leave out the line under it.
test("what isn't ASCII has a line under it", async () => {
  await drawn("curl https://ex\u0430mple.com");
  const other = host!.querySelector(".exact-text__other")!;
  expect(other.textContent).toBe("\u0430");
  expect(getComputedStyle(other).textDecorationLine).toBe("underline");
});

// Mutation: draw each empty line as a row of its own, and the last command is 70,000 px below the first.
test("what follows thousands of empty lines stands right beneath them", async () => {
  await page.viewport(560, 720);
  const text = `systemctl status api${"\n".repeat(4000)}systemctl stop api`;
  await drawn(text);
  const pre = host!.querySelector(".exact-text")!;
  expect(pre.textContent).toBe(text);
  expect(pre.getBoundingClientRect().height).toBeLessThan(CELL.height);
});

// THE MARKS ARE NO PART OF THE TEXT. Mutation: write one of them into the page, and it is copied with it.
test("what is selected is the text itself", async () => {
  await page.viewport(560, 720);
  const text = "set -eu\n\n\n\nrm\u200b -rf  /srv/a\tb \\ \n  \u05d0\u05d1 1 \u0430pp\u00a0#";
  await drawn(text);
  getSelection()!.selectAllChildren(host!.querySelector(".exact-text")!);
  expect(getSelection()!.toString()).toBe(text);
});
