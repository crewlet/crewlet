package executor

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/crewlet/crewlet/internal/notehelper/helperbuild"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/words"
)

// noteHelperUname is what a container's or a pod's box is asked for its note
// helper's build: its kernel, then its machine, the order GNU's, busybox's and
// BSD's uname print them in; where it has no uname (a distroless image, say),
// Linux and the machine the kernel names ([kernelArchFile]), read by the
// shell's builtins alone, as such a box may have no cat either.
const noteHelperUname = `uname -sm 2> /dev/null || { read -r m < ` + kernelArchFile + ` && echo "Linux $m"; }`

// kernelArchFile is where a Linux kernel names its machine (Linux 6.1 on).
const kernelArchFile = "/proc/sys/kernel/arch"

// hostBox is a box on the engine's host, which runs the engine's own platform:
// a direct box ([sandbox.Sandbox]'s directBox). Asked nothing, so the build is
// the one this engine carries for its own host, whatever the host's tools say.
type hostBox interface {
	HostPlatform() (goos, goarch string)
}

// noteHelperPlatform is the note helper build a container's or a pod's box
// runs, off its answer to [noteHelperUname]: Linux, on its machine as Go names
// it. Such a box is Linux whatever the engine's host; a direct box is never
// asked ([hostBox]). Each refusal says what to change: the box's answer, or
// where the run runs ([noHelperBuildFix]).
func noteHelperPlatform(uname string) (helperbuild.Platform, error) {
	fields := strings.Fields(uname)
	if len(fields) != 2 {
		return helperbuild.Platform{}, fmt.Errorf("executor: this box answers `uname -sm`, and the kernel's "+
			"%s after it, with %s, not its kernel and machine, so no note helper build can be picked for it "+
			"(a container's or a pod's box runs one built for %s): %w; give the box a `uname` that answers "+
			"`-sm` with its kernel and machine or, with none, a Linux 6.1 or later kernel whose %s it can read",
			kernelArchFile, strconv.Quote(strings.TrimSpace(uname)), words.And(linuxBuilds()), errNoHelperBuild,
			kernelArchFile)
	}
	if fields[0] != "Linux" {
		return helperbuild.Platform{}, fmt.Errorf("executor: this box's kernel is %s, and a container's or a "+
			"pod's box runs the note helper's Linux build alone: %w; %s",
			strconv.Quote(fields[0]), errNoHelperBuild, noHelperBuildFix)
	}
	p := helperbuild.Platform{OS: "linux"}
	switch fields[1] {
	case "x86_64", "amd64":
		p.Arch = "amd64"
	case "aarch64", "arm64":
		p.Arch = "arm64"
	default:
		return helperbuild.Platform{}, fmt.Errorf("executor: this box's machine is %s, and the note helper is "+
			"built for x86_64 and aarch64 alone: %w; %s", strconv.Quote(fields[1]), errNoHelperBuild, noHelperBuildFix)
	}
	return p, nil
}

// BoxHelper is the note helper's build for a container that answers `uname -sm` with
// uname: the engine's program at the box's end of a run (package boxrun).
func BoxHelper(uname string) ([]byte, error) {
	p, err := noteHelperPlatform(uname)
	if err != nil {
		return nil, err
	}
	return noteHelperBinary(p)
}

// noHelperBuildFix is where a run refused for want of a note helper build can
// run instead: a box of [helperbuild.Platforms], Linux on x86_64 or aarch64
// for any box, and macOS on either for a direct box alone ([helperbuild.ForHost]).
// TestTheNoBuildFixNamesEveryBuildAndNoOther holds it to Platforms.
const noHelperBuildFix = "start the run in a box on an x86_64 or aarch64 Linux machine, or in a `direct` box on a " +
	"macOS host (the `run_in` of its `providers.llm` entry, else `providers.sandbox.default_run_in`, picks the cell)"

// platformNames is helperbuild.Platforms as Go writes each.
func platformNames() []string {
	out := make([]string, len(helperbuild.Platforms))
	for i, p := range helperbuild.Platforms {
		out[i] = p.String()
	}
	return out
}

// linuxBuilds is helperbuild.Platforms' Linux builds, the ones a container's
// or a pod's box can run, as Go writes each.
func linuxBuilds() []string {
	var out []string
	for _, p := range helperbuild.Platforms {
		if p.OS == "linux" {
			out = append(out, p.String())
		}
	}
	return out
}

// errNoHelperBuild is a box whose kernel or machine no note helper is built
// for, or that cannot say which it is ([noteHelperPlatform]): a run that needs the helper is refused, and one that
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
	if host, ok := sandbox.Inner(box).(hostBox); ok {
		goos, goarch := host.HostPlatform()
		return noteHelperBinary(helperbuild.Platform{OS: goos, Arch: goarch})
	}
	uname, err := box.Exec(ctx, noteHelperUname, sandbox.ExecOptions{})
	if err != nil {
		return nil, fmt.Errorf("executor: reading the box's kernel and machine for the note helper: %w", err)
	}
	p, err := noteHelperPlatform(uname.Stdout)
	if err != nil {
		return nil, err
	}
	return noteHelperBinary(p)
}

// writeHelperBuild writes helper, a build [noteHelperFor] read, to path as a
// program the box runs ([writeProgram]).
func writeHelperBuild(ctx context.Context, box sandbox.Sandbox, path string, helper []byte) error {
	if err := writeProgram(ctx, box, path, helper); err != nil {
		return fmt.Errorf("executor: writing the note helper: %w", err)
	}
	return nil
}
