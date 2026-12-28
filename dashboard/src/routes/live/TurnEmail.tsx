/**
 * The way from a turn to the email that started it: the conversation on its agent's Mail tab, for
 * whoever is shown that agent's email. A turn's own trail says that an email came and not what it
 * says to anybody else, so nobody else is offered the way.
 */

import { useMemo } from "react";
import { href } from "~/app/router.tsx";
import type { PhaseRecord } from "~/lib/phases.ts";
import { indexOrg } from "~/lib/seats.ts";
import { useOrg } from "~/lib/store-hooks.ts";
import { useViewer } from "~/lib/viewer.ts";
import { mayReadMail } from "~/routes/agents/seat/profile.ts";
import { threadOfKey } from "~/routes/agents/seat/mail/words.ts";

export function TurnEmail({
  agent,
  trigger,
  conversation,
}: {
  /** The handle of the seat whose turn it is. */
  agent: string;
  trigger: PhaseRecord["trigger"] | null;
  /** The key of the conversation the turn is part of. */
  conversation: string;
}) {
  const viewer = useViewer();
  const org = useOrg();
  const index = useMemo(() => indexOrg(org), [org]);
  const thread = trigger?.origin?.kind === "email" ? threadOfKey(conversation) : "";
  // WHILE EMAIL IS OFF the tab is an administrator's alone (`useSeatMail`).
  const there = viewer.admin || !!org?.services?.email;
  if (!thread || !agent || !there || !mayReadMail(viewer, index, agent)) return null;
  return (
    <a
      className="t-link"
      href={href(["company", "org", "seats", agent], { tab: "mail", email: thread })}
    >
      the email →
    </a>
  );
}
