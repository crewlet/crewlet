// Command notehelper builds the note helper for every box platform into a
// directory, by internal/notehelper/helperbuild's recipe, stamped with the
// helper's source digest:
//
//	go run ./scripts/notehelper -out build/notehelper [-release TAG] [-digest-file FILE]
//
// `make notehelper` (beside ./crewlet), `make install` and goreleaser's
// before hook (.goreleaser.yaml) run it, so the release archives, every image
// and a checkout carry builds of one recipe. It builds with the go that runs
// it (CREWLET_GO, else PATH's), the toolchain that builds the engine beside
// it. -release stamps a release's builds with their tag; -digest-file writes
// the digest, which the engine built beside them is stamped with
// (internal/notehelper/helpersource).
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"github.com/crewlet/crewlet/internal/notehelper/helperbuild"
)

func main() {
	out := flag.String("out", "", "the directory to write the builds into")
	release := flag.String("release", "", "the release tag to stamp the builds with, for a release's archives")
	digestFile := flag.String("digest-file", "", "a file to write the builds' source digest into, for the engine's stamp")
	flag.Parse()
	if *out == "" || flag.NArg() > 0 {
		fmt.Fprintln(os.Stderr, "usage: notehelper -out DIR [-release TAG] [-digest-file FILE]")
		os.Exit(2)
	}
	if err := run(context.Background(), *out, *release, *digestFile); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, out, release, digestFile string) error {
	digest, err := helperbuild.Build(ctx, helperbuild.GoCommand(), out, helperbuild.Platforms, release)
	if err != nil || digestFile == "" {
		return err
	}
	if err = os.MkdirAll(filepath.Dir(digestFile), 0o750); err != nil {
		return err
	}
	return os.WriteFile(digestFile, []byte(digest), 0o644) //nolint:gosec // build output, read by the engine's build
}
