// The .gitignore a build writes over what no commit carries: the whole output
// of vite.config.ts and vite.protocol.config.ts ([ignoredOutput]), and in
// static/artifacts, whose kits are committed, the one directory of the page
// runtime this source builds ([ignoredDirectory]).
//
// Written BY THE BUILD because Vite empties a build's own directory first,
// which would take the tracked copy with it, and because only the build knows
// the runtime's contract. Tracked at all because package static embeds
// static/dashboard, and an embed pattern that matches no file does not compile:
// with this one there, a checkout that never built the dashboard still builds
// the engine.
import type { Plugin } from "vite";

const OUTPUT = `# Build output: \`make dashboard\` writes everything here, this file too, and
# only this file is tracked, so the directory is there before any build.
*
!.gitignore
`;

function ignoreFile(fileName: string, source: string): Plugin {
  return {
    name: "crewlet:ignored-output",
    apply: "build",
    generateBundle() {
      this.emitFile({ type: "asset", fileName, source });
    },
  };
}

/** Ignores everything a build writes. */
export function ignoredOutput(): Plugin {
  return ignoreFile(".gitignore", OUTPUT);
}

/**
 * Ignores `dir` alone of the tree under `parent`. ITS LAST LINE IS READ
 * (scripts/page-runtime.sh), so the gates and a release know the directory
 * without a second place that names it.
 */
export function ignoredDirectory(parent: string, dir: string): Plugin {
  return ignoreFile(
    `${parent}/.gitignore`,
    `# Written by \`make dashboard\`: the directory below is build output no commit
# carries. The others here are committed, since no build remakes them
# (static/runtime_test.go).
/${dir}/
`,
  );
}
