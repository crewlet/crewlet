package e2e

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/api/browserapi"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	"github.com/crewlet/crewlet/internal/api/pagepolicy"
	seatbrowser "github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/browser/boxhelper"
	"github.com/crewlet/crewlet/internal/browser/boxhelper/boxhelpertest"
	"github.com/crewlet/crewlet/internal/browser/chromiumtest"
	"github.com/crewlet/crewlet/internal/browser/hostreach"
	"github.com/crewlet/crewlet/internal/browser/screen"
	"github.com/crewlet/crewlet/internal/e2e/standintest"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/imagetest"
	"github.com/crewlet/crewlet/internal/prereqtest"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/shellword"
	"github.com/crewlet/crewlet/internal/sourcetree"
	"github.com/crewlet/crewlet/internal/store"
)

// browseCompanyDoc is the browser case's company, filled by [browseCompany]:
// swe, whose executor runs in a container box of the browser box image with a
// browser, its stand-in mounted and installed as the box's `claude`, and the
// founder's seat, which leads swe. Chromium's own sandbox is waived, as
// GitHub's runners keep Ubuntu's restriction on the user namespaces it needs,
// and npm's registry is a port nothing answers, so a box that misses its cache
// fails at once rather than fetching.
const browseCompanyDoc = `
name: Nimbus
providers:
  sandbox:
    default_run_in: container
    default_pause_ttl_seconds: 1800
    local:
      state_dir: %q
      image: %q
      runtime: %s
      chromium_sandbox: waived
      run_args: [%s]
    setup:
      - name: coding-cli
        commands:
          - %q
        brief: The stand-in harness is installed.
  llm:
%s%sroles:
  - name: SWE
    handle: swe
    llm: [scripted, coder]
    sandbox:
      browser: true
      env:
        FAKE_AGENT_MODE: "${FAKE_AGENT_MODE}"
        FAKE_AGENT_RELEASE: "${FAKE_AGENT_RELEASE}"
        NPM_CONFIG_REGISTRY: "http://127.0.0.1:1/"
  - name: Founder
    kind: human
    manages: [swe]
    contact:
      atlassian_account_id: acc-founder
sign_in:
  require_second_factor: false
turn_engine:
  max_iterations: 1
`

// browseCompany is the browser case's company over model: its boxes under
// stateDir, made by rt from image with runArgs.
func browseCompany(model *scriptedModel, stateDir, image, rt string, runArgs []string) string {
	quoted := make([]string, len(runArgs))
	for i, arg := range runArgs {
		quoted[i] = strconv.Quote(arg)
	}
	shim := shellword.Quote(path.Join(boxStandInMount, boxShimFile))
	install := `mkdir -p "$HOME/.crewlet/bin" && cp ` + shim + ` "$HOME/.crewlet/bin/claude" && ` +
		`chmod +x "$HOME/.crewlet/bin/claude"`
	return fmt.Sprintf(browseCompanyDoc, stateDir, image, rt, strings.Join(quoted, ", "), install,
		model.entry("scripted"), model.coder("coder"))
}

// browseLead is who leads swe, on the founder's seat, with no app: watching a
// seat's browser and answering its run are a lead's whatever they use.
var browseLead = person{address: janeAddress, login: janeLogin, name: "Jane Doe", password: janePassword,
	seat: janeSeat, grants: []iam.Grant{}}

// browseRelease is the file, under a box's home, a browse run waits for.
const browseRelease = ".e2e/release"

// A PERSON'S WATCH OF A SEAT'S BROWSER FOLLOWS ITS BOX'S REAL SCREEN THROUGH ITS
// JOB'S PARK AND CONTINUATION, in a real container box: the engine, API, broker,
// the box's browser, relay and supervisor, the hub, view channel, follower and
// stream, read with the stream's own codec under the lead's session. The row
// and query say ready, no page words; her stream shows the moving page under
// the supervisor's boot; one relay runs with the job, none in the paused box;
// the stream stays open through the park as box_paused, ends not_running once
// the answer's job runs in the same box under the same supervisor, whose
// stream numbers past it; each watch is recorded at its start and end.
// Mutations, each red: the job's script starts no relay; the relay outlives its
// job, its parent check off; ensure restarts a kept box's supervisor;
// box_paused judged by the run's status alone.
func TestAPersonWatchesASeatsBrowserThroughItsParkInAContainer(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("a container runs Linux, and the newest Chromium pin is this host's build")
	}
	rt := imagetest.Require(t)
	logs.attribute(t)
	floor := prereqtest.ReadPins(t, filepath.Join(sourcetree.Root(t), "scripts", "node-pin.env"))["NODE_FLOOR_VERSION"]
	if floor == "" {
		t.Fatal("scripts/node-pin.env names no NODE_FLOOR_VERSION")
	}
	image := browserBoxImage(t, floor)
	ln, bridge := gatewayListener(t, rt, image)
	standIn, err := boxStandIns()
	if err != nil {
		t.Fatal(err)
	}
	stateDir := t.TempDir()
	runArgs := []string{"-v", filepath.Join(boxhelpertest.Tree(t), "npm-cache") + ":" + boxNPMCache + ":ro",
		"-v", chromiumtest.Unpacked(t, chromiumtest.Newest(t)) + ":" + boxChromium + ":ro",
		"-v", standIn + ":" + boxStandInMount + ":ro"}
	// Not parallel: one Chromium beside nothing else, as the browser box's
	// other cases run.
	n := &codingNode{node: startNode(t, nodeSpec{
		doc: func(model *scriptedModel) string {
			return browseCompany(model, stateDir, image, rt, runArgs)
		},
		boot: withSignIn, listener: ln,
		env: map[string]string{standintest.ModeEnv: standintest.ModeBrowse, mcpbridge.BaseURLVar: bridge,
			standintest.ReleaseEnv: path.Join(sandbox.DefaultHome, browseRelease)},
	}), stateDir: stateDir}
	t.Cleanup(func() { removeBoxes(context.WithoutCancel(t.Context()), rt, stateDir) })
	waitFor(t, "the seat to be claimed", func() bool {
		return slices.Contains(n.engine.Node().Host().Held(), "swe")
	})
	jane := signedIn(t, n.node, browseLead)
	reader := personOf(t, n.node, jane)
	n.wake(t, "swe", "look the pages over, and ask before you go on")

	// THE ROW AND THE QUERY: ready, and no word of the page.
	l1 := n.browsingRun(t, "")
	home, box := boxHome(stateDir, l1.SandboxID), sandbox.ContainerPrefix+l1.SandboxID
	if row := n.boardRow(t, l1.TurnID); row["browser"] != string(seatbrowser.EnsureReady) {
		t.Errorf("the run's row says browser %v, want %s: %v", row["browser"], seatbrowser.EnsureReady, row)
	}
	readsReadyWithoutThePage(t, n.node, jane, l1)

	// HER STREAM OF THE FIRST JOB: the moving page, under the supervisor's boot.
	first := watchOf(t, n.node, jane, reader, l1)
	for key, want := range map[string]string{"Content-Type": browserapi.StreamType, "Cache-Control": "no-store",
		"Content-Security-Policy": pagepolicy.Inert, "X-Content-Type-Options": "nosniff"} {
		if got := first.header.Get(key); got != want {
			t.Errorf("the stream's %s is %q, want %q", key, got, want)
		}
	}
	firstHello, _ := first.next(t, "the stream's hello", 0, isKind(browserapi.KindHello))
	first.next(t, "a ready view naming her as its watcher", 0, func(r streamed) bool {
		return r.head.View != nil && r.head.View.Outcome == screen.OutcomeReady &&
			slices.Contains(r.head.View.Watchers, screen.StatusWatcher{Name: janeSeat, You: true})
	})
	sup := supervisorIn(t, home)
	first.next(t, "a frame of the moving page", 0, func(r streamed) bool {
		return r.head.Frame != nil && frameShows(t, r.payload, standintest.BrowseOrange, corner)
	})
	if relays := boxRelays(t, rt, box); len(relays) != 1 {
		t.Fatalf("the running job's box runs %d relays, want its own alone: %q", len(relays), relays)
	}

	// THE PARK: the box paused with no relay and no harness, the stream open.
	releaseRun(t, home)
	waitFor(t, "the run to park, its box paused", func() bool {
		runs := n.activeRuns(t)
		return len(runs) == 1 && runs[0].Status == sandbox.StatusAwaiting && boxPaused(t, rt, box)
	}, n.diagnose)
	for _, p := range boxProcesses(t, rt, box) {
		if strings.Contains(p, "helper.mjs relay") || strings.Contains(p, boxStandInMount) {
			t.Errorf("the paused box still runs %s", p)
		}
	}
	_, paused := first.next(t, "a view of the paused box", 0, func(r streamed) bool {
		return r.head.View != nil && r.head.View.Outcome == screen.OutcomeBoxPaused
	})

	// THE ANSWER: the next job in the same box, under the same supervisor, and
	// the first stream ended by the record naming it.
	answerOf(t, jane.act(n.node, builtin.AnswerExecutorTool, map[string]any{"turn_id": l1.TurnID,
		"launch_id": l1.LaunchID, "choice": "main"}))
	l2 := n.browsingRun(t, l1.LaunchID)
	if l2.TurnID != l1.TurnID || l2.SandboxID != l1.SandboxID {
		t.Fatalf("the answer ran launch %s of turn %s in box %s, want turn %s in its box %s", l2.LaunchID,
			l2.TurnID, l2.SandboxID, l1.TurnID, l1.SandboxID)
	}
	end, ended := first.next(t, "the first stream's end", 0, isKind(browserapi.KindEnd))
	if h := end.head; ended < paused || h.Reason != types.WatchNotRunning || h.RefusalStatus != http.StatusConflict ||
		h.Refusal["error"] != string(httpjson.CodeNotRunning) || h.Refusal["status"] != sandbox.StatusReplaced {
		t.Errorf("the first stream ended %+v (record %d, its paused view %d), want not_running refused 409 "+
			"with status %s once the record named the next launch", h, ended, paused, sandbox.StatusReplaced)
	}
	if got := supervisorIn(t, home); got != sup {
		t.Errorf("the box's supervisor is %+v after the answer, want %+v: one boot and pid across the pause",
			got, sup)
	}
	firstSeq, firstRev := first.numbered(t, sup.Boot, 0, 0)

	// HER STREAM OF THE NEXT JOB: numbered past the first, on the next page.
	second := watchOf(t, n.node, jane, reader, l2)
	secondHello, _ := second.next(t, "the next stream's hello", 0, isKind(browserapi.KindHello))
	second.next(t, "a view of a state past the first job's", 0, func(r streamed) bool {
		return r.head.View != nil && r.head.View.Rev > firstRev
	})
	second.next(t, "a frame of the second still page", 0, func(r streamed) bool {
		return r.head.Frame != nil && frameShows(t, r.payload, standintest.BrowseGreen, centre)
	})
	second.numbered(t, sup.Boot, firstSeq, firstRev)
	continuedRelay(t, rt, box, home, l2)

	// THE RELEASE: the run submits, its review settles the turn, the stream ends.
	releaseRun(t, home)
	if end, _ := second.next(t, "the next stream's end", 0, isKind(browserapi.KindEnd)); end.head.Reason !=
		types.WatchNotRunning {
		t.Errorf("the next stream ended %+v, want not_running once the run settled", end.head)
	}
	if outcome := n.settledOutcome(t, l1.TurnID); outcome != "delivered" {
		t.Errorf("the turn settled %q, want the carried-on run's own delivered", outcome)
	}
	second.numbered(t, sup.Boot, firstSeq, firstRev)

	// THE AUDIT: each watch recorded as it started and as it ended.
	watchesRecorded(t, n.node, l1, map[string]string{firstHello.head.Session: l1.LaunchID,
		secondHello.head.Session: l2.LaunchID})
}

// probeUnreached is the status [gatewayListener]'s probe exits with where its
// connection is dropped past hostreach.RouteBound or turned away by a
// firewall's answer: sysexits' EX_UNAVAILABLE, which nothing beneath the probe
// gives (node's own are 1, 3 to 14 and above 128, the image's entrypoint
// shell's 2, 126 and 127, the runtime's 125 to 127), so only that skips the
// case.
const probeUnreached = 69

// gatewayListener binds the node's listener on the address a container on rt's
// default network reaches this host at, its default gateway as a probe
// container of image reads it from /proc/net/route (the same file under every
// runtime), and answers it with the bridge URL a box is handed. It skips the
// case, declared, for two facts of the machine alone: the gateway is no address
// of this host, as under a rootless runtime or one in a virtual machine; or a
// container there cannot connect to it within hostreach.RouteBound, dropped or
// turned away, as by a host firewall (Ubuntu's ufw drops it until allowed),
// which the probe says by [probeUnreached]. Anything else fails it, in the
// runtime's own words.
func gatewayListener(t *testing.T, rt, image string) (net.Listener, string) {
	t.Helper()
	var stderr bytes.Buffer
	read := exec.CommandContext(t.Context(), rt, "run", "--rm", image, "cat", "/proc/net/route")
	read.Stderr = &stderr
	routes, err := read.Output()
	if err != nil {
		t.Fatalf("reading a container's routes on %s's default network: %v\n%s", rt, err, stderr.Bytes())
	}
	gateway, err := defaultGateway(string(routes))
	if err != nil {
		t.Fatalf("%v:\n%s", err, routes)
	}
	ln, err := net.Listen("tcp", net.JoinHostPort(gateway, "0"))
	if errors.Is(err, syscall.EADDRNOTAVAIL) {
		t.Skipf("a container on %s's default network reaches this host at %s, which is no address of this "+
			"host (%v), as under a rootless runtime or one in a virtual machine", rt, gateway, err)
	}
	if err != nil {
		t.Fatalf("listening at %s, where a container on %s's default network reaches this host: %v", gateway, rt,
			err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	probe := fmt.Sprintf(`const s = require("net").connect(%d, %q)
const unreached = (what) => { console.log(what); process.exitCode = %d; s.destroy() }
s.setTimeout(%d, () => unreached("no connection within %s"))
s.on("connect", () => s.destroy())
s.on("error", (e) => {
	if (["ECONNREFUSED", "EHOSTUNREACH", "ENETUNREACH"].includes(e.code)) unreached("answered " + e.code)
	else { console.error(e); process.exitCode = 1 }
})`, ln.Addr().(*net.TCPAddr).Port, gateway, probeUnreached, hostreach.RouteBound.Milliseconds(),
		hostreach.RouteBound)
	out, err := exec.CommandContext(t.Context(), rt, "run", "--rm", image, "node", "-e", probe).CombinedOutput()
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit) && exit.ExitCode() == probeUnreached:
		t.Skipf("a container on %s's default network cannot connect to %s, this host's address there (%s): "+
			"the host's firewall keeps it out, as Ubuntu's ufw does until allowed", rt, ln.Addr(),
			bytes.TrimSpace(out))
	case err != nil:
		t.Fatalf("probing %s, this host's address on %s's default network, from a container there: %v\n%s",
			ln.Addr(), rt, err, out)
	}
	return ln, listenerURL(ln)
}

// defaultGateway is the gateway of the default route in routes, read as
// /proc/net/route lists it: a header naming the columns, then a row a route,
// each address the hex of a number in the host's byte order, the default's
// destination and mask 00000000. A default route through no gateway is an
// error, never 0.0.0.0, which every address of this host would answer.
func defaultGateway(routes string) (string, error) {
	lines := strings.Split(routes, "\n")
	header := strings.Fields(lines[0])
	dst, gw, mask := slices.Index(header, "Destination"), slices.Index(header, "Gateway"), slices.Index(header, "Mask")
	if min(dst, gw, mask) < 0 {
		return "", fmt.Errorf("the container's routes begin %q, not /proc/net/route's header", lines[0])
	}
	for _, line := range lines[1:] {
		f := strings.Fields(line)
		if len(f) != len(header) || f[dst] != "00000000" || f[mask] != "00000000" {
			continue
		}
		n, err := strconv.ParseUint(f[gw], 16, 32)
		if err != nil {
			return "", fmt.Errorf("the default route's gateway %q is no address: %w", f[gw], err)
		}
		if n == 0 {
			return "", errors.New("the container's default route goes through no gateway")
		}
		ip := make(net.IP, net.IPv4len)
		binary.NativeEndian.PutUint32(ip, uint32(n))
		return ip.String(), nil
	}
	return "", errors.New("the container's routes hold no default route")
}

// TestTheDefaultGatewayIsReadAsTheKernelListsIt holds defaultGateway to
// /proc/net/route as the kernel writes it: a header naming the columns, a row
// a route, each address its four bytes read as a number in the host's byte
// order. No default route, one through no gateway, and text that is not the
// table are errors, never an address on which [gatewayListener] would skip the
// case for a reason the machine does not have. Mutations, each red: the
// gateway decoded big-endian; rows read at fixed columns with no header naming
// them; the mask not read; no default route answered with no error; a zero
// gateway taken.
func TestTheDefaultGatewayIsReadAsTheKernelListsIt(t *testing.T) {
	t.Parallel()
	// hex is addr as the table writes it: %08X of its bytes read as a number
	// in the host's order (net/ipv4/fib_trie.c, fib_route_seq_show).
	hex := func(addr string) string {
		return fmt.Sprintf("%08X", binary.NativeEndian.Uint32(net.ParseIP(addr).To4()))
	}
	const header = "Iface\tDestination\tGateway \tFlags\tRefCnt\tUse\tMetric\tMask\t\tMTU\tWindow\tIRTT\n"
	route := func(dst, gw, flags, mask string) string {
		return "eth0\t" + hex(dst) + "\t" + hex(gw) + "\t" + flags + "\t0\t0\t0\t" + hex(mask) + "\t0\t0\t0\n"
	}
	network := route("172.17.0.0", "0.0.0.0", "0001", "255.255.0.0")
	for _, c := range []struct {
		name, routes, want string
	}{
		{"docker0's gateway, after the header and the network's own route", header + network +
			route("0.0.0.0", "172.17.0.1", "0003", "0.0.0.0"), "172.17.0.1"},
		{"podman0's gateway", header + route("0.0.0.0", "10.88.0.1", "0003", "0.0.0.0"), "10.88.0.1"},
		{"no default route", header + network, ""},
		{"a default route through no gateway", header + route("0.0.0.0", "0.0.0.0", "0001", "0.0.0.0"), ""},
		{"a route to 0.0.0.0/8, which is no default", header + network +
			route("0.0.0.0", "172.17.0.1", "0003", "255.0.0.0"), ""},
		{"rows with no header above them", route("0.0.0.0", "172.17.0.1", "0003", "0.0.0.0"), ""},
	} {
		got, err := defaultGateway(c.routes)
		switch {
		case c.want == "" && err == nil:
			t.Errorf("%s: read gateway %q, want an error:\n%s", c.name, got, c.routes)
		case c.want != "" && (err != nil || got != c.want):
			t.Errorf("%s: read gateway %q (%v), want %s:\n%s", c.name, got, err, c.want, c.routes)
		}
	}
}

// personOf is the id of the person b is signed in as, which a request made for
// them names as its reader, as the dashboard names it.
func personOf(t *testing.T, n *node, b *browser) string {
	t.Helper()
	status, who := b.send(n, http.MethodGet, auth.PathAuthSession, nil)
	id, _ := who["person"].(string)
	if status != http.StatusOK || id == "" {
		t.Fatalf("GET %s answered %d naming nobody: %v", auth.PathAuthSession, status, who)
	}
	return id
}

// browsingRun waits for the seat's one run to be running a job other than
// after whose browser came up ready, failing at once on one withheld.
func (n *codingNode) browsingRun(t *testing.T, after string) sandbox.PendingRun {
	t.Helper()
	var run sandbox.PendingRun
	waitFor(t, "a job whose browser came up ready", func() bool {
		runs := n.activeRuns(t)
		if len(runs) != 1 || runs[0].LaunchID == after || runs[0].Launch.Browser == nil {
			return false
		}
		run = runs[0]
		if b := run.Launch.Browser; b.State == seatbrowser.EnsureWithheld {
			t.Fatalf("launch %s's browser was withheld: %+v", run.LaunchID, *b)
		}
		return run.Status == sandbox.StatusRunning
	}, n.diagnose)
	return run
}

// boardRow is turnID's row of the executors answer, as the dashboard reads it.
func (n *codingNode) boardRow(t *testing.T, turnID string) map[string]any {
	t.Helper()
	for _, row := range n.board(t) {
		if row["turn_id"] == turnID {
			return row
		}
	}
	t.Fatalf("the executors answer has no row for turn %s", turnID)
	return nil
}

// readsReadyWithoutThePage waits for the browser's state, as b's person asks
// it of the job of run, to read ready with its relay heard (a hub reads ready
// for its first RelaySilent unheard), and fails it for carrying a word of a
// page: a tab, a boot or a rev, a title or an address.
func readsReadyWithoutThePage(t *testing.T, n *node, b *browser, run sandbox.PendingRun) {
	t.Helper()
	target := "/executors/" + run.TurnID + "/browser?launch_id=" + run.LaunchID
	var raw []byte
	waitFor(t, "the browser's state to read ready, its relay heard", func() bool {
		var status int
		status, raw = b.sendRaw(n, http.MethodGet, target, "", nil)
		var st screen.Status
		return status == http.StatusOK && json.Unmarshal(raw, &st) == nil && st.Outcome == screen.OutcomeReady &&
			st.RelaySeen != nil
	}, func() string { return string(raw) })
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(raw, &keys); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"tabs", "boot", "rev"} {
		if _, ok := keys[key]; ok {
			t.Errorf("the browser's state carries %s: %s", key, raw)
		}
	}
	for _, word := range []string{standintest.BrowseFirstTitle, standintest.BrowseMovingTitle, "data:text/html"} {
		if bytes.Contains(raw, []byte(word)) {
			t.Errorf("the browser's state carries %q: %s", word, raw)
		}
	}
}

// boxHome is the host directory a container box under stateDir is handed as
// its home, bind-mounted: <state_dir>/boxes/<id>/home.
func boxHome(stateDir, id string) string { return filepath.Join(stateDir, "boxes", id, "home") }

// removeBoxes removes every container box under stateDir, as a case ends and
// before its node stops: a run the case left holding keeps its box, its browser
// and its bridge session alive, and the node's listener waits on that session
// as it closes. A box its run's end already reclaimed is no container.
func removeBoxes(ctx context.Context, rt, stateDir string) {
	entries, _ := os.ReadDir(filepath.Join(stateDir, "boxes"))
	for _, e := range entries {
		_ = exec.CommandContext(ctx, rt, "rm", "-f", sandbox.ContainerPrefix+e.Name()).Run()
	}
}

// releaseRun releases the browse run holding in the box whose home is home
// ([browseRelease]), writing the file it waits for from the host side.
func releaseRun(t *testing.T, home string) {
	t.Helper()
	file := filepath.Join(home, filepath.FromSlash(browseRelease))
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

// boxSupervisor is what a box's supervisor.json says of the supervisor: the
// boot it numbers states and frames under, and its pid.
type boxSupervisor struct {
	Boot string `json:"boot"`
	PID  int    `json:"pid"`
}

// supervisorIn reads the supervisor of the box whose home is home, from the
// host side.
func supervisorIn(t *testing.T, home string) boxSupervisor {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(boxhelper.Folder(home), "supervisor.json"))
	var s boxSupervisor
	if err == nil {
		err = json.Unmarshal(raw, &s)
	}
	if err != nil || s.Boot == "" || s.PID == 0 {
		t.Fatalf("the box's supervisor.json reads %+v (%v): %s", s, err, raw)
	}
	return s
}

// boxProcesses is every process of a container box as its runtime's top lists
// them, a line each, its header left out.
func boxProcesses(t *testing.T, rt, container string) []string {
	t.Helper()
	out, err := exec.CommandContext(t.Context(), rt, "top", container).CombinedOutput()
	if err != nil {
		t.Fatalf("%s top %s: %v: %s", rt, container, err, out)
	}
	return strings.Split(strings.TrimSpace(string(out)), "\n")[1:]
}

// boxRelays is every browser relay a container box runs.
func boxRelays(t *testing.T, rt, container string) []string {
	t.Helper()
	return slices.DeleteFunc(boxProcesses(t, rt, container), func(p string) bool {
		return !strings.Contains(p, "helper.mjs relay")
	})
}

// boxPaused reports whether the runtime holds a container box paused.
func boxPaused(t *testing.T, rt, container string) bool {
	t.Helper()
	out, err := exec.CommandContext(t.Context(), rt, "inspect", "--format", "{{.State.Paused}}", container).Output()
	return err == nil && strings.TrimSpace(string(out)) == "true"
}

// continuedRelay fails t unless the box runs one relay, on the continued
// session's wiring, which names run's job.
func continuedRelay(t *testing.T, rt, box, home string, run sandbox.PendingRun) {
	t.Helper()
	wiring := executor.Paths{Home: sandbox.DefaultHome}.BrowserRelayContinued()
	var relays []string
	waitFor(t, "the next job's relay", func() bool {
		relays = boxRelays(t, rt, box)
		return len(relays) == 1 && strings.Contains(relays[0], wiring)
	}, func() string { return strings.Join(relays, "\n") })
	raw, err := os.ReadFile(executor.Paths{Home: home}.BrowserRelayContinued())
	var named seatbrowser.RelayWiring
	if err == nil {
		err = json.Unmarshal(raw, &named)
	}
	if err != nil || named.Job != run.LaunchID {
		t.Errorf("the continued wiring names job %q (%v), want %s", named.Job, err, run.LaunchID)
	}
}

// watchesRecorded waits for the node's record of two watches of run's seat,
// each named by its session, of the launch sessions names: a start and an end,
// each naming the lead on her seat, the seat, the run and its job; the end
// how it ended, not_running.
func watchesRecorded(t *testing.T, n *node, run sandbox.PendingRun, sessions map[string]string) {
	t.Helper()
	var watched []*types.ExecutorBrowserWatched
	waitFor(t, "both watches' records", func() bool {
		watched = watchRecords(t, n)
		return len(watched) >= 2*len(sessions)
	}, func() string { return fmt.Sprintf("%+v", watched) })
	phases := map[string][]types.WatchPhase{}
	for _, w := range watched {
		launch, ok := sessions[w.Session]
		switch {
		case !ok:
			t.Errorf("a watch of session %s was recorded, which no stream opened: %+v", w.Session, *w)
			continue
		case w.ActorName != janeSeat || w.ActorKind != string(iam.ActorHuman) || w.Agent != run.AgentID ||
			w.AgentHandle != "swe" || w.RunTurnID != run.TurnID || w.LaunchID != launch:
			t.Errorf("a watch was recorded %+v, want the lead on %s watching swe's run %s, job %s", *w,
				janeSeat, run.TurnID, launch)
		case w.Phase == types.WatchEnded && w.EndedBy != types.WatchNotRunning:
			t.Errorf("a watch ended %s, want not_running: %+v", w.EndedBy, *w)
		}
		phases[w.Session] = append(phases[w.Session], w.Phase)
	}
	for session := range sessions {
		if got := phases[session]; !slices.Equal(got, []types.WatchPhase{types.WatchStarted, types.WatchEnded}) &&
			!slices.Equal(got, []types.WatchPhase{types.WatchEnded, types.WatchStarted}) {
			t.Errorf("session %s's watch was recorded %v, want once started and once ended", session, got)
		}
	}
}

// watchRecords is every record of a watch n's store holds.
func watchRecords(t *testing.T, n *node) []*types.ExecutorBrowserWatched {
	t.Helper()
	stored := n.engine.Backends().Store.Events()
	rows, err := stored.List(t.Context(), store.ListQuery{FloorAt: time.Now(), Type: types.ExecutorBrowserWatched{}.EventType(),
		Limit: 50})
	if err != nil {
		return nil
	}
	var out []*types.ExecutorBrowserWatched
	for _, row := range rows {
		full, err := stored.ByID(t.Context(), row.ID, time.Now())
		if err != nil {
			continue
		}
		var ev events.Event
		if json.Unmarshal(full.Payload, &ev) != nil {
			continue
		}
		if record, ok := events.DataAs[*types.ExecutorBrowserWatched](&ev); ok {
			out = append(out, record)
		}
	}
	return out
}

// streamHead is a stream record's head as its kind writes it (browserapi's
// package doc, "The records").
type streamHead struct {
	Kind          browserapi.StreamKind  `json:"kind"`
	Session       string                 `json:"session"`
	Frame         *seatbrowser.FrameMeta `json:"frame"`
	View          *screen.StreamView     `json:"view"`
	Reason        types.WatchEnd         `json:"reason"`
	Refusal       map[string]any         `json:"refusal"`
	RefusalStatus int                    `json:"refusal_status"`
}

// streamed is one record a stream carried: its head and its payload.
type streamed struct {
	head    streamHead
	payload []byte
}

// isKind holds for a record of kind.
func isKind(kind browserapi.StreamKind) func(streamed) bool {
	return func(r streamed) bool { return r.head.Kind == kind }
}

// watch is a person's stream of one job's browser as the case reads it: every
// record, in order, read on a goroutine of its own with the stream's own codec
// ([browserapi.ReadRecord]) until the stream ends or the case does.
type watch struct {
	header http.Header
	came   chan struct{}

	mu      sync.Mutex
	seen    []streamed
	stopped error
}

// watchOf opens the stream of run's job as the person b is signed in as, its
// request naming reader as the dashboard's does, failing t unless it starts.
func watchOf(t *testing.T, n *node, b *browser, reader string, run sandbox.PendingRun) *watch {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		n.server.URL+"/executors/"+run.TurnID+"/browser/frames?launch_id="+run.LaunchID, nil)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	for _, c := range b.jar() {
		req.AddCookie(c)
	}
	req.Header.Set(httpjson.ReaderHeader, reader)
	res, err := n.server.Client().Do(req)
	if err != nil {
		cancel()
		t.Fatalf("opening the stream of launch %s: %v", run.LaunchID, err)
	}
	if res.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(res.Body)
		_ = res.Body.Close()
		cancel()
		t.Fatalf("the stream of launch %s answered %d: %s", run.LaunchID, res.StatusCode, raw)
	}
	w := &watch{header: res.Header, came: make(chan struct{}, 1)}
	read := make(chan struct{})
	go func() {
		defer close(read)
		defer func() { _ = res.Body.Close() }()
		for {
			r, err := browserapi.ReadRecord(res.Body)
			var h streamHead
			if err == nil {
				err = json.Unmarshal(r.Head, &h)
			}
			w.mu.Lock()
			if err != nil {
				w.stopped = err
			} else {
				w.seen = append(w.seen, streamed{head: h, payload: r.Payload})
			}
			w.mu.Unlock()
			select {
			case w.came <- struct{}{}:
			default:
			}
			if err != nil {
				return
			}
		}
	}()
	t.Cleanup(func() {
		cancel()
		<-read
	})
	return w
}

// next is the first record from from on that match holds for, and its place,
// waited for within the suite's budget; the stream ending first fails t.
func (w *watch) next(t *testing.T, what string, from int, match func(streamed) bool) (streamed, int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), waitBudget)
	defer cancel()
	for i := from; ; {
		w.mu.Lock()
		seen, stopped := w.seen, w.stopped
		w.mu.Unlock()
		for ; i < len(seen); i++ {
			if match(seen[i]) {
				return seen[i], i
			}
		}
		if stopped != nil {
			t.Fatalf("the stream ended (%v) without %s, having carried %s", stopped, what, carried(seen))
		}
		select {
		case <-w.came:
		case <-ctx.Done():
			t.Fatalf("the stream did not carry %s within %s, having carried %s", what, waitBudget, carried(seen))
		}
	}
}

// numbered fails t unless everything the stream has carried is numbered under
// boot: each frame's seq past seq and the frame's before it, each view of a
// state its rev at least rev and the view's before it (a view changes with its
// watchers and check-in as well as its state). It answers the highest of each.
func (w *watch) numbered(t *testing.T, boot string, seq, rev int64) (int64, int64) {
	t.Helper()
	w.mu.Lock()
	seen := w.seen
	w.mu.Unlock()
	for _, r := range seen {
		switch f, v := r.head.Frame, r.head.View; {
		case f != nil && (f.Boot != boot || f.Seq <= seq):
			t.Errorf("frame %d of boot %s follows frame %d, want boot %s, each frame past the one before", f.Seq,
				f.Boot, seq, boot)
		case f != nil:
			seq = f.Seq
		case v != nil && v.Rev > 0 && (v.Boot != boot || v.Rev < rev):
			t.Errorf("a view of rev %d of boot %s follows rev %d, want boot %s and at least that rev", v.Rev,
				v.Boot, rev, boot)
		case v != nil && v.Rev > 0:
			rev = v.Rev
		}
	}
	return seq, rev
}

// carried says what records seen are, for a failure.
func carried(seen []streamed) string {
	kinds := make([]string, 0, len(seen))
	for _, r := range seen {
		switch {
		case r.head.View != nil:
			kinds = append(kinds, "view:"+string(r.head.View.Outcome))
		case r.head.Kind == browserapi.KindEnd:
			kinds = append(kinds, "end:"+string(r.head.Reason))
		default:
			kinds = append(kinds, string(r.head.Kind))
		}
	}
	return fmt.Sprintf("%d records %v", len(seen), kinds)
}

// The points of a frame [frameShows] reads: a corner, which the moving page
// leaves its colour, and the centre.
func corner(b image.Rectangle) image.Point { return b.Min.Add(image.Pt(8, 8)) }

func centre(b image.Rectangle) image.Point {
	return image.Pt(b.Min.X+b.Dx()/2, b.Min.Y+b.Dy()/2)
}

// frameShows reports whether a frame's JPEG, decoded in the test alone, is c at
// the point at picks.
func frameShows(t *testing.T, jpg []byte, c standintest.Colour, at func(image.Rectangle) image.Point) bool {
	t.Helper()
	img, err := jpeg.Decode(bytes.NewReader(jpg))
	if err != nil {
		t.Fatalf("a frame does not decode as a JPEG: %v", err)
	}
	r, g, b, _ := img.At(at(img.Bounds()).X, at(img.Bounds()).Y).RGBA()
	near := func(got uint32, want uint8) bool { return int(got>>8)+40 >= int(want) && int(want)+40 >= int(got>>8) }
	return near(r, c.R) && near(g, c.G) && near(b, c.B)
}
