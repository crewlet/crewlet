/**
 * An integration page's address: its tab (`tab=`, an object tab the reader
 * calls, so pushed), its settings form (`edit=`, held by the Settings tab
 * and replaced as Principles' `edit=` is), and on Agents one agent's row
 * (`seat=`) with one of its sheets (`do=`) or its own form, so Back, a reload, Copy link and
 * Ask Crewlet's links land on the exact tab, form, row or sheet.
 */

import { href } from "~/app/router.tsx";
import { SEAT_LINK_ACTIONS } from "~/contract/access.ts";
import { MAX_LOGIN, SEAT_HANDLE } from "~/contract/identity.ts";
import {
  GOOGLE_PRODUCTS,
  GOOGLE_TABS,
  INTEGRATION_TABS,
  type GoogleProduct,
  type GoogleTab,
  type IntegrationTab,
} from "~/app/routes.ts";
import type { Intent } from "./model.ts";

/** The forms the Settings tab opens in place: its settings, or Replace key. */
export const INTEGRATION_FORMS = ["settings", "key"] as const;
export type IntegrationForm = (typeof INTEGRATION_FORMS)[number];

/**
 * The tab a `tab=` value names, or null for none this page has. Products is a tab only of
 * a module that has some.
 */
export function tabOf(value: string | null, products = false): IntegrationTab | null {
  return INTEGRATION_TABS.find((t) => t === value && (products || t !== "products")) ?? null;
}

/**
 * What a connection that nobody has made yet is to, as its address and the engine's routes
 * say it: a module, or one of a module's products and the connection that it rests on.
 */
export type ConnectionTo = { module: string } | { base: string; product: string };

/** What an address says the connection to make is to, or null. */
export function connectionTo(query: URLSearchParams): ConnectionTo | null {
  const [module, base, product] = ["module", "base", "product"].map((key) => query.get(key));
  if (base && product) return { base, product };
  return module ? { module } : null;
}

/** The form an `edit=` value names, or null for none. */
export function formOf(value: string | null): IntegrationForm | null {
  return INTEGRATION_FORMS.find((f) => f === value) ?? null;
}

/** The page of `kind` on a tab, or with a form open; neither is its default. */
export function integrationAddress(
  kind: string,
  at: { tab?: IntegrationTab; edit?: IntegrationForm } = {},
): string {
  const query: Record<string, string> | undefined = at.edit
    ? { edit: at.edit }
    : at.tab
      ? { tab: at.tab }
      : undefined;
  return href(["company", "integrations", kind], query);
}

/** A row action an Agents tab opens from its address (`do=`). */
export type SeatLinkAction = (typeof SEAT_LINK_ACTIONS)[number];

/** Where an address lands on the Agents tab: one agent's row, and one of its sheets. */
export interface AgentArrival {
  seat: string;
  action: SeatLinkAction | null;
}

const HANDLE = new RegExp(SEAT_HANDLE);

/**
 * The agent a `seat=` value and the sheet a `do=` value name, or null for a
 * handle outside the engine's one seat grammar; an action no link may open is none.
 */
export function agentArrivalOf(seat: string | null, action: string | null): AgentArrival | null {
  if (seat === null || seat.length > MAX_LOGIN || !HANDLE.test(seat)) return null;
  return { seat, action: SEAT_LINK_ACTIONS.find((a) => a === action) ?? null };
}

/** One agent's row on the Agents tab of `kind`, with one of its sheets open. */
export function agentAddress(kind: string, seat: string, action?: SeatLinkAction): string {
  return href(["company", "integrations", kind], {
    tab: "agents",
    seat,
    ...(action ? { do: action } : {}),
  });
}

/** The form of what a module asks of one agent (`edit=agent`), in the Agents tab's place. */
const AGENT_FORM = "agent";

/** The address of that form. */
export function agentFormAddress(kind: string, seat: string): string {
  return href(["company", "integrations", kind], { tab: "agents", seat, edit: AGENT_FORM });
}

/** Whether an `edit=` value names it. */
export function isAgentForm(value: string | null): boolean {
  return value === AGENT_FORM;
}

/** Where an issue's fix is made: Replace key, the settings form, or the Agents tab. */
export function fixAddress(kind: string, intent: Intent): string {
  if (intent === "agents") return integrationAddress(kind, { tab: "agents" });
  return integrationAddress(kind, { edit: intent === "rotate" ? "key" : "settings" });
}

/** The Google page's key: where every Google product's shared setup is made. */
export const GOOGLE = "google";

/** The forms the Google page's Settings tab opens in place: the connection, or the sign-in client. */
export const GOOGLE_FORMS = ["settings", "client"] as const;
export type GoogleForm = (typeof GOOGLE_FORMS)[number];

/** The Google tab a `tab=` value names, or null. */
export function googleTabOf(value: string | null): GoogleTab | null {
  return GOOGLE_TABS.find((t) => t === value) ?? null;
}

/** The Google form an `edit=` value names, or null. */
export function googleFormOf(value: string | null): GoogleForm | null {
  return GOOGLE_FORMS.find((f) => f === value) ?? null;
}

/** The Google product a `product=` value names, or null. */
export function googleProductOf(value: string | null): GoogleProduct | null {
  return GOOGLE_PRODUCTS.find((p) => p === value) ?? null;
}

/** Whether `kind` is one of the products the Google page holds. */
export function isGoogleProduct(kind: string): kind is GoogleProduct {
  return (GOOGLE_PRODUCTS as readonly string[]).includes(kind);
}

/** The Google page's query: a form holds its tab, and a product rides along. */
export function googleQuery(
  at: { tab?: GoogleTab; edit?: GoogleForm; product?: GoogleProduct | null } = {},
): Record<string, string> {
  const query: Record<string, string> = at.edit ? { edit: at.edit } : at.tab ? { tab: at.tab } : {};
  if (at.product) query.product = at.product;
  return query;
}

/** The Google page on a tab, with a form open, or with one product's row opened. */
export function googleAddress(
  at: { tab?: GoogleTab; edit?: GoogleForm; product?: GoogleProduct | null } = {},
): string {
  const query = googleQuery(at);
  return href(
    ["company", "integrations", GOOGLE],
    Object.keys(query).length > 0 ? query : undefined,
  );
}
