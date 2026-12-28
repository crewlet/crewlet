// THE DIRECTORY'S GROUPS, LAID OUT at 1440, 768 and 390px in light and dark,
// drawn as the page draws them (`directoryGroups`). Each group's heading stands
// over its lines, each name is whole on one line beside its mark and the widest
// state a line draws, in the page's own 17rem list column, and nothing runs out
// sideways.
import { afterEach, describe, expect, test } from "vitest";
import { page } from "vitest/browser";
import { flushSync } from "react-dom";
import { createRoot, type Root } from "react-dom/client";
import { DirectoryList } from "@crewlethq/ui";
import { overflowing } from "~/test/layout.tsx";
import { Router } from "~/app/router.tsx";
import { CATALOG } from "./entries.ts";
import { DIRECTORY, entryOf } from "./categories.ts";
import { directoryGroups } from "./Directory.tsx";
import type { BuiltInService, Model } from "./model.ts";

const SERVICES: BuiltInService[] = (["chat", "worklet", "doclet", "gitlet"] as const).map(
  (key) => ({
    key,
    name: { chat: "Chatlet", worklet: "Worklet", doclet: "Doclet", gitlet: "Gitlet" }[key],
    vendor: "Crewlet",
    known: true,
    on: key !== "doclet",
    sentence: "",
  }),
);

/**
 * Every app connected and needing attention, the widest state a line draws ("Needs attention"),
 * and email with the widest of its own ("Can’t be read").
 */
const ATTENTION = {
  email: { standing: null, unread: true },
  byKey: new Map(
    CATALOG.map((e) => [
      e.key,
      {
        configured: true,
        bucket: "attention",
        sections: e.surfaces.map((x) => ({ tool: { key: x.key, configured: true } })),
      },
    ]),
  ),
} as unknown as Model;

let host: HTMLElement | null = null;
let root: Root | null = null;

afterEach(() => {
  root?.unmount();
  host?.remove();
  root = null;
  host = null;
});

async function mount(width: number, theme: "light" | "dark") {
  await page.viewport(width, 1400);
  document.documentElement.setAttribute("data-theme", theme);
  host = document.createElement("div");
  // The page's list column (the kit's ListDetail list, 17rem) beside the page; the whole
  // screen on a phone, where the list is one pane.
  host.style.cssText = `width: ${width <= 390 ? `${width}px` : "17rem"};`;
  document.body.append(host);
  root = createRoot(host);
  const groups = directoryGroups(DIRECTORY, {
    kind: "meta_ads",
    model: ATTENTION,
    services: SERVICES,
  });
  flushSync(() =>
    root!.render(
      <Router>
        <DirectoryList label="Integrations" groups={groups} />
      </Router>,
    ),
  );
  await document.fonts.ready;
}

const HEADINGS = "h1, h2, h3, h4, h5, h6, [role='heading']";

/** Each group as drawn: its heading, and each line's name. */
function drawn(): [string, string[]][] {
  return [...host!.querySelectorAll(HEADINGS)].map((h) => [
    h.textContent ?? "",
    [...h.parentElement!.querySelectorAll(".crewlet-directory__label")].map(
      (label) => label.textContent ?? "",
    ),
  ]);
}

describe.each(["light", "dark"] as const)("on a %s document", (theme) => {
  test.each([1440, 768, 390])(
    "every group under its heading at %ipx, each name whole beside its mark and its state",
    async (width) => {
      await mount(width, theme);
      expect(drawn().slice(-2)).toEqual([
        ["Cloud and Infrastructure", ["Google Cloud", "SSH"]],
        ["Advertising", ["Meta Ads Manager"]],
      ]);
      const apps = new Set(
        DIRECTORY.flatMap((g) => g.lines).flatMap((line) => {
          const app = entryOf(line);
          return app ? [line.kind === "product" ? line.name : app.name] : [];
        }),
      );
      expect(host!.textContent).toContain("Can’t be read");
      expect(overflowing(host!)).toEqual([]);
      for (const label of host!.querySelectorAll<HTMLElement>(".crewlet-directory__label")) {
        // Whole on one line: never cut, never wrapped.
        expect(label.scrollWidth, label.textContent ?? "").toBeLessThanOrEqual(
          label.clientWidth + 1,
        );
        expect(label.getClientRects().length, label.textContent ?? "").toBe(1);
        // An app's line draws its state beside its whole name; the mark is centred on the name's line.
        if (apps.has(label.textContent ?? ""))
          expect(label.closest("a")!.textContent, label.textContent ?? "").toContain(
            "Needs attention",
          );
        const row = label.closest("a")!;
        const mark = row.querySelector("svg")!.getBoundingClientRect();
        const text = label.getBoundingClientRect();
        expect(
          Math.abs(mark.top + mark.height / 2 - (text.top + text.height / 2)),
          label.textContent ?? "",
        ).toBeLessThan(3);
      }
    },
  );
});
