/** What the form on where the company's files are kept holds, sends and is told. */

import { describe, expect, test } from "vitest";
import { RestError } from "~/protocol/index.ts";
import { allNodes, filesIn } from "~/routes/settings/fleetSettingsFixtures.ts";
import { BUCKET, filesRefused, filesValues, filesWrong, openFiles } from "./filesChange.ts";

const S3 = "store.objects.s3.";
const empty = openFiles(allNodes());
const acme = { ...empty, backend: BUCKET, bucket: "acme-files", region: "auto" };
const KEY = "secret_access_key";

describe("the form", () => {
  // Mutations: open on the broker's bucket where nobody has said it yet, wherever the files are; leave
  // out what is told.
  test("opens on what the fleet is told, and else on the kind of store that they are in", () => {
    expect(empty).toEqual({
      backend: "nats",
      bucket: "",
      region: "",
      endpoint: "",
      prefix: "",
      path_style: false,
      access_key_id: "",
      secret_access_key: "",
    });
    const moved = allNodes({}, { files: filesIn({ in: "s3:/acme/" }) });
    expect(openFiles(moved)).toEqual({ ...empty, backend: "s3" });
    const told = allNodes(
      { "store.objects.backend": { value: "nats" }, [`${S3}bucket`]: { value: "acme" } },
      { files: filesIn({ in: "s3:/acme/", next: "nats" }) },
    );
    expect(openFiles(told)).toEqual({ ...empty, bucket: "acme" });
  });

  // THE ENGINE JUDGES THE REST, and a key itself never gets that far.
  // Mutations: take a bucket without its name or its region, a key for the name of one, or one of the
  // two; ask for a bucket's where the files are to be inside the fleet.
  test.each([
    ["nothing said", { backend: BUCKET }, ["bucket", "region"]],
    ["only spaces", { backend: BUCKET, bucket: " ", region: " " }, ["bucket", "region"]],
    ["the fleet's own store", {}, []],
    ["its machine's own sign-in", acme, []],
    ["both keys", { ...acme, access_key_id: "${ID}", secret_access_key: " ${KEY} " }, []],
    ["the id alone", { ...acme, access_key_id: "${ID}" }, [KEY]],
    ["the key alone", { ...acme, secret_access_key: "${KEY}" }, ["access_key_id"]],
    ["a key itself", { ...acme, access_key_id: "${ID}", secret_access_key: "K" }, [KEY]],
    ["part of a name", { ...acme, access_key_id: "${ID}", secret_access_key: "k${K}" }, [KEY]],
  ])("says what is no answer: %s", (_, change, wrong) => {
    expect(Object.keys(filesWrong({ ...empty, ...change }))).toEqual(wrong);
  });

  // WHAT WAS LEFT EMPTY IS TAKEN OUT: from the bucket before it would name another store.
  // Mutations: leave it out of the change; send an empty text or a false for it; send a bucket's with
  // the fleet's own store.
  test("comes to all the settings that name the bucket, and to the store alone where that is the fleet's", () => {
    expect(filesValues({ ...acme, bucket: " acme-files ", path_style: true })).toEqual({
      "store.objects.backend": "s3",
      [`${S3}bucket`]: "acme-files",
      [`${S3}region`]: "auto",
      [`${S3}endpoint`]: null,
      [`${S3}prefix`]: null,
      [`${S3}access_key_id`]: null,
      [`${S3}secret_access_key`]: null,
      [`${S3}path_style`]: true,
    });
    expect(filesValues(acme)[`${S3}path_style`]).toBeNull();
    expect(filesValues({ ...acme, backend: "nats" })).toEqual({ "store.objects.backend": "nats" });
  });

  // Mutations: say it with the setting's path; put another setting's under a field.
  test("has what the engine refuses under its field", () => {
    const problem = (path: string, message: string, said?: string) => ({
      path,
      segments: path.split("."),
      kind: "shape",
      message: `${path}: ${message}`,
      said,
    });
    const problems = [
      problem(`${S3}endpoint`, "must be a URL"),
      problem(`${S3}bucket`, "is no bucket's name", "A bucket has no spaces in its name."),
      problem("store.objects.s3", "is too long"),
    ];
    const refusal = new RestError(400, { error: "validation_error", problems });
    expect(filesRefused(refusal)).toEqual({
      endpoint: "Must be a URL",
      bucket: "A bucket has no spaces in its name.",
    });
    expect(filesRefused(new Error("no answer"))).toEqual({});
    expect(filesRefused(null)).toEqual({});
  });
});
