/**
 * Whether an agent's page has a Mail tab for this reader, and the agent's address.
 *
 * WHO MAY NOT READ AN AGENT'S EMAIL SEES NO SIGN OF IT, so the tab isn't drawn locked: it isn't
 * there. While the settings have email off no agent has an address, and there is no tab either,
 * but for an administrator where emails of the agent are still kept, who can read and erase them.
 */

import { useOrg } from "~/lib/store-hooks.ts";
import { useQuery } from "~/lib/useQuery.ts";
import type { OrgIndex, Seat } from "~/lib/seats.ts";
import type { ViewerState } from "~/lib/viewer.ts";
import { mayReadMail } from "../profile.ts";

export interface SeatMail {
  shown: boolean;
  /** The agent's address, "" while email is off. */
  address: string;
}

export function useSeatMail(
  seat: Seat | null,
  viewer: Pick<ViewerState, "admin" | "handle">,
  index: OrgIndex,
): SeatMail {
  const org = useOrg();
  const agent = seat && seat.kind !== "human" ? seat.handle : "";
  const domain = org?.services?.email ?? "";
  const reads = agent !== "" && mayReadMail(viewer, index, agent);
  // ASKED OF AN ADMINISTRATOR ALONE, and once: while email is off nothing comes in.
  const kept = useQuery(
    "email_messages",
    { agent, limit: 1 },
    { enabled: reads && viewer.admin && !!org && domain === "" },
  );
  const left = viewer.admin && (kept.data?.emails.length ?? 0) > 0;
  return {
    shown: reads && (domain !== "" || left),
    address: domain && agent ? `${agent}@${domain}` : "",
  };
}
