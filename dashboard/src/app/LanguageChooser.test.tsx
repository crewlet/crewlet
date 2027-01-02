/**
 * The list of dictation's languages: the browser's first, each under its own
 * name, found by that or the English one, and what a language not here yet loads.
 */
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import type { DictationOffer } from "~/contract/dictation.ts";
import { openLanguageChooser } from "~/lib/dictation/chooser.ts";
import { dictationLanguage } from "~/lib/dictation/languages.ts";
import { dictationOffer, loadedFiles } from "~/lib/dictation/offer.ts";
import { LanguageChooserHost } from "./LanguageChooserHost.tsx";

vi.mock("~/lib/dictation/offer.ts", () => ({ dictationOffer: vi.fn(), loadedFiles: vi.fn() }));

const OFFER: DictationOffer = {
  module: { path: "/m", size: 1e6 },
  relaxed_module: { path: "/r", size: 1e6 },
  voice_detector: { path: "/v", size: 2e6 },
  packs: [
    { path: "/en", size: 35e6, languages: ["en-US", "en-GB"] },
    { path: "/fr-de", size: 32e6, languages: ["fr", "de"] },
    { path: "/fa", size: 33e6, languages: ["fa"] },
  ],
};

beforeEach(() => {
  localStorage.clear();
  vi.spyOn(navigator, "languages", "get").mockReturnValue(["de-AT", "en-US"]);
  vi.mocked(dictationOffer).mockResolvedValue(OFFER);
  vi.mocked(loadedFiles).mockResolvedValue(new Set(["/r", "/v", "/en"]));
});

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

async function open() {
  render(<LanguageChooserHost />);
  expect(screen.queryByRole("dialog")).toBeNull();
  act(() => openLanguageChooser());
  const dialog = await screen.findByRole("dialog", { name: "Dictation language" });
  await within(dialog).findByRole("option", { name: /Deutsch/ });
  return { dialog, field: within(dialog).getByRole("combobox") };
}

const rows = (dialog: HTMLElement) =>
  within(dialog)
    .getAllByRole("option")
    .map((row) => row.textContent);

test("the browser's languages lead, each under its own name with what its first use loads", async () => {
  const { dialog } = await open();
  const listed = rows(dialog);
  expect(listed).toHaveLength(5);
  expect(listed[0]).toMatch(/^Deutsch.*German · loads 32 MB the first time$/);
  // HERE ALREADY: nothing to load, and no second name to tell.
  expect(listed[1]).toBe("English (US)");
  expect(listed[2]).toBe("English (UK)");
  expect(listed[3]).toMatch(/^Français.*French/);
  expect(listed[4]).toMatch(/^فارسی.*Persian/);
});

test("a language is found by its own name, without its accents, and by its English one", async () => {
  const { dialog, field } = await open();
  for (const [typed, own] of [
    ["franc", "Français"],
    ["فار", "فارسی"],
    ["persian", "فارسی"],
  ] as const) {
    fireEvent.change(field, { target: { value: typed } });
    await waitFor(() => expect(rows(dialog)).toEqual([expect.stringContaining(own)]));
  }
  fireEvent.change(field, { target: { value: "klingon" } });
  expect(await within(dialog).findByText(/No language matches/)).toBeTruthy();
});

test("the one pressed is the one this browser dictates in from now on, and the list closes", async () => {
  const { dialog } = await open();
  expect(dictationLanguage()?.code).toBe("de");
  fireEvent.click(within(dialog).getByRole("option", { name: /فارسی/ }));
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  expect(dictationLanguage()?.code).toBe("fa");
});
