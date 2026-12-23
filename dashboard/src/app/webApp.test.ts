// @vitest-environment node
/**
 * The dashboard as an app of its own on a home screen, which is where an iPhone
 * gives notifications: what its manifest says, against what the page and the
 * build are.
 *
 * That the engine serves each file is `internal/api`'s
 * `TestTheBuiltDashboardCanBeInstalledAndTold`.
 */

import { readFileSync } from "node:fs";
import { join } from "node:path";
import { expect, test } from "vitest";
import { PUSH_WORKER_SCOPE } from "~/contract/push.ts";

const read = (path: string) => readFileSync(join(process.cwd(), path));

interface Manifest {
  id: string;
  name: string;
  short_name: string;
  start_url: string;
  scope: string;
  display: string;
  background_color: string;
  icons: { src: string; sizes: string; type: string; purpose?: string }[];
}
const manifest = JSON.parse(read("src/app/manifest.webmanifest").toString()) as Manifest;

// AN IPHONE GIVES NOTIFICATIONS to a page it opens as an app of its own alone.
// Mutation: `"display": "browser"`.
test("it opens as an app of its own, at the page the worker is for", () => {
  expect(manifest.display).toBe("standalone");
  expect(manifest.id).toBe(PUSH_WORKER_SCOPE);
  expect(manifest.start_url).toBe(PUSH_WORKER_SCOPE);
  expect(manifest.scope).toBe(PUSH_WORKER_SCOPE);
  expect(manifest.name).toBe("Crewlet");
  // A HOME SCREEN CUTS A LONGER ONE.
  expect(manifest.short_name.length).toBeLessThanOrEqual(12);
});

test("it opens on the dark theme's own ground, which its picture stands on", () => {
  const themes = read("node_modules/@crewlethq/tokens/dist/css/themes.css").toString();
  expect(themes).toContain(`--color-surface-background: ${manifest.background_color}`);
});

/** A PNG's own width and height, from its header. */
function sizeOf(png: Buffer): string {
  expect(png.subarray(1, 4).toString()).toBe("PNG");
  return `${png.readUInt32BE(16)}x${png.readUInt32BE(20)}`;
}

// CHROME INSTALLS NOTHING without a picture of 192 and one of 512, and draws one
// that is not the size it was promised badly. Mutation: name one the wrong size.
test("each picture is the size it says, and the ones an install needs are there", () => {
  for (const { src, sizes, type } of manifest.icons) {
    const file = /^\/static\/dashboard\/(icons\/[\w-]+\.png)$/.exec(src)?.[1];
    expect(file, `${src} is no picture of the build`).toBeTruthy();
    expect(sizeOf(read(`src/app/${file}`)), src).toBe(sizes);
    expect(type).toBe("image/png");
  }
  const plain = manifest.icons.filter((icon) => icon.purpose === undefined);
  expect(plain.map((icon) => icon.sizes)).toEqual(["192x192", "512x512"]);
  expect(manifest.icons.some((icon) => icon.purpose === "maskable")).toBe(true);
});
