/**
 * The engine's half of dictation for the layout suites, on the test server: the
 * real recognizer's files (`make speech-files`) at the engine's routes, and its
 * worker under the policy the engine serves it with. Node side only:
 * `vitest.layout.config.ts` mounts it and exposes its commands.
 */
import { createReadStream, existsSync, readFileSync, statSync } from "node:fs";
import type { ServerResponse } from "node:http";
import { fileURLToPath } from "node:url";
import type { Plugin } from "vite";
import {
  DICTATION_LANGUAGES_PATH,
  RECOGNIZER_URL,
  type DictationOffer,
} from "../contract/dictation.ts";

/** What the node does with a request for a file: hand it over, keep it waiting, or refuse it. */
export type FilesMode = "serve" | "hold" | "refuse";

/** A request the browser made while a case ran. */
export interface Asked {
  method: string;
  path: string;
  /** Bytes the request carried. */
  body: number;
}

const root = new URL("../../../", import.meta.url);
const DIR = fileURLToPath(new URL("build/speech/", root));
const FILES = "/dictation/files/";

let mode: FilesMode = "serve";
let asked: Asked[] = [];
const held = new Set<ServerResponse>();

export const dictationCommands = {
  dictationFiles: (_ctx: unknown, next: FilesMode) => {
    mode = next;
    for (const res of held) res.destroy();
    held.clear();
  },
  /** How many files the browser still waits for. */
  dictationWaiting: () => held.size,
  /** What was asked since the last call. */
  dictationAsked: () => {
    const since = asked;
    asked = [];
    return since.map((a) => ({ ...a }));
  },
};

/** The policy the engine serves the worker under, read from its source. */
function policy(): string {
  const source = readFileSync(
    fileURLToPath(new URL("internal/api/pagepolicy/pagepolicy.go", root)),
    "utf8",
  );
  const declared = /^const Recognizer = ((?:"[^"]*"(?: \+\s*)?)+)/m.exec(source)?.[1];
  if (!declared) throw new Error("internal/api/pagepolicy declares no Recognizer");
  return [...declared.matchAll(/"([^"]*)"/g)].map((m) => m[1]).join("");
}

function offer(): DictationOffer {
  const file = (name: string) => {
    if (!existsSync(DIR + name)) {
      throw new Error(`${DIR}${name} is missing: \`make speech-files\` fetches the recognizer`);
    }
    return { path: FILES + name, size: statSync(DIR + name).size };
  };
  return {
    module: file("tinyasr.wasm"),
    relaxed_module: file("tinyasr-relaxed.wasm"),
    voice_detector: file("silero_vad.onnx.gz"),
    packs: [{ ...file("en.tzf.gz"), languages: ["en-US", "en-GB"] }],
  };
}

export function dictationFiles(): Plugin {
  return {
    name: "crewlet:test-dictation-files",
    configureServer(server) {
      const headers = policy();
      const worker = fileURLToPath(new URL("../lib/dictation/recognizer.js", import.meta.url));
      server.middlewares.use((req, res, next) => {
        const path = (req.url ?? "").split("?")[0]!;
        if (path === RECOGNIZER_URL) {
          res.setHeader("Content-Type", "text/javascript");
          res.setHeader("Content-Security-Policy", headers);
          res.end(readFileSync(worker));
          return;
        }
        if (req.method === "GET" && !path.startsWith("/dictation/")) return next();
        const record: Asked = { method: req.method ?? "", path, body: 0 };
        asked.push(record);
        if (!path.startsWith("/dictation/")) {
          record.body = Number(req.headers["content-length"] ?? 0);
          return next();
        }
        req.on("data", (part: Buffer) => (record.body += part.length));
        res.on("close", () => held.delete(res));
        if (mode === "refuse") {
          res.statusCode = 503;
          res.end("{}");
        } else if (path === DICTATION_LANGUAGES_PATH) {
          res.setHeader("Content-Type", "application/json");
          res.end(JSON.stringify(offer()));
        } else if (mode === "hold") held.add(res);
        else createReadStream(DIR + path.slice(FILES.length)).pipe(res);
      });
    },
  };
}
