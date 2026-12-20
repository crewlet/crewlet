// A module the Qwen helper's tests preload (`node --import`,
// qwen_helper_test.go): where a test sets QWEN_FAKE_CLOCK_MS, it stops the
// helper's schedule clock there (qwen_helper.mjs, scheduleNow), as the
// stand-in stops its own. The helper reads no variable that moves it.
const at = Number(process.env.QWEN_FAKE_CLOCK_MS)
if (Number.isSafeInteger(at) && at > 0) globalThis[Symbol.for("crewlet.qwen.scheduleNow")] = () => at
