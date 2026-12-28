//go:build race

package mailserver

// raceBuild is whether this binary was built with the race detector, under which a process
// computes ten times as long.
const raceBuild = true
