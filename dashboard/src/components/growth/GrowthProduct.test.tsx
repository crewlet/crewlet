/** A growth product's page has its caps for everybody, and what its agents changed for an administrator. */

import { cleanup, render, screen } from "@testing-library/react";
import { afterEach, expect, test, vi } from "vitest";
import { GrowthProductSection } from "./GrowthProduct.tsx";
import type { CapWords } from "./words.ts";

const viewer = vi.hoisted(() => ({ admin: false }));
vi.mock("~/lib/viewer.ts", async (original) => ({
  ...(await original<typeof import("~/lib/viewer.ts")>()),
  useViewer: () => viewer,
}));
vi.mock("./RecentChanges.tsx", () => ({
  RecentChanges: ({ product }: { product: string }) => <p>changes of {product}</p>,
}));

vi.mock("./SpendCaps.tsx", () => ({
  SpendCapsSection: ({ kind, words }: { kind: string; words: CapWords }) => (
    <p>
      Spending caps of {words.product} under {kind}
    </p>
  ),
}));

afterEach(cleanup);

// A PRODUCT'S CAPS NAME IT as people know it. Mutation: name it by its key, and
// this is red.
test("a product's caps are said of it by its name", () => {
  render(<GrowthProductSection kind="meta_ads" product="Meta Ads" />);
  expect(screen.getByText("Spending caps of Meta Ads under meta_ads")).toBeTruthy();
});

test("an administrator reads the product's recent agent changes there; nobody else is shown them", () => {
  viewer.admin = false;
  const { unmount } = render(<GrowthProductSection kind="meta_ads" product="Meta Ads" />);
  expect(screen.queryByRole("region", { name: "Recent agent changes" })).toBeNull();
  unmount();
  viewer.admin = true;
  render(<GrowthProductSection kind="meta_ads" product="Meta Ads" />);
  const changes = screen.getByRole("region", { name: "Recent agent changes" });
  expect(changes.textContent).toContain("changes of meta_ads");
});
