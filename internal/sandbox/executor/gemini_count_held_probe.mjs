// The probe gemini_count_test.go loads before the Gemini CLI count receiver
// (node --expose-gc --import) to read what the receiver holds: on SIGUSR2 it
// collects garbage and writes the bytes still live, its heap and its buffers,
// to the file CREWLET_TEST_HELD names, beside and then renamed. A process's
// RSS cannot say it: buffers read and dropped stay in it until the collector
// runs, however little is held (#2409). Nothing here decides anything.

import fs from "node:fs"

const held = process.env.CREWLET_TEST_HELD
process.on("SIGUSR2", () => {
  // TWICE: a collection frees a dropped buffer's bytes on a sweeper it does
  // not wait for, and the next one finishes that sweep before it starts.
  globalThis.gc()
  globalThis.gc()
  const { heapUsed, external } = process.memoryUsage()
  fs.writeFileSync(held + ".next", `${heapUsed + external}\n`)
  fs.renameSync(held + ".next", held)
})
