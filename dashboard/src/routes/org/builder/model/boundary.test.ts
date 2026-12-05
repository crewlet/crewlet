// @vitest-environment node
/**
 * The builder core stays pure.
 *
 * Everything in this directory is meant to run under a test with a fake clock,
 * fake storage and a scripted engine, and to behave identically when React
 * runs a reducer twice. That holds only while no module here reaches for
 * React, the DOM, the network, the real clock or real randomness, and a single
 * `Date.now()` in a reducer would break it in a way no test of the reducer
 * notices. So the rule is read off the source text, in the idiom of
 * `ui/boundary.test.ts`:
 *
 * - runtime imports name a file in this directory, `~/lib/format.ts` (pure
 *   formatting), `~/lib/storage.ts` (the table of storage KEYS, which is
 *   constants and imports nothing — the storage itself is still injected), a
 *   module of `~/contract/` (the engine's own sets, which that directory's
 *   suite holds to data and shapes importing nothing but each other),
 *   `~/lib/avatar.ts` (the ONE reading of a seat's avatar, which imports
 *   nothing but the contract, held below), `~/lib/segment.ts` (the ONE rule
 *   of a URL path segment, which imports nothing, held below) or
 *   `~/protocol/configAnswer.ts` (the ONE reading of a `/config` refusal,
 *   which imports nothing but types and `engineAnswer.ts`, itself importing
 *   nothing but the contract's mark of an engine answer, both held below) or
 *   `~/protocol/retry.ts` (the ONE reading of the engine's wait, arithmetic
 *   importing nothing but the contract's bound, held below); the rest of
 *   `~/protocol` is imported for TYPES only, because its runtime half is the
 *   socket and `fetch`;
 * - no module names a browser or time global.
 */

import { describe, expect, test } from "vitest";

import { modules } from "~/test/source.ts";

/** The runtime imports the model may make from `~/protocol`: two pure readings. */
const CONFIG_ANSWER = "~/protocol/configAnswer.ts";
const RETRY = "~/protocol/retry.ts";

/** The one runtime import the model may make from `~/lib` beyond formatting and storage keys. */
const AVATAR = "~/lib/avatar.ts";

/** The one rule of a URL path segment, which a lead's unit path is built by: it imports nothing. */
const SEGMENT = "~/lib/segment.ts";

/** This directory, relative to `src/`. */
const MODEL = "routes/org/builder/model/";

/** The modules of this directory, tests excluded: a test may use whatever it needs. */
const sources = modules()
  .map(({ path, text }) => ({ name: path.slice(MODEL.length), path, text }))
  .filter(({ path, name }) => path.startsWith(MODEL) && !name.includes("/"));

/** Source without block comments, line comments or string contents, so prose cannot match. */
function code(text: string): string {
  return text
    .replace(/\/\*[\s\S]*?\*\//g, "")
    .replace(/^\s*\/\/.*$/gm, "")
    .replace(/`(?:\\[\s\S]|[^`\\])*`/g, "``")
    .replace(/"(?:\\.|[^"\\\n])*"/g, '""')
    .replace(/'(?:\\.|[^'\\\n])*'/g, "''");
}

/** Every import statement: its specifier and whether it is type-only. */
function imports(text: string): { spec: string; typeOnly: boolean }[] {
  const stripped = text.replace(/\/\*[\s\S]*?\*\//g, "").replace(/^\s*\/\/.*$/gm, "");
  const out: { spec: string; typeOnly: boolean }[] = [];
  for (const match of stripped.matchAll(
    /(?:^|[;\s])(import|export)(\s+type)?\s[^;"']*?\sfrom\s*["']([^"']+)["']/g,
  )) {
    out.push({ spec: match[3]!, typeOnly: match[2] !== undefined });
  }
  for (const match of stripped.matchAll(/(?:^|[;\s])import\s*["']([^"']+)["']/g)) {
    out.push({ spec: match[1]!, typeOnly: false });
  }
  for (const match of stripped.matchAll(/\bimport\(\s*["']([^"']+)["']/g)) {
    out.push({ spec: match[1]!, typeOnly: false });
  }
  return out;
}

const FORBIDDEN_GLOBALS: readonly [string, RegExp][] = [
  ["fetch", /\bfetch\s*\(/],
  ["window", /\bwindow\b/],
  ["globalThis", /\bglobalThis\b/],
  [
    "the DOM document",
    /\bdocument\s*\.\s*(?:getElement|querySelector|createElement|body|documentElement|addEventListener|activeElement)/,
  ],
  ["location", /\blocation\s*\./],
  ["navigator", /\bnavigator\b/],
  ["localStorage", /\blocalStorage\b/],
  ["sessionStorage", /\bsessionStorage\b/],
  ["setTimeout", /\bsetTimeout\b/],
  ["setInterval", /\bsetInterval\b/],
  ["Date.now", /\bDate\s*\.\s*now\b/],
  ["new Date", /\bnew\s+Date\b/],
  ["performance", /\bperformance\s*\./],
  ["Math.random", /\bMath\s*\.\s*random\b/],
  ["crypto", /\bcrypto\s*\./],
];

describe("the builder core", () => {
  test("has modules to check", () => {
    // A directory rename that left this suite reading nothing would pass
    // every assertion below.
    expect(sources.map((s) => s.name)).toEqual(expect.arrayContaining(["keys.ts", "document.ts"]));
  });

  test("imports at runtime only its own files, pure formatting and the contract, and the protocol for types only", () => {
    const offending: string[] = [];
    for (const { name, text } of sources) {
      for (const { spec, typeOnly } of imports(text)) {
        const allowed =
          spec.startsWith("./") ||
          spec === "~/lib/format.ts" ||
          spec === "~/lib/storage.ts" ||
          spec.startsWith("~/contract/") ||
          spec === CONFIG_ANSWER ||
          spec === RETRY ||
          spec === AVATAR ||
          spec === SEGMENT ||
          (typeOnly && spec.startsWith("~/protocol/"));
        if (!allowed) offending.push(`${name}: ${typeOnly ? "import type" : "import"} "${spec}"`);
      }
    }
    expect(offending).toEqual([]);
  });

  test("reads a /config refusal through a protocol module that is itself pure", () => {
    // THE ONE RUNTIME DOOR INTO ~/protocol, and it stays a door only while
    // what is behind it imports nothing at runtime: the day it reached for
    // `rest.ts` the model would be one import away from the network.
    // One step further, and no more: the rule of whose answer an answer is,
    // which `rest.ts` reads too, imports nothing but the contract (the
    // engine's mark), whose modules import nothing at runtime.
    const answer = modules().find(({ path }) => path === "protocol/configAnswer.ts");
    expect(answer, "protocol/configAnswer.ts is gone").toBeDefined();
    const runtime = imports(answer!.text).filter(({ typeOnly }) => !typeOnly);
    expect(runtime.map(({ spec }) => spec)).toEqual(["./engineAnswer.ts"]);
    const engine = modules().find(({ path }) => path === "protocol/engineAnswer.ts");
    expect(engine, "protocol/engineAnswer.ts is gone").toBeDefined();
    expect(
      imports(engine!.text)
        .filter(({ typeOnly }) => !typeOnly)
        .map(({ spec }) => spec),
    ).toEqual(["../contract/engine.ts"]);
    const mark = modules().find(({ path }) => path === "contract/engine.ts");
    expect(mark, "contract/engine.ts is gone").toBeDefined();
    expect(imports(mark!.text)).toEqual([]);
    for (const { text } of [answer!, engine!, mark!]) {
      const body = code(text);
      const reached = FORBIDDEN_GLOBALS.filter(([, pattern]) => pattern.test(body)).map(
        ([label]) => label,
      );
      expect(reached).toEqual([]);
    }
  });

  test("reads the engine's wait through a protocol module that is itself pure", () => {
    // THE SECOND DOOR: when a check is asked again is the engine's to say,
    // read the one way every retry here reads it. It stays a door only while
    // it is arithmetic over the contract's bound, which imports nothing.
    const retry = modules().find(({ path }) => path === "protocol/retry.ts");
    expect(retry, "protocol/retry.ts is gone").toBeDefined();
    const runtime = imports(retry!.text).filter(({ typeOnly }) => !typeOnly);
    expect(runtime.map(({ spec }) => spec)).toEqual(["../contract/retry.ts"]);
    const bound = modules().find(({ path }) => path === "contract/retry.ts");
    expect(bound, "contract/retry.ts is gone").toBeDefined();
    expect(imports(bound!.text)).toEqual([]);
    for (const { text } of [retry!, bound!]) {
      const body = code(text);
      const reached = FORBIDDEN_GLOBALS.filter(([, pattern]) => pattern.test(body)).map(
        ([label]) => label,
      );
      expect(reached).toEqual([]);
    }
  });

  test("reads a seat's avatar through a module that imports nothing but the contract", () => {
    // THE SAME KIND OF DOOR, for the same reason: a new agent's suggested
    // look is decided over the draft, and it reads the worn characters the
    // way every screen does. It stays a door only while what is behind it
    // reaches nothing but the engine's own sets.
    const avatar = modules().find(({ path }) => path === "lib/avatar.ts");
    expect(avatar, "lib/avatar.ts is gone").toBeDefined();
    const runtime = imports(avatar!.text).filter(({ typeOnly }) => !typeOnly);
    expect(runtime.length).toBeGreaterThan(0);
    expect(runtime.filter(({ spec }) => !/^(?:\.\.\/|~\/)contract\//.test(spec))).toEqual([]);
    const body = code(avatar!.text);
    const reached = FORBIDDEN_GLOBALS.filter(([, pattern]) => pattern.test(body)).map(
      ([label]) => label,
    );
    expect(reached).toEqual([]);
  });

  test("names no browser, network, clock or randomness global", () => {
    const offending: string[] = [];
    for (const { name, text } of sources) {
      const body = code(text);
      for (const [label, pattern] of FORBIDDEN_GLOBALS) {
        if (pattern.test(body)) offending.push(`${name}: ${label}`);
      }
    }
    expect(offending).toEqual([]);
  });

  test("the scan catches what it forbids", () => {
    // The guards above are regular expressions over text; prove each one
    // matches the thing it names, or a typo in a pattern passes silently.
    for (const [label, pattern] of FORBIDDEN_GLOBALS) {
      const sample: Record<string, string> = {
        fetch: "fetch(url)",
        window: "window.x",
        globalThis: "globalThis.x",
        "the DOM document": "document.querySelector('a')",
        location: "location.origin",
        navigator: "navigator.onLine",
        localStorage: "localStorage.getItem",
        sessionStorage: "sessionStorage.getItem",
        setTimeout: "setTimeout(f, 1)",
        setInterval: "setInterval(f, 1)",
        "Date.now": "Date.now()",
        "new Date": "new Date()",
        performance: "performance.now()",
        "Math.random": "Math.random()",
        crypto: "crypto.randomUUID()",
      };
      expect(pattern.test(code(sample[label]!)), label).toBe(true);
    }
    expect(imports('import { useState } from "react";')).toEqual([
      { spec: "react", typeOnly: false },
    ]);
    expect(imports('import type { Derived } from "~/protocol/index.ts";')).toEqual([
      { spec: "~/protocol/index.ts", typeOnly: true },
    ]);
  });
});

test("builds a path segment through a module that imports nothing", () => {
  const segment = modules().find(({ path }) => path === "lib/segment.ts");
  expect(segment, "lib/segment.ts is gone").toBeDefined();
  expect(imports(segment!.text)).toEqual([]);
  const body = code(segment!.text);
  expect(
    FORBIDDEN_GLOBALS.filter(([, pattern]) => pattern.test(body)).map(([label]) => label),
  ).toEqual([]);
});
