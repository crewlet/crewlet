// Package seam hands package cache's suite seams to
// internal/gitlet/cache/cachetest: cache sets each at init, and Go's internal
// rule keeps every package outside cache's tree from reaching them, so a
// running engine has no caller of one and no option turning one on. Each takes
// the *cache.Cache as an any, since this package cannot import cache; cachetest
// is the typed face.
package seam

// Settle is (*cache.Cache).settle on its argument: cachetest.Settle's body.
var Settle func(c any) []string
