//go:build !((linux || darwin) && (amd64 || arm64)) || android || ios

package store

// The store builds for four GOOS/GOARCH pairs; this file tells anyone who
// asks for a fifth why they cannot have it. The Turso driver embeds its
// engine (turso.go) for linux and darwin on amd64 and arm64, plus
// windows/amd64, and nothing else, and Windows is out by decision (ADR-0007).
//
// A build failure beats [prepareTursoLibrary]'s runtime error, met only after
// an operator starts a company. The constraint names the SUPPORTED SET rather
// than the platforms known to fail, since the driver's embed.FS is merely
// empty for one it has no engine for (windows/arm64). It names android and
// ios besides, since the go command builds linux's files for android and
// darwin's for ios. The declaration below deliberately does not compile.
type unsupportedPlatform struct{}

var _ unsupportedPlatform = "crewlet builds for linux/amd64, linux/arm64, darwin/amd64 " +
	"and darwin/arm64 only: the Turso database engine ships as a native library, and " +
	"upstream embeds that library for those four platforms and no others. There is no " +
	"second driver to fall back to. See internal/store's package doc."
