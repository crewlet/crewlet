import { describe, expect, test } from "vitest";
import type { BackupOwed, BackupPointRow, BackupScheduleRow } from "~/contract/backups.ts";
import { RestError } from "~/protocol/rest.ts";
import {
  backupRefusal,
  copyTrouble,
  coverWords,
  isAbsoluteDir,
  oldestRead,
  suggestDir,
  takenBytes,
  testTrouble,
} from "./backups.ts";

/** A refusal the engine wrote: its envelope under its mark ([RestError.marked]). */
function engine(status: number, body: Record<string, unknown>) {
  return new RestError(status, body, null, true);
}

const point = (over: Partial<BackupPointRow>): BackupPointRow => ({
  owner: "node-a",
  kind: "node",
  taken_at: "2026-09-29T02:00:00Z",
  verified: true,
  covers: [],
  counted: true,
  newest: false,
  ...over,
});

describe("the directory a backup goes to", () => {
  // RESOLVED ON THE ENGINE'S HOST, so a relative path would land wherever the
  // engine's working directory is — somewhere nobody at this browser chose.
  test("only an absolute path is asked for", () => {
    expect(isAbsoluteDir("/var/backups/one")).toBe(true);
    expect(isAbsoluteDir("  /var/backups/one")).toBe(true);
    expect(isAbsoluteDir("backups/one")).toBe(false);
    expect(isAbsoluteDir("~/backups")).toBe(false);
    expect(isAbsoluteDir("")).toBe(false);
  });

  // BESIDE THIS NODE'S OWN LAST COPY, with a fresh leaf — and nothing at all
  // for a node that never backed up, or whose copy sat directly under `/`,
  // because choosing where a company's credentials go is the operator's
  // decision.
  test("the offer is a sibling of this node's newest copy, or nothing", () => {
    const now = new Date("2026-09-30T12:04:05Z");
    const points = [
      point({ owner: "node-b", dir: "/elsewhere/b" }),
      point({ owner: "node-a", dir: "/var/backups/crewlet-20260929-020000/" }),
    ];
    expect(suggestDir(points, "node-a", now)).toBe("/var/backups/crewlet-20260930-120405");
    expect(suggestDir(points, "node-c", now)).toBe("");
    expect(suggestDir([point({ owner: "node-a", dir: "/top" })], "node-a", now)).toBe("");
    expect(suggestDir([point({ owner: "node-a", dir: "/top/" })], "node-a", now)).toBe("");
    expect(suggestDir([point({ owner: "operator", kind: "operator" })], "operator", now)).toBe("");
  });

  // THE ENGINE REFUSES A DIRECTORY THAT IS NOT EMPTY, so reopening the dialog
  // in the second of the last copy — or after a request that failed and left
  // debris — must not offer a directory a backup already went to.
  test("the offer is never a directory this node was already asked for", () => {
    const now = new Date("2026-09-30T01:00:07Z");
    const last = "/var/backups/crewlet-20260930-010007";
    const points = [point({ owner: "node-a", dir: last })];
    expect(suggestDir(points, "node-a", now)).toBe(`${last}-2`);
    expect(suggestDir(points, "node-a", now, [`${last}-2/`, `${last}-3`])).toBe(`${last}-4`);
    expect(suggestDir(points, "node-a", new Date("2026-09-30T01:00:08Z"))).toBe(
      "/var/backups/crewlet-20260930-010008",
    );
  });
});

const now = Date.parse("2026-09-30T12:00:00Z");

/** A node backing itself up every six hours, with a test restore due. */
const backingUp: BackupScheduleRow = {
  dir: "/var/lib/crewlet/backups/node-a",
  interval_seconds: 21_600,
  kept: 4,
  bytes: 1024,
  newest: "2026-09-30T06:00:00Z",
  next: "2026-09-30T12:00:00Z",
  taking: null,
  owed: "",
  since: null,
  needs: 0,
  free: 0,
  test: {
    passed: null,
    refused: null,
    in_a_row: 0,
    since: "2026-09-29T10:00:00Z",
    owed: "",
    needs: 0,
    free: 0,
    unproven: false,
  },
  copies: null,
};

describe("what is wrong with a node's test restores", () => {
  const schedule = (over: Partial<BackupScheduleRow["test"]>): BackupScheduleRow => ({
    ...backingUp,
    test: { ...backingUp.test, ...over },
  });
  const waits: BackupOwed[] = ["", "busy", "behind", "stopping"];

  // THE ADVISOR SENDS A PERSON TO THIS PAGE for what a node calls unproven, so there
  // is always something said of it. Mutation: say a wait that passes by itself never
  // needs anybody, and the page a finding opens has nothing on it.
  test("whatever the node calls unproven is said", () => {
    for (const owed of [...waits, "no_room", "failed"] as BackupOwed[]) {
      expect(testTrouble(schedule({ owed, unproven: true }), now), owed).toBeDefined();
    }
  });

  // WHAT PASSES BY ITSELF ASKS FOR NOBODY until the node says it has gone on too long.
  test("a test that waits its turn is no trouble", () => {
    for (const owed of waits) {
      expect(testTrouble(schedule({ owed }), now), owed).toBeUndefined();
    }
    expect(testTrouble(schedule({ passed: "2026-09-30T07:00:00Z", since: null }), now)).toBe(
      undefined,
    );
  });

  // ONE BACKUP THAT FAILED IS REPLACED WITH NOBODY'S HELP, and that is said only where
  // nothing keeps it from happening. Mutation: lead with the backup that failed, and a
  // node whose disk has no room to test the next one says all is in hand.
  test("what keeps the next test from running leads over the backup that failed", () => {
    const refused = { refused: "2026-09-30T06:00:00Z", in_a_row: 1 };
    expect(testTrouble(schedule(refused), now)?.says).toMatch(/Another is taken at once/);
    expect(testTrouble(schedule({ ...refused, owed: "no_room" }), now)?.label).toBe("No room");
    expect(testTrouble(schedule({ ...refused, owed: "failed" }), now)?.label).toBe("Not run");
    expect(testTrouble(schedule({ ...refused, unproven: true }), now)?.label).toBe("Overdue");
    // A SECOND IN A ROW is more than one bad copy, whatever else is so.
    const twice = testTrouble(schedule({ ...refused, in_a_row: 2, owed: "no_room" }), now);
    expect(twice?.says).toMatch(/^The last 2 backups failed their test restore/);
  });
});

describe("what keeps a node's backups out of their bucket", () => {
  type Copies = NonNullable<BackupScheduleRow["copies"]>;
  const schedule = (over: Partial<Copies>): BackupScheduleRow => ({
    ...backingUp,
    copies: {
      where: "s3://acme-backups/node-a/",
      kept: 9,
      newest: "2026-09-30T00:00:00Z",
      copying: null,
      since: "2026-09-30T06:00:00Z",
      failure: "",
      overdue: false,
      ...over,
    },
  });
  const sending = { copying: "2026-09-30T06:00:00Z" };
  const failure = "backup: list the copies in the bucket: access denied";

  // THE ADVISOR SENDS A PERSON TO THIS PAGE for what a node calls overdue, whether or
  // not the bucket ever answered and while one is on its way too.
  // Mutation: say nothing while one is being sent, and a link that never keeps up opens
  // a page with nothing on it.
  test("whatever the node calls overdue is said", () => {
    for (const over of [{}, sending, { failure }, { ...sending, failure }]) {
      expect(copyTrouble(schedule({ ...over, overdue: true }), now)).toBeDefined();
    }
  });

  // THE BUCKET'S OWN ANSWER, which is what tells somebody what to repair.
  test("a try that failed says what the bucket answered", () => {
    const trouble = copyTrouble(schedule({ failure }), now);
    expect(trouble?.label).toBe("Failed");
    expect(trouble?.says).toBe(
      "A copy to `s3://acme-backups/node-a/` was due 6 hours ago and has not arrived. The last " +
        `try said: “${failure}”. Check the bucket, and \`backup.offsite\` in the node ` +
        "configuration file.",
    );
  });

  // ONE ON ITS WAY MAY BE THE END OF IT, one that waits its turn is no trouble, and a
  // node told of no bucket is another finding's.
  test("a copy on its way or just due is no trouble", () => {
    for (const over of [{}, sending, { ...sending, failure }]) {
      expect(copyTrouble(schedule(over), now)).toBeUndefined();
    }
    expect(copyTrouble(backingUp, now)).toBeUndefined();
  });
});

test("a taken backup's size is every copy and every snapshot", () => {
  expect(
    takenBytes({
      dir: "",
      taken_at: "",
      finished_at: "",
      node_id: "node-a",
      stores: [{ bytes: 100 }, { bytes: 20 }],
      streams: [{ bytes: 3 }],
    }),
  ).toBe(123);
  expect(takenBytes({ dir: "", taken_at: "", finished_at: "", node_id: "node-a" })).toBe(0);
});

describe("why a backup was not taken", () => {
  // THE ENGINE'S DETAIL ONLY FOR THE CALLER'S OWN MISTAKE, and it belongs on
  // the field: the thing to fix is the directory that was typed.
  test("a bad directory is the field's, in the engine's words", () => {
    const refusal = backupRefusal(
      engine(400, {
        error: "backup_failed",
        detail: "backup: unusable destination: not empty",
      }),
    );
    expect(refusal).toEqual({ field: true, message: "backup: unusable destination: not empty" });
  });

  test("an engine failure sends the reader to its log", () => {
    const refusal = backupRefusal(engine(500, { error: "backup_failed" }));
    expect(refusal.field).toBe(false);
    expect(refusal.message).toBe(
      "The copy failed. The engine log has the reason (api_backup_failed).",
    );
  });

  test("a wait that ran out is not called a failure", () => {
    const refusal = backupRefusal(new RestError(0, {}));
    expect(refusal.message).toMatch(/may still finish/);
    expect(refusal.unsure).toBe(true);
  });

  // AN ANSWER THE ENGINE DID NOT WRITE says nothing of the copy: a gateway's
  // 400 is no directory the engine refused, and its 504 no copy that failed
  // with a reason in the engine's log. Mutation: read a 400 by its status, or
  // send any other code to the log, and the gateway's answers say both.
  test("a gateway's answer is no directory's fault and no failed copy", () => {
    const blocked = backupRefusal(
      new RestError(400, { error: "bad_request", detail: "request header too large" }),
    );
    expect(blocked).toEqual({
      field: false,
      message:
        "Something in front of the engine answered 400. The copy may still finish; check the history.",
      unsure: true,
    });
    const gaveUp = backupRefusal(new RestError(504, { error: "gateway_timeout" }));
    expect(gaveUp.message).toBe(
      "Something in front of the engine answered 504. The copy may still finish; check the history.",
    );
    // THE ENGINE'S OWN FAILURE IS SURE: no copy was written.
    expect(backupRefusal(engine(500, { error: "backup_failed" })).unsure).toBeUndefined();
  });

  // A BACKUP ALREADY RUNNING IS NOT A FAILURE: nothing was written and the
  // engine's log has nothing wrong in it, so it is not sent there.
  test("a backup already running is said, and not as a failed copy", () => {
    const refusal = backupRefusal(engine(409, { error: "backup_running" }));
    expect(refusal.field).toBe(false);
    expect(refusal.message).toMatch(/already running/);
    expect(refusal.message).not.toMatch(/api_backup_failed/);
  });

  // A DISK WITH NO ROOM keeps nothing of the backup, so the reader is told how
  // much it needs, in the engine's hint, and not to look at what was left there.
  // Mutation: let it fall to the copy-failed sentence, or to the fleet's.
  test("a backup with no room is said in the engine's hint", () => {
    const hint = "the backup needs 5 GiB free on the disk it goes to, which has 3 GiB";
    expect(backupRefusal(engine(507, { error: "backup_no_room", hint }))).toEqual({
      field: false,
      message: "The backup needs 5 GiB free on the disk it goes to, which has 3 GiB.",
    });
    expect(backupRefusal(engine(507, { error: "backup_no_room" })).message).toBe(
      "A disk has no room for this backup. Nothing of it was kept.",
    );
  });

  // AN OBJECT STORE THAT DID NOT ANSWER is the fleet's state, and the engine's
  // hint says what to check — a clause, said as a sentence of its own before
  // the one that follows it rather than run into it.
  test("an unreachable object store is said in the engine's hint", () => {
    const refusal = backupRefusal(
      engine(503, { error: "objects_unreachable", hint: "check the S3 bucket" }),
    );
    expect(refusal.field).toBe(false);
    expect(refusal.message).toMatch(/^Check the S3 bucket\. Whatever was written there /);
    expect(refusal.message).not.toMatch(/api_backup_failed/);
  });

  // A REFUSAL THE FLEET'S OWN STATE CAUSES — an object store that did not
  // answer, a newer build's record on a log the backup replays, a record signed
  // under a key this node does not hold, a copy keyed to a recreated log, a log
  // missing records — is said in the engine's hint, as a
  // sentence of its own, never as a copy that failed on this node.
  test.each([
    [503, "objects_unreachable", /did not answer/],
    [503, "objects_moved", /began to move/],
    [409, "record_unreadable", /newer build/],
    [409, "record_unverified", /does not hold/],
    [409, "log_recreated", /recreated/],
    [503, "log_gap", /take the backup again/],
    [503, "log_gap_unknown", /only holds newer ones/],
  ])("a %i %s is said in the engine's hint, or its own sentence", (status, code, own) => {
    const hinted = backupRefusal(engine(status, { error: code, hint: "do the thing" }));
    expect(hinted.field).toBe(false);
    expect(hinted.message).toMatch(/^Do the thing\. Whatever was written there /);
    expect(hinted.message).toMatch(/not a backup\.$/);
    expect(hinted.message).not.toMatch(/api_backup_failed/);
    // A hint already written as a sentence keeps its one full stop.
    const stopped = backupRefusal(engine(status, { error: code, hint: "Do the thing." }));
    expect(stopped.message).toMatch(/^Do the thing\. Whatever was written there /);
    const bare = backupRefusal(engine(status, { error: code }));
    expect(bare.message).toMatch(own);
    expect(bare.message).toMatch(/[^.]\. Whatever was written there /);
    expect(bare.message).not.toMatch(/api_backup_failed/);
  });

  // A 401 accepted no credential, so the repair is signing in; a 403 named the
  // access the backup is taken under, and the sentence names it.
  test("a refused credential says what would admit it", () => {
    expect(backupRefusal(engine(401, { error: "invalid_token" })).message).toMatch(
      /Sign in to see this\./,
    );
    // A PROXY'S 401 IS NO CREDENTIAL THE ENGINE REFUSED: who answered, and a
    // copy that may still finish. Mutation: read a 401 whoever wrote it as
    // the session's, and it asks the reader to sign in.
    expect(backupRefusal(new RestError(401, { error: "invalid_token" })).message).toBe(
      "Something in front of the engine answered 401. The copy may still finish; check the history.",
    );
    expect(
      backupRefusal(engine(403, { error: "unauthorized", grants: ["admin"] })).message,
    ).toMatch(/Taking a backup needs Admin access\. An admin can give it to you\./);
  });
});

// A REACH IS A TRIPLE: a bare sequence from before a reanchor names a dead
// number space, so the generation is said with it.
test("a cover names its stream, its sequence and its generation", () => {
  expect(coverWords({ stream: "CREWLET_TRACKER_LOG", generation: 2, seq: 900 })).toBe(
    "CREWLET_TRACKER_LOG @900 (generation 2)",
  );
});

describe("the backup the trims read", () => {
  // EACH LOG'S TRIM READS ITS OWN POINT, so the figure that matters is the
  // stalest of them: it is the log the backup-age alarm names first. The
  // freshest hid a log days past its acknowledgement.
  test("the oldest point any log's trim reads, and how many there are", () => {
    const points = [
      point({
        owner: "operator",
        kind: "operator",
        taken_at: "2026-09-30T11:00:00Z",
        newest: true,
      }),
      point({
        owner: "operator",
        kind: "operator",
        taken_at: "2026-09-27T11:00:00Z",
        newest: true,
      }),
      point({ owner: "node-a", taken_at: "2026-09-20T11:00:00Z", newest: false }),
    ];
    const read = oldestRead(points);
    expect(read?.point.taken_at).toBe("2026-09-27T11:00:00Z");
    expect(read?.of).toBe(2);
    expect(oldestRead([point({ newest: false })])).toBeUndefined();
  });

  // BY INSTANT: a fractional second sorts before a whole one as text.
  test("instants are compared as instants, not as strings", () => {
    const read = oldestRead([
      point({ taken_at: "2026-09-30T12:00:00Z", newest: true }),
      point({ taken_at: "2026-09-30T12:00:00.5Z", newest: true }),
    ]);
    expect(read?.point.taken_at).toBe("2026-09-30T12:00:00Z");
  });
});
