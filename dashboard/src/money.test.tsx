/**
 * NOTHING ON A SCREEN IS MONEY BUT A VENDOR'S — rule 19, held from the source
 * and the page.
 *
 * The dashboard measures spend in TOKENS and never in a currency
 * (`docs/reference/dashboard-design.md`, rule 19). The engine records a price
 * where one is reported — a subscription harness quotes what a run cost and
 * nothing else does — and that figure is on the wire. On a screen it is a lie
 * of omission: a currency covering the minority of calls that quote one, beside
 * a token count covering all of them, reads as the company's spend and is a
 * fraction of it. So the client declares no price field, parses none and draws
 * none, and three gates hold that, each over a different artefact:
 *
 *  1. **The source** (below): every shipped module, parsed rather than grepped,
 *     so a comment explaining the rule is free to name what it forbids and a
 *     string that renders is not free to.
 *  2. **The screens** (below): the screens that draw spend, rendered over wire
 *     fixtures that carry a price everywhere the engine could put one, and
 *     read back for any trace of it — the half that sees a price arriving by a
 *     route no pattern anticipated.
 *  3. **The bundle** — `TestTheDashboardRendersNoPrice` in
 *     `internal/api/dashboardjs_test.go`, over every module the engine SERVES,
 *     which is what a browser actually runs.
 */

import { cleanup, render, screen, waitFor } from "@testing-library/react";
import type { ReactElement } from "react";
import { afterEach, beforeEach, describe, expect, test, vi } from "vitest";

import { Router } from "~/app/router.tsx";
import { ClientContext } from "~/lib/store-hooks.ts";
import { LiveSocket, Store } from "~/protocol/index.ts";
import type { Rollup } from "~/protocol/index.ts";
import { TurnScreen } from "~/routes/live/Turn.tsx";
import { SeatScreen } from "~/routes/agents/Seat.tsx";
import { Spend } from "~/routes/spend/Spend.tsx";
import { Home } from "~/routes/home/Home.tsx";
import { WorkItem } from "~/routes/worklet/WorkItem.tsx";
import { type Lang, type Node, childrenOf, isNode, lineOf, modules, parse } from "~/test/source.ts";
import { FrameReadings } from "~/app/Shell.tsx";
import { SessionReading } from "~/lib/frameSession.ts";
import { healthFrame } from "~/test/health.ts";
import { withDerived } from "~/test/org.ts";

// ---------------------------------------------------------------------------
// 1. The source
// ---------------------------------------------------------------------------

/** One way a module could put a price on a screen. */
interface Finding {
  line: number;
  what: string;
}

/**
 * The engine's price fields, however a client would spell them: `cost_usd`,
 * `total_cost_usd` and `estimated_cost_usd` off the wire, `priced_calls`, and
 * the camel-cased copy a parser makes (`costUSD`, `pricedCalls`).
 */
const PRICE_FIELD = /cost_?usd|priced_?calls/i;
/** A currency named by its code, as a word — never inside another. */
const CURRENCY_CODE = /\b(?:USD|EUR|GBP)\b/;
/**
 * The euro and the pound mean nothing but money, and nothing in this product
 * spells either, so they are refused wherever text is. The dollar sign is not:
 * it opens every `${VAR}` reference a company config carries, so it is refused
 * only where it stands in front of a value.
 */
const CURRENCY_SIGN = /[€£]/;
/**
 * Intl's currency formatting — the `style: "currency"` value and the three
 * option keys that only exist to go with it.
 */
const INTL_CURRENCY = new Set(["currency", "currencyDisplay", "currencySign"]);
/**
 * The growth modules, which draw a vendor account's own money (ad spend,
 * earnings, spending caps) through the kit's `Money` and nowhere else: each
 * may name a `currency` as data. Nothing else is admitted there; Intl's
 * currency options, a currency's code or sign and a price field stay refused.
 */
const VENDOR_MONEY = /^(?:contract\/growth\.ts|components\/growth\/|routes\/growth\/)/;
/**
 * The kit's money, which draws and reads an amount in a currency: the growth
 * modules' alone, so a screen elsewhere cannot format one without naming
 * `currency` at all.
 */
const KIT_MONEY = new Set([
  "Money",
  "MoneyField",
  "formatMoney",
  "parseMoney",
  "moneyDecimal",
  "moneyFieldProblem",
  "toMicros",
  "decimalOf",
  "minorUnits",
  "sumByCurrency",
]);
/** Text that ends in a dollar sign, which is what a price is written behind. */
const ENDS_IN_DOLLAR = /\$\s*$/;

/**
 * The text a node is when it is CONSTANT — a string, a template with nothing
 * substituted, a JSX text run — or null when it is a value.
 *
 * A string literal inside a substitution is constant too, which is how the
 * braced reference is written in JSX: `${"{VAR}"}` is a `$` beside the
 * constant `{VAR}`, and it names a variable rather than pricing one.
 */
function constantText(node: Node): string | null {
  switch (node.type) {
    case "Literal":
      return typeof node.value === "string" ? node.value : null;
    case "JSXText":
      return String(node.value);
    case "TemplateLiteral": {
      const quasis = node.quasis as Node[];
      const expressions = node.expressions as Node[];
      if (expressions.length > 0) return null;
      const value = quasis[0]?.value as { cooked?: string | null; raw: string } | undefined;
      return value?.cooked ?? value?.raw ?? "";
    }
    case "JSXExpressionContainer":
    case "ParenthesizedExpression":
      return isNode(node.expression) ? constantText(node.expression) : null;
    default:
      return null;
  }
}

/** A JSX `{/* comment *\/}`: neither text nor a value, so it breaks nothing. */
function transparent(node: Node): boolean {
  return (
    node.type === "JSXEmptyExpression" ||
    (node.type === "JSXExpressionContainer" &&
      isNode(node.expression) &&
      node.expression.type === "JSXEmptyExpression")
  );
}

/**
 * The first VALUE in a run of parts that stands right behind a dollar sign.
 *
 * The parts are what one piece of text is assembled from, in order — a
 * template's quasis and substitutions, an element's children, the operands of
 * a `+` chain. Constant parts join into one run of text; a value ends it, and
 * a run that ends in `$` puts that value on screen as a price.
 */
function valueBehindDollar(parts: (string | Node)[]): Node | null {
  let run = "";
  for (const part of parts) {
    if (typeof part === "string") {
      run += part;
      continue;
    }
    if (transparent(part)) continue;
    const text = constantText(part);
    if (text !== null) {
      run += text;
      continue;
    }
    if (ENDS_IN_DOLLAR.test(run)) return part;
    run = "";
  }
  return null;
}

/** The operands of a `+` chain, flattened left to right. */
function operands(node: Node): Node[] {
  if (node.type === "BinaryExpression" && node.operator === "+") {
    return [...operands(node.left as Node), ...operands(node.right as Node)];
  }
  if (node.type === "ParenthesizedExpression" && isNode(node.expression)) {
    return operands(node.expression);
  }
  return [node];
}

/** Every text a node holds as constant source text, for the word rules. */
function textsOf(node: Node): string[] {
  switch (node.type) {
    case "Literal":
      return typeof node.value === "string" ? [node.value] : [];
    case "JSXText":
      return [String(node.value)];
    case "TemplateElement": {
      const value = node.value as { cooked?: string | null; raw: string };
      return [value.cooked ?? value.raw];
    }
    default:
      return [];
  }
}

/**
 * Every place a module's CODE could put a price on a screen.
 *
 * Parsed, never grepped: the comments are not in the tree, so a note saying
 * why there is no price may name the field it is about, while a string, a
 * JSX text run, an identifier and a property are all read. The same function
 * reads the tree and the certification cases below, so what those cases prove
 * about it is true of the scan that guards the tree.
 */
function pricesIn(source: string, lang: Lang, vendorMoney = false): Finding[] {
  const line = lineOf(source);
  const found: Finding[] = [];
  const report = (node: Node, what: string) => found.push({ line: line(node.start), what });

  const visit = (node: Node, insidePlus: boolean): void => {
    // NAMES: an identifier, a property, a JSX attribute or a type member.
    if (
      (node.type === "Identifier" ||
        node.type === "JSXIdentifier" ||
        node.type === "PrivateIdentifier") &&
      typeof node.name === "string"
    ) {
      if (PRICE_FIELD.test(node.name)) report(node, `names the price field \`${node.name}\``);
      if (INTL_CURRENCY.has(node.name) && !(vendorMoney && node.name === "currency")) {
        report(node, `names Intl's \`${node.name}\` option`);
      }
      if (KIT_MONEY.has(node.name) && !vendorMoney) {
        report(node, `reaches for the kit's money \`${node.name}\``);
      }
    }

    // TEXT: what a string, a template or a JSX run would put on screen.
    for (const text of textsOf(node)) {
      if (PRICE_FIELD.test(text)) report(node, `spells the price field in ${JSON.stringify(text)}`);
      if (CURRENCY_CODE.test(text)) report(node, `names a currency in ${JSON.stringify(text)}`);
      if (CURRENCY_SIGN.test(text))
        report(node, `carries a currency sign: ${JSON.stringify(text)}`);
      if (node.type === "Literal" && INTL_CURRENCY.has(text.trim())) {
        report(node, `asks Intl for ${JSON.stringify(text)}`);
      }
    }

    // A DOLLAR IN FRONT OF A VALUE, in each way text is assembled.
    if (node.type === "TemplateLiteral") {
      const quasis = node.quasis as Node[];
      const expressions = node.expressions as Node[];
      const parts: (string | Node)[] = [];
      quasis.forEach((quasi, i) => {
        parts.push(textsOf(quasi)[0] ?? "");
        const expression = expressions[i];
        if (expression) parts.push(expression);
      });
      const value = valueBehindDollar(parts);
      if (value) report(value, "puts a value behind a dollar sign in a template");
    }
    if (node.type === "JSXElement" || node.type === "JSXFragment") {
      const value = valueBehindDollar(node.children as Node[]);
      if (value) report(value, "puts a value behind a dollar sign in JSX");
    }
    const plus = node.type === "BinaryExpression" && node.operator === "+";
    if (plus && !insidePlus) {
      const value = valueBehindDollar(operands(node));
      if (value) report(value, "puts a value behind a dollar sign by concatenation");
    }

    for (const child of childrenOf(node)) visit(child, plus);
  };

  visit(parse(source, lang), false);
  return found;
}

describe("the source", () => {
  test("no shipped module names, formats or spells a price", () => {
    const shipped = modules();
    // A FLOOR, because a walk that found nothing passes every assertion
    // below it — and a moved `src/` is exactly what would make it find
    // nothing. The tree holds about two hundred modules.
    expect(shipped.length).toBeGreaterThan(150);
    const offenders = shipped.flatMap(({ path, text, lang }) =>
      pricesIn(text, lang, VENDOR_MONEY.test(path)).map((f) => `${path}:${f.line} — ${f.what}`),
    );
    expect(
      offenders,
      "the dashboard draws tokens for what agents spend, and money only through the kit's Money in the " +
        "growth modules (rule 19 in docs/reference/dashboard-design.md): draw the token count instead, " +
        "and declare no price field for a screen to reach for",
    ).toEqual([]);
  });

  // THE SCANNER'S OWN RED HALF: every form it exists to catch, one per case,
  // each of which must come back as exactly the finding it names. A scanner
  // that stopped reading one of these reports a clean tree over a screen that
  // prices something, which is the failure this whole file is against.
  test.each([
    ["a price field on a type", "interface B { cost_usd: number }", "names the price field"],
    ["a harness's own total", "const t = p.total_cost_usd;", "names the price field"],
    ["a parsed copy", "const r = { costUSD: 0 };", "names the price field"],
    ["the priced-call count", "const n = totals.priced_calls;", "names the price field"],
    ["a field read by a string key", 'const c = p["cost_usd"];', "spells the price field"],
    ["Intl's currency style", 'const f = { style: "currency" };', "asks Intl for"],
    ["Intl's currency option", "const f = { currency: code };", "names Intl's `currency` option"],
    ["a currency code", 'const label = "USD";', "names a currency"],
    ["a code in JSX", "const e = <span>{n} EUR</span>;", "names a currency"],
    ["the euro sign", "const e = <span>{n} €</span>;", "carries a currency sign"],
    ["the pound sign", "const s = `£${n}`;", "carries a currency sign"],
    ["a dollar in a template", "const s = `$${n.toFixed(2)}`;", "in a template"],
    ["a spaced dollar in a template", "const s = `US$ ${n}`;", "in a template"],
    ["a dollar in JSX", "const e = <b>${n}</b>;", "in JSX"],
    ["a dollar before a component", "const e = <b>$<Num v={n} /></b>;", "in JSX"],
    ["a dollar concatenated", 'const s = "$" + n;', "by concatenation"],
    ["a dollar deep in a chain", 'const s = a + " at $" + n;', "by concatenation"],
    ["a dollar split across literals", 'const s = `${"$"}${n}`;', "in a template"],
    // A growth module names a vendor's currency as data, and nothing more.
    [
      "Intl's display option in a growth module",
      "const f = { currencyDisplay: d };",
      "names Intl's `currencyDisplay` option",
      true,
    ],
    [
      "Intl's currency style in a growth module",
      'const f = { style: "currency" };',
      "asks Intl for",
      true,
    ],
    [
      "a currency code in a growth module",
      "const e = <span>{n} EUR</span>;",
      "names a currency",
      true,
    ],
    ["a price field in a growth module", "const t = p.cost_usd;", "names the price field", true],
    // The kit's money outside a growth module, even where no `currency` is named.
    ["the kit's formatter", "const s = formatMoney(m, code);", "reaches for the kit's money"],
    [
      "the kit's Money renamed",
      'import { Money as Amount } from "@crewlethq/ui";',
      "reaches for the kit's money `Money`",
    ],
  ])("the scan catches %s", (_name, source, what, vendorMoney = false) => {
    const found = pricesIn(source, "tsx", vendorMoney);
    expect(found.length, `nothing found in ${source}`).toBeGreaterThan(0);
    expect(found.map((f) => f.what).join("\n")).toContain(what);
  });

  // AND ITS GREEN HALF: the dollar sign this product DOES spell, each as it
  // is written in the tree today, and a comment that names what it forbids.
  // A scanner that cried wolf here is one somebody switches off.
  test.each([
    ["a braced reference in JSX", 'const e = <code>${"{VAR}"}</code>;'],
    ["a reference's opening sign", 'const ok = typed.trimStart().startsWith("$");'],
    ["a comparison with the sign", 'if (ch === "$") open();'],
    ["an escaped reference in a template", "const r = `\\${${name}}`;"],
    [
      "a comment naming the field",
      "// the engine sends cost_usd; nothing here reads it\nconst x = 1;",
    ],
    ["a doc comment naming the style", '/** never `style: "currency"` */\nconst x = 1;'],
    ["a sum that is not text", "const n = a + b;"],
    ["prose about currencies", 'const s = "a currency shown beside tokens misleads";'],
    [
      "a growth module's currency field",
      "const caps = { account: id, currency: row.currency };",
      true,
    ],
    [
      "a growth module's Money",
      "const e = <Money micros={m} currency={account.currency} />;",
      true,
    ],
  ])("the scan leaves %s alone", (_name, source, vendorMoney = false) => {
    expect(pricesIn(source, "tsx", vendorMoney)).toEqual([]);
  });

  test("only the growth modules may name a currency, each by its path", () => {
    for (const path of [
      "contract/growth.ts",
      "components/growth/caps.ts",
      "components/growth/SpendCaps.tsx",
      "routes/growth/Growth.tsx",
    ]) {
      expect(VENDOR_MONEY.test(path), path).toBe(true);
    }
    for (const path of [
      "routes/spend/Spend.tsx",
      "lib/growthCaps.ts",
      "components/GrowthBadge.tsx",
      "contract/growthx.ts",
    ]) {
      expect(VENDOR_MONEY.test(path), path).toBe(false);
    }
  });
});

// ---------------------------------------------------------------------------
// 2. The screens
// ---------------------------------------------------------------------------

/**
 * The price every fixture carries, and the token count beside it.
 *
 * 12.34 because it is formatted into nothing else a screen draws — no count,
 * duration or percentage here produces it — so finding it at all is finding
 * the price. The token count is under 10,000 so every screen writes it in
 * full (`fmtCount` abbreviates above that), which lets each case prove its
 * fixture was READ before it proves the price was not drawn.
 */
const PRICE = 12.34;
const TOKENS = 4_321;
const DRAWN = "4,321";

/**
 * Every name a price travels under, all on one object: the engine's own
 * `cost_usd` and `priced_calls`, and the harnesses' `total_cost_usd` and
 * `estimated_cost_usd` that it is read from — so a screen that learned to
 * reach for any of them, wherever a fixture carries it, is caught.
 */
const PRICED = {
  cost_usd: PRICE,
  total_cost_usd: PRICE,
  estimated_cost_usd: PRICE,
  priced_calls: 3,
};

/** A spend bucket as the engine sends it: tokens, and a price beside them. */
function bucket(total = TOKENS) {
  return {
    input_tokens: total - 321,
    output_tokens: 321,
    total_tokens: total,
    calls: 9,
    ...PRICED,
  };
}

/** A spend rollup with a price on every bucket in it, nested ones included. */
function rollup(): Rollup {
  const phase = { ...bucket(), phase: "execute" };
  return {
    since: "2026-09-12T10:00:00Z",
    until: "2026-09-13T10:00:00Z",
    totals: bucket(),
    by_phase: [phase],
    by_model: [{ ...bucket(), model: "claude-sonnet-5" }],
    by_provider: [
      {
        ...bucket(),
        provider_key: "anthropic",
        models: ["claude-sonnet-5"],
        seats: ["ceo"],
        seats_total: 1,
      },
    ],
    by_worker: [{ ...bucket(), worker: "researcher" }],
    by_agent: [
      { ...bucket(), role: "CEO", handle: "ceo", agent_id: "a-1", by_phase: { execute: bucket() } },
    ],
    by_turn: [
      {
        ...bucket(),
        turn_id: "t-1",
        work_key: "w-1",
        role: "CEO",
        handle: "ceo",
        agent_id: "a-1",
        started_at: "2026-09-13T09:00:00Z",
        ended_at: "2026-09-13T09:05:00Z",
        by_phase: { execute: bucket() },
      },
    ],
    aggregated_through: "2026-09-13T10:00:00Z",
    // A wire answer, which is what the engine sends; the client's own type
    // declares none of the price, and that is the point.
  } as unknown as Rollup;
}

/** The time axis over the same spend, priced the same way. */
function series() {
  return {
    group: "phase",
    bucket: "day",
    since: "2026-09-13T00:00:00Z",
    until: "2026-09-14T00:00:00Z",
    from: "2026-09-13",
    to: "2026-09-13",
    days: 1,
    horizon: { days: 181, floor: "2026-03-16" },
    series: [
      {
        ...bucket(),
        at: "2026-09-13T00:00:00Z",
        window: "2026-09-13",
        days: 1,
        groups: { execute: bucket() },
        other: bucket(0),
      },
    ],
    by_group: [{ ...bucket(), group: "execute", other: false, folded: 0 }],
    totals: bucket(),
    grouped: bucket(),
  };
}

/** A finished phase as the engine publishes it, price and all. */
function pricedPhase(at: string) {
  return {
    id: `phase-${at}`,
    type: "agent_phase_completed",
    source: "engine",
    actor: "CEO",
    summary: "",
    category: "lifecycle",
    trace_id: "",
    span_id: "",
    parent_span_id: "",
    topic: "",
    timestamp: at,
    payload: {
      turn_id: "t-1",
      phase: "execute",
      iteration: 1,
      role: "CEO",
      model: "claude-sonnet-5",
      harness: "claude-code",
      sandbox_id: "sbx-1",
      input_tokens: TOKENS - 321,
      output_tokens: 321,
      total_tokens: TOKENS,
      rounds_used: 2,
      duration_ms: 90_000,
      ...PRICED,
    },
  };
}

class InertWebSocket {
  static CONNECTING = 0;
  static OPEN = 1;
  static CLOSED = 3;
  readyState = InertWebSocket.CONNECTING;
  send(): void {}
  close(): void {}
}

beforeEach(() => {
  Object.defineProperty(globalThis, "WebSocket", { writable: true, value: InertWebSocket });
});

afterEach(() => {
  cleanup();
  location.hash = "";
  vi.unstubAllGlobals();
});

/**
 * What the frame itself asks, answered as the engine answers an admin with
 * nothing waiting — unless a case names its own: who is reading, and the
 * inbox and queue counts a reader holding Worklet is asked for.
 */
const FRAME_ANSWERS: Record<string, unknown> = {
  viewer: {
    login: "founder",
    grants: ["admin", "worklet", "doclet"],
    handle: "ceo",
    owner: "ceo",
    name: "Chief",
    kind: "human",
    acts: [],
  },
  inbox: { notices: [] },
  work_items: { items: [] },
};

/**
 * Mount one screen at one address, over a store holding the priced rollup and
 * a socket answering every question from `answers`.
 *
 * The real store and the real query path, rather than a mocked hook: a price
 * that reached a screen would travel exactly this way, and a harness that
 * handed the component its props would skip the parser that decides what a
 * record carries.
 */
function mount(hash: string, view: ReactElement, answers: Record<string, unknown> = {}) {
  location.hash = hash;
  const store = new Store();
  store.applyHealth(healthFrame());
  store.applyOrg(withDerived({ roles: [{ name: "CEO", handle: "ceo" }] }));
  store.applyTokens(rollup());
  const socket = new LiveSocket(store);
  // AN ADMIN READS EVERY SCREEN WHOLE — a seat's turns included — so no
  // price can hide behind a lock this suite never opened.
  (socket as unknown as { query: (what: string) => Promise<unknown> }).query = (what: string) =>
    Promise.resolve(answers[what] ?? FRAME_ANSWERS[what] ?? {});
  return render(
    <ClientContext.Provider value={{ store, socket }}>
      <SessionReading>
        <FrameReadings>
          <Router>{view}</Router>
        </FrameReadings>
      </SessionReading>
    </ClientContext.Provider>,
  );
}

/**
 * Every trace of a price in the document: its text AND its attributes, since
 * a `title` or an `aria-label` is read as surely as a cell.
 */
function pricesOnScreen(): string[] {
  // A GLYPH'S GEOMETRY IS NOT TEXT: an icon's path data is a run of decimals
  // (`M2.062 12.348 …`, the eye a Watch button draws), and a scan over it
  // finds the fixture's 12.34 inside a drawing no reader reads. Every text
  // node and every attribute a reader or a screen reader does read is kept.
  const html = document.body.innerHTML.replace(/<svg\b[\s\S]*?<\/svg>/g, "");
  const found: string[] = [];
  for (const [what, pattern] of [
    ["the fixture's price", /12[.,]34/],
    ["a sign before a figure", /[$€£]\s?\d/],
    ["a figure before a sign", /\d\s?[€£]/],
    ["a currency code", /\b(?:USD|EUR|GBP)\b/],
  ] as const) {
    const match = pattern.exec(html);
    if (match) {
      found.push(`${what}: …${html.slice(Math.max(0, match.index - 60), match.index + 40)}…`);
    }
  }
  return found;
}

/** A seat's memory with nothing in it, for a screen that draws the seat's Memory. */
const NO_MEMORY = {
  id: "ceo",
  diary: [],
  diary_total: 0,
  episodes: [],
  episodes_total: 0,
  latest_reflection: null,
  onboarded_at: "",
  held_by: "node-1",
};

/** A seat's harness memory with nothing kept, which the memory tab draws beside Memory. */
const NO_HARNESS_MEMORY = { handle: "ceo", harnesses: [], read_level: "stale" };

/** A seat's executor sessions with none kept, which Memory lists under it. */
const NO_SESSIONS = {
  handle: "ceo",
  sessions: [],
  read_level: "stale",
  position: { stream: "CREWLET_EXECUTOR_LOG", generation: 1, seq: 1 },
  complete: true,
};

describe("the screens", () => {
  // Each case waits for the fixture's TOKEN count first: a screen that never
  // read the answer draws no price either, and that pass would prove nothing.
  test.each([
    ["the landing screen", "#/home", <Home />, { token_series: series() }],
    ["spend", "#/settings/spend", <Spend />, { token_series: series(), tokens: rollup() }],
    [
      "the task page",
      "#/worklet/ENG-42",
      <WorkItem id="ENG-42" />,
      {
        work_item: {
          task: {
            id: "t-1",
            key: "ENG-42",
            project: "ENG",
            title: "Fix the login race",
            status: "in_progress",
            version: 1,
            spend: { turns: 2, tokens: TOKENS, wall_ms: 90_000, ...PRICED },
            ...PRICED,
          },
          complete: true,
        },
        work_project: { key: "ENG", name: "Engineering", complete: true },
      },
    ],
    [
      // WHERE ITS TOKENS GO: the week's rollup, by phase and by model. Turns
      // is a section of Activity, which draws Memory under it.
      "the profile's turns",
      "#/company/org/seats/ceo?tab=turns",
      <SeatScreen handle="ceo" />,
      {
        tokens: rollup(),
        turns: { turns: [], next: null },
        agent_memory: NO_MEMORY,
        seat_harness_memory: NO_HARNESS_MEMORY,
        executor_sessions: NO_SESSIONS,
      },
    ],
    [
      // THE WEEK'S TILE, from the usage domain's own row.
      "the profile",
      "#/company/org/seats/ceo",
      <SeatScreen handle="ceo" />,
      {
        seat_activity: {
          since: "2026-09-07",
          until: "2026-09-13",
          days: 7,
          seats: [
            {
              handle: "ceo",
              in_chart: true,
              turns: 3,
              failed: 0,
              reviewed: 0,
              first_pass: 0,
              sent_back: 0,
              tokens: TOKENS,
              per_day: [],
              ...PRICED,
            },
          ],
          quantile_resolution: 0.06,
        },
        agent_memory: NO_MEMORY,
      },
    ],
    [
      // THE TRANSCRIPT TAB, where the phase's own record — the one carrying
      // every name a price travels under — is drawn as its card.
      "the trace",
      "#/live/turns/t-1?tab=transcript",
      <TurnScreen turnId="t-1" />,
      {
        turn: {
          turn_id: "t-1",
          truncated: false,
          nodes: [],
          events: [
            pricedPhase("2026-09-13T10:01:30Z"),
            // THE TURN'S OWN RECORD CARRIES NO PRICE, because the engine
            // puts none there: this screen shows it verbatim, and a verbatim
            // record is one of the two places rule 19 does not reach (see
            // its text; the other is an artifact sheet's own cells).
            {
              ...pricedPhase("2026-09-13T10:02:00Z"),
              id: "done",
              type: "turn_completed",
              payload: { turn_id: "t-1", outcome: "delivered" },
            },
          ],
        },
      },
    ],
  ] as const)("%s draws the tokens and no price", async (_name, hash, view, answers) => {
    mount(hash, view, answers);
    await waitFor(() => expect(screen.getAllByText(new RegExp(DRAWN)).length).toBeGreaterThan(0));
    expect(pricesOnScreen()).toEqual([]);
  });
});
