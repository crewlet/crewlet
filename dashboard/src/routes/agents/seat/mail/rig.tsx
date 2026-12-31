/** Maya's page over answers written by hand (`fixtures.ts`), as an administrator or her lead sees it. */

import type { ReactElement } from "react";
import { vi } from "vitest";
import type { EmailRow } from "~/contract/email.ts";
import { SeatScreen } from "~/routes/agents/Seat.tsx";
import { withDerived } from "~/test/org.ts";
import { mountSettings } from "~/test/settingsScreen.tsx";
import { ADMIN_VIEWER } from "~/test/viewer.ts";
import { page, whole } from "./fixtures.ts";

export const DOMAIN = "agents.example.com";

/** A company with one agent, Maya, whom Jane Doe leads and Bo Lee doesn't: "" has email off. */
export function orgWith(email: string) {
  const org = withDerived({
    name: "Example",
    timezone: "UTC",
    services: {
      tracker: "none",
      knowledge: "none",
      chat: "none",
      code: "none",
      ...(email ? { email } : {}),
    },
    roles: [
      { name: "Jane Doe", handle: "jane", kind: "human", manages: ["Maya"] },
      { name: "Bo Lee", handle: "bo", kind: "human" },
      { name: "Maya", handle: "maya" },
    ],
  });
  for (const seat of org.derived.seats ?? []) {
    if (seat.handle === "maya") Object.assign(seat, { manager: "jane", managers: ["jane"] });
    if (seat.handle === "jane") Object.assign(seat, { reports: ["maya"] });
  }
  return org;
}

/** Somebody of the company who is no administrator, in their own seat. */
export const reader = (handle: string) => ({
  ...ADMIN_VIEWER,
  login: `${handle}.example`,
  grants: [],
  handle,
  owner: handle,
});

export const MAIL_AT = "#/company/org/seats/maya?tab=mail";

type Asked = { what: string; params: Record<string, unknown> };
type Rows = EmailRow[] | ((params: Record<string, unknown>) => EmailRow[]);

/** What the emails' three questions are answered, each ask written down. */
export function mailAnswers(rows: Rows, over: Record<string, unknown> = {}) {
  const asked: Asked[] = [];
  const all = (params: Record<string, unknown>) =>
    typeof rows === "function" ? rows(params) : rows;
  const heard =
    (what: string, answer: unknown) =>
    (params: Record<string, unknown> = {}) => {
      asked.push({ what, params });
      return typeof answer === "function" ? (answer as (p: unknown) => unknown)(params) : answer;
    };
  const answers: Record<string, unknown> = {
    email_messages: heard("email_messages", (params: Record<string, unknown>) =>
      page(all(params).filter((r) => !params.thread || r.thread === params.thread)),
    ),
    email_message: heard("email_message", (params: Record<string, unknown>) => {
      const row = all(params).find((r) => r.id === params.id);
      return row ? whole(row) : Promise.reject(new Error("not asked for by this case"));
    }),
    turns: heard("turns", { turns: [], next: null }),
  };
  for (const [what, answer] of Object.entries(over)) answers[what] = heard(what, answer);
  return { answers, asked, of: (what: string) => asked.filter((a) => a.what === what) };
}

/** Maya's page, on her Mail tab unless the address says another. */
export function mountMaya(
  answers: Record<string, unknown>,
  {
    viewer = ADMIN_VIEWER as Record<string, unknown>,
    domain = DOMAIN,
    hash = MAIL_AT,
    children,
  }: {
    viewer?: Record<string, unknown>;
    domain?: string;
    hash?: string;
    children?: ReactElement;
  } = {},
) {
  return mountSettings(children ?? <SeatScreen handle="maya" />, answers, {
    hash,
    viewer,
    org: orgWith(domain),
  });
}

/** The reader's clock at the moment the answers are of. */
export function atNoon(now: number): void {
  vi.useFakeTimers({ now, toFake: ["Date"] });
}
