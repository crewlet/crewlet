package sandbox

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/shellword"
)

// A CELL PROBE answers "can a box start in this cell on this node, now?" for
// the Models page and for a person reading why a run did not start. Each asks
// the cell's own mechanism through the functions its backend uses, so probe
// and launch cannot disagree about what the cell needs:
//
//   - both local cells: this engine's id reads ([EngineID]);
//   - direct: [BoxRoot] is writable;
//   - container: the runtime resolves on PATH ([ResolveContainerRuntime]) and
//     its daemon answers a version read within [CellProbeBudget], asked as the
//     backend asks it everything ([containerCLI.command]).
//
// A probe never makes a box; every refusal names the one thing to do.

// CellProbeBudget bounds the container probe's one daemon round trip. A
// healthy daemon answers a version read in milliseconds, so a daemon silent
// for five seconds is down or wedged; it sits under the mount probe's budget
// (containerProbeTimeout), which runs a command in a box rather than reading
// a version.
const CellProbeBudget = 5 * time.Second

// CellProbe is what one probe found.
type CellProbe struct {
	// Ready is whether a box can start in the cell here.
	Ready bool
	// Detail is what the probe found: "Docker 24.0.7", or the refusal.
	Detail string
	// Fix is the one thing to do about a cell that is not ready; "" if ready.
	Fix string
}

// ProbeDirect probes the direct cell: a box root the engine can write, and a
// job's supervisor that starts ([supervisionGap]). A host that cannot end
// everything a run detaches is ready all the same, and its Detail says so.
func ProbeDirect(stateDir string, engine EngineID) CellProbe {
	if _, err := engine.id(); err != nil {
		return unknownEngine(err)
	}
	root := BoxRoot(stateDir)
	if err := writable(root); err != nil {
		return CellProbe{Detail: fmt.Sprintf("the box root %s is not writable: %v", root, err),
			Fix: "Make providers.sandbox.local.state_dir a directory the engine can write on this node"}
	}
	detail := "box root " + root + " writable"
	gap, err := supervisionGap()
	if err != nil {
		return CellProbe{Detail: fmt.Sprintf("%s, but no job starts here: %v", detail, err),
			Fix: "Let the engine start its own binary and /bin/sh on this node, then restart it"}
	}
	if gap != "" {
		detail += "; " + gap
	}
	return CellProbe{Ready: true, Detail: detail}
}

// DirectPath is PATH as a run in a direct box has it on this machine: what the host's login profile
// makes of it, and the engine's own behind that ([shellword.LoginPath]). Asked as a box starts its
// shell, in a home that holds no profile of its own, within [CellProbeBudget].
func DirectPath(ctx context.Context) (string, error) {
	nowhere := &directBox{layout: boxLayout{root: os.DevNull}}
	got, err := runHost(ctx, hostCommand{argv: nowhere.argv(shellword.Login(`printf '%s\n' "$PATH"`)),
		env: nowhere.childEnv(nil), timeout: CellProbeBudget})
	said, ready := shellword.LoginSaid(got.Stdout)
	path, _, whole := strings.Cut(said, "\n")
	switch {
	case err != nil || !ready || !whole:
		return "", fmt.Errorf("sandbox: a login shell on this host did not say its PATH: %s", whyNoAnswer(got, err))
	case path == "":
		return "", errors.New("sandbox: a login shell on this host has no PATH")
	}
	return path, nil
}

// unknownEngine is a local cell on a node that cannot read its engine's id.
func unknownEngine(err error) CellProbe {
	return CellProbe{Detail: err.Error(),
		Fix: "Let the engine read and write the file the detail names, or restore it if it is damaged"}
}

// writable makes dir if it is missing and proves a file can be created in it.
func writable(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".probe-*")
	if err != nil {
		return err
	}
	name := f.Name()
	_ = f.Close()
	return os.Remove(name)
}

// ProbeContainer probes the container cell: the runtime that boxes of cell, the
// node's own, are made through, and its daemon's answer to a version read. Where
// cell is nil, none being built for a cell that no seat's runs reach, it is the
// runtime one would be built with now, with the variables declared for it
// ([LocalOptions.RuntimeEnv]).
func ProbeContainer(ctx context.Context, cell Provider, runtime string, declared map[string]string,
	engine EngineID) CellProbe {
	if _, err := engine.id(); err != nil {
		return unknownEngine(err)
	}
	cli, err := newContainerCLI(runtime, declared)
	if built, ok := cell.(*Local); ok {
		cli, err = built.cli, nil
	}
	if err == nil {
		err = cli.missing()
	}
	if err != nil {
		return CellProbe{Detail: err.Error(),
			Fix: "Install Docker or Podman on this node, in a directory on the engine's PATH"}
	}
	return probeRuntime(ctx, cli, CellProbeBudget)
}

// kubeCell is the kubernetes cell, its homes kept ([KubeHomes]) or not.
type kubeCell interface{ kubeBoxes() *KubeBoxes }

func (k *KubeBoxes) kubeBoxes() *KubeBoxes { return k }

// ProbeKubernetes asks the Kubernetes API for this node's box pods, which
// needs the engine's service account, the API server's answer and its right
// to list pods in the boxes namespace.
func ProbeKubernetes(ctx context.Context, p Provider) CellProbe {
	cell, ok := p.(kubeCell)
	if !ok {
		why := "no kubernetes cell is built on this node"
		if none, outside := p.(noCell); outside {
			why = none.why.Error()
		}
		return CellProbe{Detail: why,
			Fix: "Set providers.sandbox.kubernetes, and run the engine in the cluster it names"}
	}
	boxes := cell.kubeBoxes()
	ctx, cancel := context.WithTimeout(ctx, CellProbeBudget)
	defer cancel()
	if _, err := boxes.list(ctx, "run"); err != nil {
		fix := "Check that the Kubernetes API is reachable from the engine's pod"
		if why, _ := WhyOf(err); why == WhyConfiguration {
			fix = "Check that the engine's account may manage pods in namespace " + boxes.opts.Namespace
		}
		return CellProbe{Detail: err.Error(), Fix: fix}
	}
	return CellProbe{Ready: true, Detail: "the Kubernetes API answers for namespace " + boxes.opts.Namespace}
}

// probeRuntime asks cli's runtime for its daemon's version within budget.
func probeRuntime(ctx context.Context, cli containerCLI, budget time.Duration) CellProbe {
	// IT NAMES runtime_env because the runtime is handed little of the engine's
	// environment ([containerCLI.command]): one that reaches its daemon from a shell
	// may lack a variable here.
	const fix = "Start the container daemon on this node, check that the engine's user may reach it, or declare any " +
		"variable the runtime needs to reach it in providers.sandbox.local.runtime_env"
	got, err := runHost(ctx, cli.command(budget, "version", "--format", "{{.Server.Version}}"))
	answer := strings.TrimSpace(got.Stdout)
	switch {
	case got.ExitCode == exitTimedOut:
		return CellProbe{Detail: fmt.Sprintf("%s did not answer a version read within %s", cli.binary(), budget), Fix: fix}
	case err != nil || got.ExitCode != 0 || answer == "":
		return CellProbe{Detail: fmt.Sprintf("%s version: %s", cli.binary(), whyNoAnswer(got, err)), Fix: fix}
	}
	name := "Docker"
	if cli.podman() {
		name = "Podman"
	}
	return CellProbe{Ready: true, Detail: name + " " + answer}
}

// whyNoAnswer is why a command gave no answer: that it could not run, else the
// first line it said, else its exit.
func whyNoAnswer(got ExecResult, err error) string {
	if err != nil {
		return err.Error()
	}
	said := cmp.Or(strings.TrimSpace(got.Stderr), strings.TrimSpace(got.Stdout),
		fmt.Sprintf("exit %d and no answer", got.ExitCode))
	line, _, _ := strings.Cut(said, "\n")
	return strings.TrimSpace(line)
}
