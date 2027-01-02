/**
 * THE LAYOUT SUITES, in a headless browser rather than jsdom, which lays
 * nothing out: whether a pane scrolls sideways is a measurement. The app's own
 * Vite config is the base, so the stylesheets load in the order the app loads
 * them, and only the served path is the runner's.
 */
import { fileURLToPath } from "node:url";
import { mergeConfig } from "vite";
import { defineConfig } from "vitest/config";
import { playwright } from "@vitest/browser-playwright";
import app from "./vite.config.ts";
import { CASE_BOUND_MS, HOOK_BOUND_MS } from "./src/test/bounds.ts";
import { dictationCommands, dictationFiles } from "./src/test/dictationFiles.ts";
import { realInputCommands } from "./src/test/realInput.ts";

/** A recorded sentence, the fake microphone's sound for the dictation suite. */
const MICROPHONE = fileURLToPath(new URL("./src/test/fixtures/librispeech-0.wav", import.meta.url));

const config = mergeConfig(
  app,
  defineConfig({
    base: "/",
    plugins: [dictationFiles()],
    test: {
      include: ["src/**/*.layout.test.tsx"],
      // THE SUITE'S BOUNDS (`src/test/bounds.ts`), not Testing Library's own
      // second for a wait, nor browser mode's own 15 s for a case and 30 s for
      // a hook, which nobody here sized: under 15 s a case holding two of the
      // suite's waits gives out before its second can say what it waited for.
      setupFiles: ["./src/test/waits.ts"],
      testTimeout: CASE_BOUND_MS,
      hookTimeout: HOOK_BOUND_MS,
      browser: {
        enabled: true,
        headless: true,
        // A fake microphone playing the fixture, and the clipboard a held
        // browser's copy writes, both allowed without a prompt.
        provider: playwright({
          launchOptions: {
            args: [
              "--use-fake-device-for-media-stream",
              "--use-fake-ui-for-media-stream",
              `--use-file-for-fake-audio-capture=${MICROPHONE}%noloop`,
            ],
          },
          contextOptions: { permissions: ["microphone", "clipboard-read", "clipboard-write"] },
        }),
        instances: [{ browser: "chromium" }],
        commands: { ...dictationCommands, ...realInputCommands },
      },
    },
  }),
);
// The suite's own routes answer dictation, not the dev server's proxy to an engine.
delete config.server?.proxy?.["/dictation"];
export default config;
