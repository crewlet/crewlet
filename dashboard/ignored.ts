// The .gitignore a build writes into its own output directory, for the two
// trees no commit carries (vite.config.ts, vite.protocol.config.ts).
//
// Written BY THE BUILD because Vite empties the directory first, which would
// take the tracked copy with it and leave the checkout changed by every build.
// Tracked at all because package static embeds static/dashboard, and an embed
// pattern that matches no file does not compile: with this one there, a
// checkout that never built the dashboard still builds the engine.
import type { Plugin } from "vite";

const IGNORE = `# Build output: \`make dashboard\` writes everything here, this file too, and
# only this file is tracked, so the directory is there before any build.
*
!.gitignore
`;

export function ignoredOutput(): Plugin {
  return {
    name: "crewlet:ignored-output",
    apply: "build",
    generateBundle() {
      this.emitFile({ type: "asset", fileName: ".gitignore", source: IGNORE });
    },
  };
}
