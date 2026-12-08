// Package cachetest is a suite's reach into a running cache from outside
// package cache, whose own suite drives the same steps through its
// export_test.go. Every seam is a function over a *cache.Cache, never an
// option: package cache hands it over through internal/gitlet/cache/internal/seam,
// which Go keeps from every package outside cache's tree, and only test files
// import this package (TestOnlyTestsImportCachetest).
//
// # Settle
//
// A copy's maintainer runs are due once its packs have stood still for
// cache.MidxDebounce, and a pass finds them at the maintainer's next tick, so a
// case waiting for the maintainer's bitmap or commit-graph waits up to twice
// the debounce, plus the runs, before it can damage or read them. Settle runs
// the passes at once, as they would run once the debounce had passed, and
// returns when they have run: the case waits on the maintenance, never the
// clock.
package cachetest

import (
	"github.com/crewlet/crewlet/internal/gitlet/cache"
	"github.com/crewlet/crewlet/internal/gitlet/cache/internal/seam"
)

// Settle runs c's maintainer as its tick would once every copy's packs had
// stood still for cache.MidxDebounce, until a pass starts nothing, waiting
// out each pass's runs and every run already in flight, and answers, sorted,
// the repositories whose runs ran every step. It skips the debounce alone: a
// copy maintained within cache.MidxMinInterval is still not due. A stopped
// cache runs nothing.
func Settle(c *cache.Cache) []string { return seam.Settle(c) }
