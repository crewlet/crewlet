/**
 * Saying where the company's files are to be kept, on File storage: one form for the settings that say
 * it together, looked at before anything moves, with nothing lost on the way back from that.
 */

import { cleanup, fireEvent, screen, within } from "@testing-library/react";
import { afterEach, expect, test, vi } from "vitest";
import type { FleetSettings } from "~/contract/nodeSettings.ts";
import { SessionReading } from "~/lib/frameSession.ts";
import { afterMicrotasks } from "~/test/settle.ts";
import { mountSettings, type EngineCall } from "~/test/settingsScreen.tsx";
import { toastText } from "~/testing.tsx";
import { FileStoragePage } from "./FileStorage.tsx";
import { allNodes, changed, filesIn, fleetEngine } from "./fleetSettingsFixtures.ts";
import { fleetOf, told, type Reply } from "./nodeSettingsFixtures.ts";

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  location.hash = "";
});

const NAME = { name: "Where files are kept" };
const form = () => screen.getByRole("dialog", NAME);
const review = () => screen.getByRole("dialog", { name: "Change this for all nodes?" });
const field = (label: string) => within(form()).getByLabelText<HTMLInputElement>(label);
const asked = (calls: EngineCall[]) =>
  calls.filter((call) => call.method === "PATCH").map((call) => told(call));

async function press(within_: HTMLElement, name: string) {
  fireEvent.click(within(within_).getByRole("button", { name }));
  await afterMicrotasks();
}

const type = (label: string, value: string) =>
  fireEvent.change(field(label), { target: { value } });

/** Opens the form on the page over what the fleet is told, and answers what it asks by `replies`. */
async function open(says: FleetSettings, ...replies: Reply[]) {
  const calls = fleetEngine(() => says, ...replies);
  const page = (
    <SessionReading>
      <FileStoragePage />
    </SessionReading>
  );
  mountSettings(page, { fleet: fleetOf() }, { hash: "#/settings/storage" });
  await afterMicrotasks();
  await press(screen.getByRole("table", NAME), "Change Store");
  return calls;
}

/** Says a bucket, as far as one has to be said. */
function sayBucket() {
  fireEvent.click(within(form()).getByRole("radio", { name: "In an S3 bucket" }));
  type("Bucket", "acme-files");
  type("Region", "eu-west-1");
}

/** Opens what only some buckets need said. */
const sayMore = () => press(form(), "Other S3 stores and shared buckets");

/** What a change to that bucket sends. */
const sent = (s3: Record<string, unknown> = {}) => ({
  settings: {
    store: {
      objects: {
        backend: "s3",
        s3: {
          bucket: "acme-files",
          region: "eu-west-1",
          endpoint: null,
          prefix: null,
          path_style: null,
          access_key_id: null,
          secret_access_key: null,
          ...s3,
        },
      },
    },
  },
});

const BECOMES = "The company's files (3,400 files, 12 GiB) are copied into the bucket acme-files.";

// Mutations: make it without a check; leave out what the engine says becomes of the files; stay open
// once it is made.
test("a bucket is said in one form, and what becomes of the files before any is moved", async () => {
  const moves = [{ path: "store.objects.backend", class: "fleet", person: true, after: "s3" }];
  const answer = changed({ files: BECOMES, moves });
  const calls = await open(allNodes(), [200, answer], [202, answer]);
  expect(within(form()).queryByLabelText("Bucket")).toBeNull();
  sayBucket();
  type("Access key id (optional)", "${FILES_KEY_ID}");
  type("Secret access key (optional)", "${FILES_SECRET_KEY}");
  expect(within(form()).queryByRole("checkbox")).toBeNull();
  await sayMore();
  fireEvent.click(within(form()).getByRole("checkbox"));
  expect(asked(calls)).toEqual([]);
  await press(form(), "Review change");
  const body = sent({
    access_key_id: "${FILES_KEY_ID}",
    secret_access_key: "${FILES_SECRET_KEY}",
    path_style: true,
  });
  const to = { to: "PATCH /fleet/settings", from: '"t1"', body };
  expect(asked(calls)).toEqual([{ ...to, with: { dry_run: "true" } }]);
  expect(review().textContent).toContain(BECOMES);
  expect(review().textContent).toMatch(/Where files are kept.*In an S3 bucket/);

  await press(review(), "Change for all nodes");
  expect(asked(calls)[1]).toEqual({ ...to, with: {} });
  expect(screen.queryByRole("dialog")).toBeNull();
  expect(toastText()).toContain("Changed for all nodes");
});

// A KEY ITSELF GOES NOWHERE: whoever may read these settings would read it.
// Mutations: ask the engine all the same; say what is missing before somebody has gone on.
test("nothing is asked of the engine before the form says enough, and no key goes there", async () => {
  const calls = await open(allNodes());
  fireEvent.click(within(form()).getByRole("radio", { name: "In an S3 bucket" }));
  expect(within(form()).queryByText("Say which bucket.")).toBeNull();
  await press(form(), "Review change");
  expect(within(form()).getByText("Say which bucket.")).toBeDefined();
  expect(within(form()).getByText("Say which region it is in.")).toBeDefined();
  sayBucket();
  type("Access key id (optional)", "${FILES_KEY_ID}");
  type("Secret access key (optional)", "the-key-itself");
  await press(form(), "Review change");
  expect(within(form()).getByText(/^Name a secret here/)).toBeDefined();
  expect(field("Secret access key (optional)").type).toBe("password");
  expect(asked(calls)).toEqual([]);
});

// Mutations: open the form anew on the way back; leave out what was refused, keep saying it of a field
// that has been changed since, or say it where nobody sees it.
test("whoever goes back from the review finds what they typed, and what was refused under its field", async () => {
  const path = "store.objects.s3.endpoint";
  const why = "carries a user name or password, which no request to the bucket uses";
  const message = `${path}: ${why}`;
  const problems = [{ path, segments: path.split("."), kind: "shape", message }];
  const refusal = { error: "validation_error", message: "Not taken.", detail: message, problems };
  await open(allNodes(), [400, refusal]);
  sayBucket();
  const seen = () => within(form()).queryByRole("combobox", { name: /^Address/ });
  type("Address (optional)", "https://ada:pw@s3.example.com");
  expect(seen()).toBeNull();
  await press(form(), "Review change");
  expect(review().textContent).toContain(why);
  await press(review(), "Cancel");
  expect(field("Bucket").value).toBe("acme-files");
  expect(within(form()).getByText(/^Carries a user name or password/)).toBeDefined();
  expect(seen()).not.toBeNull();
  type("Address (optional)", "https://s3.example.com");
  expect(within(form()).queryByText(/^Carries a user name or password/)).toBeNull();
});

// Mutation: leave the field as it was once the secret is kept.
test("a key that the company doesn't keep yet is added to its secrets from the form", async () => {
  const calls = await open(allNodes());
  sayBucket();
  fireEvent.click(within(form()).getAllByRole("button", { name: "Add it to the secrets" })[1]!);
  const secret = screen.getByRole("dialog", { name: "Add secret" });
  fireEvent.change(within(secret).getByLabelText("Name"), { target: { value: "ACME_KEY" } });
  fireEvent.change(within(secret).getByLabelText("Value"), { target: { value: "s3cret" } });
  await press(secret, "Add");
  const kept = calls.filter((call) => call.method === "PUT");
  expect(kept.map((call) => [call.path, call.body])).toEqual([["/secrets/ACME_KEY", "s3cret"]]);
  expect(field("Secret access key (optional)").value).toBe("${ACME_KEY}");
  expect(field("Access key id (optional)").value).toBe("");
  expect(field("Bucket").value).toBe("acme-files");
});

// Mutation: send what the bucket was called with it.
test("the files go back to the fleet's own store by that alone", async () => {
  const s3 = "store.objects.s3.";
  const says = allNodes(
    { "store.objects.backend": { value: "s3" }, [`${s3}bucket`]: { value: "acme-files" } },
    { files: filesIn({ in: "s3:/acme-files/" }) },
  );
  const calls = await open(says, [200, changed({ files: BECOMES })]);
  expect(field("Bucket").value).toBe("acme-files");
  fireEvent.click(within(form()).getByRole("radio", { name: "Inside the fleet" }));
  await press(form(), "Review change");
  expect(asked(calls).map((call) => call.body)).toEqual([
    { settings: { store: { objects: { backend: "nats" } } } },
  ]);
});

// Mutations: close with what was typed; ask where nothing was.
test("what was typed is let go only by whoever says so", async () => {
  await open(allNodes());
  await press(form(), "Cancel");
  expect(screen.queryByRole("dialog")).toBeNull();
  await press(screen.getByRole("table", NAME), "Change Store");
  sayBucket();
  await press(form(), "Cancel");
  await press(screen.getByRole("alertdialog"), "Keep editing");
  expect(field("Bucket").value).toBe("acme-files");
  await press(form(), "Cancel");
  await press(screen.getByRole("alertdialog"), "Discard changes");
  expect(screen.queryByRole("dialog")).toBeNull();
});
