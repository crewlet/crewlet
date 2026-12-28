/**
 * The OAuth clients a person registered whose last sign-in came back to an
 * earlier engine address (`oauth_redirect_moved`): the engine reads the notice
 * off each grant's recorded redirect, and these are its words and its links.
 */

import { OAUTH_REDIRECT_MOVED } from "~/contract/advisor.ts";
import { GOOGLE_PRODUCTS } from "~/app/routes.ts";
import type { AdvisorNotice, AdvisorRegisteredClient } from "~/protocol/advisor.ts";

/** Where a client is signed in again: the Google page's sign-ins, an MCP server's Connection tab,
 *  or the page of a connection to an installed module. */
export function signInPlace(client: AdvisorRegisteredClient): {
  path: string[];
  query: Record<string, string>;
  label: string;
} {
  const first = client.uses[0];
  if (client.vendor === "mcp") {
    const server = first?.name ?? client.label;
    return {
      path: ["settings", "mcp-tools", "servers", server],
      query: { tab: "connection" },
      label: `Open ${server}`,
    };
  }
  if (client.vendor === "module" && first) {
    return {
      path: ["company", "integrations", first.name],
      query: {},
      label: `Open ${first.title}`,
    };
  }
  const product = GOOGLE_PRODUCTS.find((p) => p === first?.name);
  return {
    path: ["company", "integrations", "google"],
    query: product ? { tab: "settings", product } : { tab: "settings" },
    label: "Open Google sign-in",
  };
}

/** The host an address names, or the address whole where it names none. */
export function hostOf(address: string): string {
  try {
    return new URL(address).host || address;
  } catch {
    return address;
  }
}

/** The redirect notice's client that any of `integrations` signs in as, where it is stale. An MCP
 *  server may have the name of one, and is never one. */
export function staleClientOf(
  notices: readonly AdvisorNotice[] | undefined,
  integrations: readonly string[],
): AdvisorRegisteredClient | undefined {
  const moved = notices?.find((n) => n.class === OAUTH_REDIRECT_MOVED)?.redirect;
  return moved?.clients.find(
    (c) => c.vendor !== "mcp" && c.uses.some((u) => integrations.includes(u.name)),
  );
}
