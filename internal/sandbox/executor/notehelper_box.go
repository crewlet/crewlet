package executor

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// noteHelperUname is what a box is asked for its note helper's build: its
// kernel, then its machine, the order GNU's, busybox's and BSD's uname print
// them in.
const noteHelperUname = "uname -sm"

// noteHelperArch is the note helper build a box runs, off its answer to
// [noteHelperUname] (none where it has no uname, a distroless image say), its
// machine as Go names the architecture: the helper is built for Linux alone
// (a `direct` box on a macOS host says Darwin), on x86_64 and aarch64.
func noteHelperArch(uname string) (string, error) {
	fields := strings.Fields(uname)
	if len(fields) != 2 {
		return "", fmt.Errorf("executor: this box answers `%s` with %s, not its kernel and machine (has it no "+
			"uname?), and the note helper is built for Linux on x86_64 and aarch64 alone: %w",
			noteHelperUname, strconv.Quote(strings.TrimSpace(uname)), errNoHelperBuild)
	}
	if kernel := fields[0]; kernel != "Linux" {
		return "", fmt.Errorf("executor: this box's kernel is %s, and the note helper is built for Linux "+
			"alone: %w", strconv.Quote(kernel), errNoHelperBuild)
	}
	switch fields[1] {
	case "x86_64", "amd64":
		return "amd64", nil
	case "aarch64", "arm64":
		return "arm64", nil
	}
	return "", fmt.Errorf("executor: this box's machine is %s, and the note helper is built "+
		"for x86_64 and aarch64 alone: %w", strconv.Quote(fields[1]), errNoHelperBuild)
}

// errNoHelperBuild is a box whose kernel or machine no note helper is built
// for ([noteHelperArch]): a run that needs the helper is refused, and one that
// does not starts without what the helper hands it. An install missing a
// build that exists is never this ([noteHelperBinary]).
var errNoHelperBuild = errors.New("no note helper build for this box")

// writeNoteHelper writes the note helper's build for box's machine
// ([noteHelperBinary]) to path, at every launch, never cached: a box reused
// across builds would otherwise run another build's helper against this
// one's bridge. The run's script makes it executable.
func writeNoteHelper(ctx context.Context, box sandbox.Sandbox, path string) error {
	helper, err := noteHelperFor(ctx, box)
	if err != nil {
		return err
	}
	return writeHelperBuild(ctx, box, path, helper)
}

// noteHelperFor is the note helper's build for box's machine, read before
// anything is written ([errNoHelperBuild] where none is built).
func noteHelperFor(ctx context.Context, box sandbox.Sandbox) ([]byte, error) {
	uname, err := box.Exec(ctx, noteHelperUname, sandbox.ExecOptions{})
	if err != nil {
		return nil, fmt.Errorf("executor: reading the box's kernel and machine for the note helper: %w", err)
	}
	arch, err := noteHelperArch(uname.Stdout)
	if err != nil {
		return nil, err
	}
	return noteHelperBinary(arch)
}

// writeHelperBuild writes helper, a build [noteHelperFor] read, to path as a
// program the box runs ([writeProgram]).
func writeHelperBuild(ctx context.Context, box sandbox.Sandbox, path string, helper []byte) error {
	if err := writeProgram(ctx, box, path, helper); err != nil {
		return fmt.Errorf("executor: writing the note helper: %w", err)
	}
	return nil
}
