// A module's program in TypeScript, as `node tracker.ts` runs it: one question in, calls
// to the engine side by side, one answer out.
import { createInterface } from "node:readline";

type Result = {
  result: number;
  status?: number;
  headers?: Record<string, string>;
  body?: string;
  value?: unknown;
  refused?: string;
  failed?: string;
};
type Account = { id: number; name: string };
type Question = { pages: number };

const waiting = new Map<number, (r: Result) => void>();
let calls = 0;

const say = (line: object): void => {
  process.stdout.write(JSON.stringify(line) + "\n");
};

function call(what: object): Promise<Result> {
  const id = ++calls;
  return new Promise((done) => {
    waiting.set(id, done);
    say({ call: id, ...what });
  });
}

async function page(n: number): Promise<Account[]> {
  const got = await call({ send: { method: "GET", url: `https://api.example.com/v1/accounts?page=${n}`, as: "company" } });
  if (got.status !== 200) throw new Error(`page ${n}: ${got.refused ?? got.failed ?? got.status}`);
  return JSON.parse(got.body ?? "");
}

async function answer(question: Question): Promise<object> {
  const before = await call({ read: "accounts" });
  const pages = await Promise.all(Array.from({ length: question.pages }, (_, n) => page(n)));
  const names = pages.flat().map((a) => a.name);
  await call({ write: { key: "accounts", value: names.length } });
  say({ log: `read ${names.length} accounts`, level: "debug" });
  return { before: before.value, names };
}

const lines = createInterface({ input: process.stdin });
lines.on("line", (text) => {
  const line = JSON.parse(text);
  if ("question" in line) {
    answer(line.question)
      .then((a) => say({ answer: a }))
      .catch((e: Error) => say({ failed: e.message }))
      .finally(() => lines.close());
    return;
  }
  const done = waiting.get(line.result);
  waiting.delete(line.result);
  done?.(line);
});
