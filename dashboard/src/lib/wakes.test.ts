import { expect, test } from "vitest";
import { wakeWords } from "./wakes.ts";

// EVERY WAKE KIND THE LEDGER KEYS HAS WORDS and says who can act; one this
// build does not know is said as written, says so, and sends nobody anywhere.
test("a wake reason is said with who can act on it", () => {
  expect(wakeWords("schedule:standup", "ceo")).toEqual({
    label: "Schedule standup",
    who: "An admin, by changing how often it runs",
    path: ["company", "schedules", "role", "ceo", "standup"],
  });
  expect(wakeWords("work_item:pickup", "swe").label).toBe("Work handed to it while idle");
  expect(wakeWords("work_item:dead_wait", "swe")).toEqual({
    label: "Work handed back: a pull request nobody is moving",
    who: "Whoever reviews or merges its pull requests",
    path: ["worklet"],
  });
  expect(wakeWords("work_item:ask_answered", "swe").label).toBe("Work items (ask answered)");
  expect(wakeWords("chat_message:mention", "swe").path).toEqual(["chatlet"]);
  expect(wakeWords("code_change:review_requested", "swe").path).toEqual(["gitlet"]);
  expect(wakeWords("alarm:fired", "sre").label).toBe("Engine alarms");
  expect(wakeWords("delegated_request:ssh_operate", "security-engineer").path).toEqual([
    "settings",
    "delegated-decisions",
  ]);
  expect(wakeWords("followup", "swe").path).toEqual(["company", "org", "seats", "swe"]);
  expect(wakeWords("email:outsider", "support")).toEqual({
    label: "Emails (outsider)",
    who: "Whoever writes to its address",
    path: [],
  });
  expect(wakeWords("email:undelivered", "support")).toEqual({
    label: "Emails it wrote (undelivered)",
    who: "The agent itself, by what it writes and to whom",
    path: [],
  });
  expect(wakeWords("task_assigned", "swe")).toEqual({
    label: "task assigned",
    who: "Not described in this version",
    path: [],
  });
});
