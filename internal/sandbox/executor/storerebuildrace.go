//go:build race

package executor

// raceBuild says this binary was built with the race detector, whose shadow
// of the heap is data too: a race-built rebuild holds 437 MiB of it at its
// limit, past any base, and takes 1.7 to 1.9 times a release's data past that
// (rows of 16 to 64 MiB), measured. So it is held to what it holds,
// [storeRebuildRaceFactor] times the rest and one arena's shadow
// ([storeRebuildRaceStepBytes]) ([dataLimit]). No shipped build
// takes that path: only the race build tag sets this, and neither goreleaser
// nor the image builds with -race.
const raceBuild = true
