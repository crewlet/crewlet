/** What the email page's forms ask for, write, and make of a refusal. */

import { describe, expect, test } from "vitest";
import { REDACTED } from "~/lib/format.ts";
import type { CompanyDocument } from "~/protocol/types.ts";
import { EMAIL_SETTINGS, companyWith } from "./fixtures.ts";
import {
  BUDGET_WAYS,
  draftErrors,
  draftFrom,
  emailOf,
  formPlan,
  lackingIn,
  limitWords,
  placeProblems,
  relayWords,
  switchPlan,
  withDomain,
  type EmailDraft,
  type EmailForm,
} from "./settings.ts";

/** What a save of `form` writes over `email`, with `change` typed into it. */
function written(form: EmailForm, email: Record<string, unknown>, change: EmailDraft) {
  const was = draftFrom(email, form);
  return formPlan(form, was, { ...was, ...change })(companyWith(email));
}

describe("the mail server's name", () => {
  test("stands behind the domain until somebody writes another", () => {
    const typed = withDomain({}, "agents.example.com");
    expect(typed.server_name).toBe("mx.agents.example.com");
    expect(withDomain(typed, "mail.example.com").server_name).toBe("mx.mail.example.com");
    expect(withDomain(typed, "").server_name).toBe("");
    const own = { ...typed, server_name: "post.example.com" };
    expect(withDomain(own, "mail.example.com").server_name).toBe("post.example.com");
  });
});

describe("a save", () => {
  test("writes only what changed, and takes out what was emptied", () => {
    expect(written("setup", EMAIL_SETTINGS, { contact: " help@example.com ", footer: "" })).toEqual(
      {
        patch: { email: { contact: "help@example.com", footer: null } },
        summary: "Set up agents' email",
      },
    );
    expect(written("setup", EMAIL_SETTINGS, {})).toBeNull();
  });

  test("makes the block where there is none", () => {
    const change = formPlan("checks", draftFrom({}, "checks"), {
      "checks.model": "big",
      "checks.second_model": "fleet:other",
    })(companyWith());
    expect(change).toMatchObject({
      patch: { email: { checks: { model: "big", second_model: "fleet:other" } } },
    });
  });

  test("never writes over what somebody else changed since the form was filled", () => {
    const was = draftFrom(EMAIL_SETTINGS, "address");
    const plan = formPlan("address", was, { ...was, contact: "help@example.com" });
    expect(plan(companyWith({ ...EMAIL_SETTINGS, postmaster: "sam" }))).toBe("conflict");
    // ANOTHER PART OF THE BLOCK is none of this form's.
    expect(plan(companyWith({ ...EMAIL_SETTINGS, budget: { sent: { day: 5 } } }))).not.toBe(
      "conflict",
    );
  });

  test("writes a budget's figures as numbers, and an emptied one as no limit", () => {
    const email = { ...EMAIL_SETTINGS, budget: { sent: { day: 50, month: 900 } } };
    expect(
      written("budgets", email, { "budget.sent.day": "", "budget.sent.month": "2,000" }),
    ).toMatchObject({ patch: { email: { budget: { sent: { day: null, month: 2000 } } } } });
  });

  test("keeps the relay's password, and takes a relay that names nothing out whole", () => {
    const relay = { host: "smtp.example.net", username: "acme", password: REDACTED };
    const email = { ...EMAIL_SETTINGS, relay };
    expect(written("relay", email, { "relay.port": "465" })).toMatchObject({
      patch: { email: { relay: { port: 465 } } },
    });
    const none = { "relay.host": "", "relay.username": "" };
    expect(draftErrors("relay", { ...draftFrom(email, "relay"), ...none })).toEqual({});
    expect(written("relay", email, none)).toMatchObject({ patch: { email: { relay: null } } });
  });

  test("turns email on and off, and nothing else", () => {
    expect(switchPlan(true)(companyWith(EMAIL_SETTINGS))).toMatchObject({
      patch: { email: { enabled: true } },
    });
    expect(switchPlan(true)(companyWith({ enabled: true }))).toBeNull();
    expect(switchPlan(false)(companyWith({ enabled: true }))).toMatchObject({
      patch: { email: { enabled: false } },
    });
    expect(switchPlan(false)(companyWith())).toBeNull();
  });
});

describe("what a form asks for before it asks the engine", () => {
  test("is all that email needs, when it is set up", () => {
    expect(Object.keys(draftErrors("setup", {}))).toEqual([
      "domain",
      "server_name",
      "contact",
      "postmaster",
      "checks.model",
      "checks.second_model",
    ]);
    expect(draftErrors("setup", draftFrom(EMAIL_SETTINGS, "setup"))).toEqual({});
    expect(lackingIn(EMAIL_SETTINGS)).toEqual([]);
    expect(lackingIn({ ...EMAIL_SETTINGS, contact: "", checks: { model: "big" } })).toEqual([
      "the contact",
      "the model that has to agree",
    ]);
  });

  test("is a whole relay or none, and whole numbers", () => {
    expect(draftErrors("relay", {})).toEqual({});
    expect(Object.keys(draftErrors("relay", { "relay.port": "465" }))).toEqual([
      "relay.host",
      "relay.username",
      "relay.password",
    ]);
    for (const text of ["0", "-1", "1.5", "many"])
      expect(draftErrors("budgets", { "budget.sent.day": text })).toHaveProperty([
        "budget.sent.day",
      ]);
    expect(draftErrors("budgets", { "budget.sent.day": "1 000" })).toEqual({});
  });
});

describe("a refusal", () => {
  const problem = (path: string, kind: string, message: string) => ({
    path,
    segments: path ? path.split(".") : null,
    kind,
    message,
  });

  test("stands at its field, without the path and the kind of the mistake", () => {
    const { fields, rest } = placeProblems(
      [
        problem(
          "email.checks.model",
          "unknown_value",
          'email.checks.model: value not in the allowed set: "big" is no model of this company',
        ),
        problem(
          "providers.sandbox.default_run_in",
          "conflict",
          "providers.sandbox.default_run_in: conflicting settings: email can't be on while agents run `direct` by default: an agent reads what strangers write",
        ),
        problem("", "invalid", "the document doesn't parse: line 3"),
      ],
      "checks",
    );
    expect(fields).toEqual({ "checks.model": '"big" is no model of this company' });
    expect(rest).toEqual([
      {
        at: ["providers", "sandbox", "default_run_in"],
        words:
          "Email can't be on while agents run `direct` by default: an agent reads what strangers write",
      },
      { at: [], words: "The document doesn't parse: line 3" },
    ]);
  });

  test("of a field that this form lacks belongs to none of it", () => {
    const at = problem(
      "email.relay.host",
      "missing",
      "email.relay.host: required value missing: x",
    );
    expect(placeProblems([at], "address").rest).toEqual([
      { at: ["email", "relay", "host"], words: "X" },
    ]);
    expect(placeProblems([at], "relay").fields).toEqual({ "relay.host": "X" });
  });
});

describe("what holds", () => {
  const [received, sent, agentReceived, agentSent] = BUDGET_WAYS;
  test("is the engine's default until a figure is written, which replaces it whole", () => {
    expect(limitWords({}, received)).toBe("200 a day");
    expect(limitWords({}, sent)).toBe("1,000 a day");
    expect(limitWords({}, agentReceived)).toBe("No limit");
    expect(limitWords({}, agentSent)).toBe("100 a day");
    expect(limitWords({ budget: { sent: { month: 2000 } } }, sent)).toBe("2,000 a month");
  });

  test("the relay is named with its port, the usual one where none is written", () => {
    expect(relayWords({ relay: { host: "smtp.example.net" } })).toBe("smtp.example.net, port 587");
    expect(relayWords({})).toBe("");
    expect(emailOf(null as unknown as CompanyDocument)).toEqual({});
  });
});
