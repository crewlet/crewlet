// @vitest-environment node

/**
 * An integration's settings form as the assistant sees it: every field the
 * form shows, a credential never, and a choice only among its own values.
 */

import { describe, expect, test } from "vitest";
import { draftSnapshot, parseDraftChange } from "~/app/assistant/draft.ts";
import type { SetupRequirement } from "~/protocol/index.ts";
import { setupPath } from "~/lib/setupPath.ts";
import { setupDraftFields } from "./setupDraft.ts";
import { heldWrite } from "~/test/drafts.ts";

const req = (over: Partial<SetupRequirement>): SetupRequirement =>
  ({
    field: "url",
    label: "Site address",
    kind: "url",
    config_path: "crm.url",
    required: true,
    present: false,
    ...over,
  }) as SetupRequirement;

const values = {
  "crm:url": "https://crm.example.com",
  "crm:api_key": "sk-typed",
  "crm:mode": "cloud",
};

const spec = (apply = (_: Readonly<Record<string, string>>) => {}) => ({
  kind: "client" as const,
  scope: "CRM settings (not saved)",
  value: values,
  fields: setupDraftFields([
    { key: "crm:url", r: req({}) },
    { key: "crm:api_key", r: req({ field: "api_key", label: "API key", kind: "secret" }) },
    {
      key: "crm:mode",
      r: req({
        field: "mode",
        label: "Deployment",
        kind: "choice",
        choices: [
          { value: "cloud", label: "Cloud" },
          { value: "server", label: "Server" },
        ],
      }),
    },
  ]),
  write: heldWrite(apply),
});

describe("the integration settings draft", () => {
  test("names each field by a path in the grammar, and never sends a credential", () => {
    expect(setupPath("robots/Alice:Bot Token")).toBe("robots.alice.bot_token");
    expect(draftSnapshot(spec()).fields).toEqual([
      {
        path: "crm.url",
        label: "Site address",
        kind: "text",
        value: values["crm:url"],
        editable: true,
      },
      { path: "crm.api_key", label: "API key", kind: "text", value: "", redacted: true },
      {
        path: "crm.mode",
        label: "Deployment",
        kind: "text",
        value: "cloud",
        hint: "One of cloud, server",
        editable: true,
      },
    ]);
  });

  test("sets a text or a choice through the form's own values, and refuses a credential or a stray choice", () => {
    expect(parseDraftChange(spec(), { values: { "crm.mode": "server" } })).toMatchObject({
      ok: true,
      value: { next: { ...values, "crm:mode": "server" } },
    });
    expect(parseDraftChange(spec(), { values: { "crm.api_key": "x" } }).ok).toBe(false);
    expect(parseDraftChange(spec(), { values: { "crm.mode": "desktop" } })).toEqual({
      ok: false,
      reason: "Deployment is one of cloud, server.",
    });
  });
});
