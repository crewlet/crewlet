//go:build !race

package walled

// raceBuild is whether this binary was built with the race detector, which only a
// test's is.
const raceBuild = false
