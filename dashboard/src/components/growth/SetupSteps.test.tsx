/** A person sees exactly what to add at the vendor, and where the engine stands on it. */

import { cleanup, render, screen } from "@testing-library/react";
import { afterEach, expect, test } from "vitest";
import { AddIdentity } from "./SetupSteps.tsx";

afterEach(cleanup);

test("an identity step shows the email to copy, the role, where, and whether it is added", () => {
  render(
    <AddIdentity
      product="Google Play"
      why={[{ text: "reads reports and nothing else" }]}
      step={{
        email: "crewlet-gr-nimbus-ab12@identity.example.iam.gserviceaccount.com",
        role: { id: "predefinedRoles/viewer", name: "Viewer" },
        where: [
          { ui: ["Admin", "Property access management"], url: "https://analytics.google.com/" },
        ],
        level: "company",
        state: "missing",
      }}
    />,
  );
  expect(
    screen.getByText("crewlet-gr-nimbus-ab12@identity.example.iam.gserviceaccount.com"),
  ).toBeTruthy();
  expect(screen.getByText("Viewer").closest(".crewlet-vendor-ui")).toBeTruthy();
  expect(
    screen
      .getByRole("link", { name: /Admin then Property access management/ })
      .getAttribute("href"),
  ).toBe("https://analytics.google.com/");
  expect(screen.getByText("Not added yet")).toBeTruthy();
  expect(screen.getByText(/company's read identity/)).toBeTruthy();
});

test("a seat's identity is named by the seat, and is marked added once the engine sees it", () => {
  render(
    <AddIdentity
      product="Meta Ads"
      step={{
        email: "crewlet-growth-ab12cd@identity.example.iam.gserviceaccount.com",
        role: { id: "STANDARD", name: "Standard" },
        where: [{ ui: ["Admin", "Access and security"] }],
        level: "seat",
        seat: "Growth Lead",
        state: "present",
      }}
    />,
  );
  expect(screen.getByText("Added")).toBeTruthy();
  expect(screen.getByText("Growth Lead's own identity at Meta Ads.")).toBeTruthy();
  expect(screen.queryByRole("link")).toBeNull();
});

test("an identity the engine has not looked for yet says so", () => {
  render(
    <AddIdentity
      product="Google Play"
      step={{
        email: "a@b.example",
        role: { id: "viewer", name: "Viewer" },
        where: [{ ui: ["Admin"] }],
        level: "company",
        state: "unknown",
      }}
    />,
  );
  expect(screen.getByText("Not checked yet")).toBeTruthy();
});
