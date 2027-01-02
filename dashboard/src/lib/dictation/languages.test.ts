/**
 * The language dictation begins in, and how the languages are listed.
 */
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { chooseLanguage, dictationLanguage, ordered, spoken } from "./languages.ts";

const speaks = (...tags: string[]) => vi.spyOn(navigator, "languages", "get").mockReturnValue(tags);

beforeEach(() => localStorage.clear());
afterEach(() => vi.restoreAllMocks());

test.each([
  ["de-AT", "de"],
  ["en", "en-US"],
  ["en-US", "en-US"],
  ["en-CA", "en-CA"],
  ["en-NZ", "en-GB"],
  ["en-IN", "en-GB"],
  ["zh-CN", "zh-Hans"],
  ["zh-TW", "zh-Hant"],
  ["zh-HK", "zh-Hant"],
  ["sr", "sr"],
  ["sr-Latn-RS", "sr-Latn"],
  ["no", "no-Bokmål"],
  ["nb-NO", "no-Bokmål"],
  ["nn-NO", "no-Nynorsk"],
  ["hi-IN", "hi"],
  ["ja-JP", "ja"],
  ["ar-EG", "ar-EG"],
  ["ar-SA", "ar"],
  ["uz-UZ", "uz-Latn"],
  ["ckb-IQ", "ku-Sorani"],
  ["fa-IR", "fa"],
])("a browser in %s begins in %s", (tag, code) => {
  speaks(tag);
  expect(dictationLanguage()?.code).toBe(code);
});

test("the first of the browser's languages that there is a pack for is taken", () => {
  speaks("sw-KE", "not a tag", "fr-CH", "de-CH");
  expect(dictationLanguage()?.code).toBe("fr");
  expect(dictationLanguage(["de", "en-US"])?.code).toBe("de");
  speaks("sw-KE");
  expect(dictationLanguage()).toBeUndefined();
});

test("a choice is kept, and goes before the browser's languages", () => {
  speaks("fr-CH");
  chooseLanguage("fa");
  expect(dictationLanguage()?.code).toBe("fa");
  expect(localStorage.getItem("crewlet_dictation_language")).toBe("fa");
  localStorage.setItem("crewlet_dictation_language", "a code of another build");
  expect(dictationLanguage()?.code).toBe("fr");
});

test("the browser's languages are listed first, the rest by their English names", () => {
  speaks("fa-IR", "de-DE", "de-AT");
  const codes = ordered(["zh-Hans", "de", "ar", "fa", "a code this build has no name for"]);
  expect(codes.map((l) => l.code)).toEqual(["fa", "de", "ar", "zh-Hans"]);
});

test("each language is shown under its own name", () => {
  expect(["de", "fa", "zh-Hans"].map((code) => spoken(code)?.own)).toEqual([
    "Deutsch",
    "فارسی",
    "中文（简体）",
  ]);
});
