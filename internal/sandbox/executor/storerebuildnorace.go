//go:build !race

package executor

// raceBuild says this binary was built with the race detector. Its store
// rebuild keeps the detector's shadow of its heap beside it, so it is given
// [storeRebuildRaceFactor] times its cap: a 40 MiB row's rebuild was refused
// at 696 MiB and done within 1 GiB, measured. A release is never race-built,
// so the node's rebuild room reserves the release figure.
const raceBuild = false
