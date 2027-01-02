package nodeprogram_test

import (
	"crypto/sha256"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/nodejoin"
	"github.com/crewlet/crewlet/internal/nodeprogram"
	"github.com/crewlet/crewlet/internal/prereqtest"
)

// THE SCRIPT IS RUN HERE AS A NEW SERVER RUNS IT, under each shell that may be one's /bin/sh, on a machine that is a directory: what it asks of the
// system (who it is, systemd, a user's making) is answered by [standIns], and everything else is this machine's own. The program that it gets is
// this test's binary, which passes for `crewlet`.

// standIns is every command of the system's that the script is given here, each a link to this one. Each says in the file calls that it was asked, and
// as whom.
const standIns = `#!/bin/sh
name=${0##*/}
printf '%s%s\n' "${RUNAS-}" "$name $*" >>"$MACHINE/calls"
have() { [ -e "$MACHINE/$1" ]; }
case $name in
chmod | mkdir | mv)
	PATH=$REAL
	export PATH
	exec "$name" "$@"
	;;
curl)
	while [ $# -gt 1 ]; do
		if [ "$1" = -o ] || [ "$1" = -fsSo ]; then out=$2; shift; fi
		shift
	done
	if [ -s "$MACHINE/refusals" ]; then
		sed 1d "$MACHINE/refusals" >"$MACHINE/left"
		cat "$MACHINE/left" >"$MACHINE/refusals"
		exit 22
	fi
	cat "$MACHINE/served/${1##*/}" >"$out"
	;;
getent) printf 'crewlet:x:999:999:Crewlet:%s:/bin/sh\n' "$ROOTED/var/lib/crewlet" ;;
id)
	case $1 in
	-u) if have root; then echo 0; else echo 1000; fi ;;
	-un) echo ada ;;
	*) have a-user-crewlet ;;
	esac
	;;
install)
	PATH=$REAL
	export PATH
	shift 7
	exec mkdir -p "$@"
	;;
loginctl) ! have no-lingering ;;
runuser)
	shift 3
	RUNAS='as crewlet: '
	export RUNAS
	exec "$@"
	;;
sleep) ;;
systemctl)
	if [ "$1" = --user ]; then shift; fi
	case $1 in
	show-environment) ! have no-systemd-of-its-own ;;
	start | restart) have never-up || : >"$STARTED" ;;
	esac
	;;
uname) if [ "$1" = -s ]; then cat "$MACHINE/system"; else cat "$MACHINE/processor"; fi ;;
useradd) : >"$MACHINE/a-user-crewlet" ;;
esac
`

var standInNames = []string{"chmod", "curl", "getent", "id", "install", "loginctl", "mkdir", "mv", "restorecon", "runuser", "sleep", "systemctl", "uname", "useradd"}

// standInDir is where they are, written before any test starts a process: one that is being started can hold a file open that is written then, and
// nothing runs such a file.
var standInDir string

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && (os.Args[1] == "join" || os.Args[1] == "run") {
		os.Exit(passForCrewlet(os.Args[1:]))
	}
	os.Exit(withStandIns(m.Run))
}

func withStandIns(run func() int) int {
	dir, err := os.MkdirTemp("", "standins-")
	if err != nil {
		panic(err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	all := filepath.Join(dir, "all")
	if err = os.WriteFile(all, []byte(standIns), 0o700); err != nil { //nolint:gosec // run by these tests alone
		panic(err)
	}
	standInDir = filepath.Join(dir, "bin")
	if err = os.Mkdir(standInDir, 0o700); err != nil {
		panic(err)
	}
	for _, name := range standInNames {
		if err = os.Symlink(all, filepath.Join(standInDir, name)); err != nil {
			panic(err)
		}
	}
	return run()
}

// passForCrewlet is `crewlet` as the script runs it: it says what it was asked, and where that is to join, leaves the settings.
func passForCrewlet(args []string) int {
	machine := os.Getenv("MACHINE")
	calls, err := os.OpenFile(filepath.Join(machine, "calls"), os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0o600)
	if err != nil {
		panic(err)
	}
	_, _ = fmt.Fprintf(calls, "%screwlet %s\n", os.Getenv("RUNAS"), strings.Join(args, " "))
	_ = calls.Close()
	if _, err := os.Stat(filepath.Join(machine, "turned-away")); err == nil {
		_, _ = fmt.Fprintln(os.Stderr, "crewlet: this machine was turned away")
		return 1
	}
	if args[0] == "run" {
		return 0
	}
	dir := args[slices.Index(args, "-dir")+1]
	if err := os.WriteFile(filepath.Join(dir, "crewlet.yaml"), []byte(nodejoin.SettingsMark+"\nnode:\n"), 0o600); err != nil {
		panic(err)
	}
	return 0
}

// standInsFirst has a shell that runs its own mkdir or id before any on PATH, as Ubuntu's busybox does, run the
// stand-ins all the same: a function comes before either.
func standInsFirst() string {
	var b strings.Builder
	for _, name := range standInNames {
		fmt.Fprintf(&b, "%s() { '%s' \"$@\"; }\n", name, filepath.Join(standInDir, name))
	}
	return b.String()
}

// shells is each that a server may have as /bin/sh.
func shells(t *testing.T) map[string][]string {
	t.Helper()
	out := map[string][]string{}
	for _, name := range []string{"dash", "bash", "mksh", "busybox"} {
		out[name] = []string{prereqtest.OnPath(t, name, "a server may run the script under it", "install "+name+", as ci.yml does")}
	}
	out["busybox"] = append(out["busybox"], "sh")
	return out
}

const (
	address = "https://crewlet.example.com"
	code    = "7k3m9qxv-0123456789abcdefghjkmnpqrs"
)

// newServer is a machine that the script is run on.
type newServer struct {
	// root is what its absolute paths stand below, machine what the stand-ins go by, and home that of who runs the script.
	root, machine, home string
	shell               []string
	programs            *nodeprogram.Programs
	script              string
	env                 []string
}

// aServer is one of the kind that the programs are for, on which an ordinary user runs the script under shell.
func aServer(t *testing.T, shell []string) *newServer {
	t.Helper()
	root := t.TempDir()
	s := &newServer{root: root, machine: filepath.Join(root, "machine"), home: filepath.Join(root, "home/ada"), shell: shell}
	for _, dir := range []string{"machine/served", "home/ada", "run/systemd/system", "etc/systemd/system", "var/lib/systemd/linger"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o750); err != nil {
			t.Fatal(err)
		}
	}
	s.gets(t, "the helper of this release")
	s.has(t, "system", "Linux\n")
	s.has(t, "processor", s.programs.Machine+"\n")
	return s
}

// gets makes the company's server give this test's binary, with a note helper that holds helper beside it.
func (s *newServer) gets(t *testing.T, helper string) {
	t.Helper()
	s.getsOf(t, nodeprogram.Self, helper)
}

// getsNext is gets for another release: the same program, and a word at its end.
func (s *newServer) getsNext(t *testing.T) {
	t.Helper()
	is, err := os.ReadFile(nodeprogram.Self)
	if err != nil {
		t.Fatal(err)
	}
	next := filepath.Join(t.TempDir(), "crewlet")
	if err = os.WriteFile(next, append(is, "the next release"...), 0o600); err != nil {
		t.Fatal(err)
	}
	s.getsOf(t, next, "the helper of the next release")
}

func (s *newServer) getsOf(t *testing.T, self, helper string) {
	t.Helper()
	beside := filepath.Join(t.TempDir(), "notehelper-linux-amd64")
	if err := os.WriteFile(beside, []byte(helper), 0o600); err != nil {
		t.Fatal(err)
	}
	programs, err := nodeprogram.Open(self, beside)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(programs.Close)
	s.programs, s.script = programs, programs.Script(address)
	for _, sum := range sumsIn(t, s.script) {
		from, _, err := programs.Program(sum)
		if err != nil {
			t.Fatal(err)
		}
		served, err := io.ReadAll(from)
		if err != nil {
			t.Fatal(err)
		}
		s.has(t, "served/"+sum, string(served))
	}
}

// sumsIn is the sum of every program that script gets.
func sumsIn(t *testing.T, script string) (sums []string) {
	t.Helper()
	_, rest, _ := strings.Cut(script, "\nprograms='")
	list, _, found := strings.Cut(rest, "'\n")
	if !found {
		t.Fatalf("the script names no programs:\n%s", script)
	}
	for line := range strings.Lines(list) {
		sums = append(sums, strings.Fields(line)[1])
	}
	return sums
}

// has gives the machine the file name, which the stand-ins go by.
func (s *newServer) has(t *testing.T, name, text string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(s.machine, name), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

// dir is where the server's directory is.
func (s *newServer) dir() string {
	if _, err := os.Stat(filepath.Join(s.machine, "root")); err == nil {
		return filepath.Join(s.root, "var/lib/crewlet")
	}
	return filepath.Join(s.home, "crewlet")
}

// bin is where its programs are.
func (s *newServer) bin() string {
	if s.dir() == filepath.Join(s.home, "crewlet") {
		return filepath.Join(s.dir(), "bin")
	}
	return filepath.Join(s.root, "opt/crewlet/bin")
}

// runs runs the script with args, and is what it said, what it asked of the system meanwhile, and whether it ended well.
func (s *newServer) runs(t *testing.T, args ...string) (said string, calls []string, well bool) {
	t.Helper()
	// THE MACHINE IS A DIRECTORY, so what the script names by its whole path is below that.
	here := strings.NewReplacer("/var/lib/", s.root+"/var/lib/", "/etc/systemd/", s.root+"/etc/systemd/", "/run/systemd/", s.root+"/run/systemd/",
		"/opt/", s.root+"/opt/")
	return s.pastes(t, here.Replace(s.script), args...)
}

func (s *newServer) pastes(t *testing.T, script string, args ...string) (said string, calls []string, well bool) {
	t.Helper()
	if err := os.RemoveAll(filepath.Join(s.machine, "calls")); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), s.shell[0], append(append(slices.Clone(s.shell[1:]), "-s", "--"), args...)...) //nolint:gosec // a shell of this machine's
	if filepath.Base(s.shell[0]) == "busybox" {
		script = standInsFirst() + script
	}
	own := os.Getenv("PATH")
	cmd.Env = append([]string{"PATH=" + standInDir + ":" + own, "REAL=" + own, "HOME=" + s.home, "MACHINE=" + s.machine, "ROOTED=" + s.root,
		"STARTED=" + filepath.Join(s.dir(), "node.db.started")}, s.env...)
	cmd.Stdin, cmd.Dir = strings.NewReader(script), s.root
	out, err := cmd.CombinedOutput()
	raw, readErr := os.ReadFile(filepath.Join(s.machine, "calls"))
	if readErr != nil && !os.IsNotExist(readErr) {
		t.Fatal(readErr)
	}
	short := strings.NewReplacer(s.root, "")
	for line := range strings.Lines(short.Replace(string(raw))) {
		if line = strings.TrimSuffix(line, "\n"); !strings.HasPrefix(line, "id ") && !strings.HasPrefix(line, "uname ") {
			calls = append(calls, line)
		}
	}
	return short.Replace(string(out)), calls, err == nil
}

// each runs test on a new server under every shell.
func each(t *testing.T, test func(t *testing.T, s *newServer)) {
	t.Helper()
	all := shells(t)
	for _, name := range slices.Sorted(maps.Keys(all)) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			test(t, aServer(t, all[name]))
		})
	}
}

// unit is what the script wrote for systemd at path, with this test's own PATH left out of it.
func (s *newServer) unit(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(s.root, path))
	if err != nil {
		t.Fatal(err)
	}
	return strings.NewReplacer(s.root, "", standInDir+":"+os.Getenv("PATH"), "$PATH").Replace(string(raw))
}

// AN ORDINARY USER'S LINE MAKES A SERVER OUT OF A MACHINE: what it needs is in one directory of theirs, it has joined, and systemd runs it for them,
// also once they have signed out. Nothing asks for root.
//
// Mutations, each red: leave the lingering out; start it for the system; write no unit; leave out the PATH that this was run with.
func TestALineMakesAServerOfAMachine(t *testing.T) {
	t.Parallel()
	each(t, func(t *testing.T, s *newServer) {
		s.env = []string{"HTTPS_PROXY=http://proxy.example.com:3128/?a=50%", "no_proxy=10.0.0.0/8", "NOT_A_PROXY=1"}
		said, calls, well := s.runs(t, code)
		if !well || !strings.Contains(said, "Crewlet runs on this machine now, and starts with it.") {
			t.Fatalf("it ended well: %t, and said:\n%s", well, said)
		}
		sums := sumsIn(t, s.script)
		want := []string{
			"mkdir -p /home/ada/crewlet",
			"mkdir -p /home/ada/crewlet/bin",
			"curl -fsS --compressed -o /home/ada/crewlet/bin/crewlet.new " + address + "/fleet/join/7k3m9qxv/programs/" + sums[0],
			"chmod 755 /home/ada/crewlet/bin/crewlet.new",
			"mv -f /home/ada/crewlet/bin/crewlet.new /home/ada/crewlet/bin/crewlet",
			"curl -fsS --compressed -o /home/ada/crewlet/bin/notehelper-linux-amd64.new " + address + "/fleet/join/7k3m9qxv/programs/" + sums[1],
			"chmod 755 /home/ada/crewlet/bin/notehelper-linux-amd64.new",
			"mv -f /home/ada/crewlet/bin/notehelper-linux-amd64.new /home/ada/crewlet/bin/notehelper-linux-amd64",
			"crewlet join " + address + " " + code + " -dir /home/ada/crewlet -installed",
			"loginctl enable-linger ada",
			"systemctl --user show-environment",
			"mkdir -p /home/ada/.config/systemd/user",
			"systemctl --user daemon-reload",
			"systemctl --user enable --quiet crewlet.service",
			"systemctl --user restart crewlet.service",
		}
		if !slices.Equal(calls, want) {
			t.Errorf("it asked\n%s\nwant\n%s", strings.Join(calls, "\n"), strings.Join(want, "\n"))
		}
		const unit = `# Written by Crewlet's script as this server joined: https://docs.crewlet.com/engine/latest/guides/adding-a-server/
[Unit]
Description=Crewlet
StartLimitIntervalSec=0


[Service]

Environment="PATH=/home/ada/.local/bin:$PATH"
Environment="HTTPS_PROXY=http://proxy.example.com:3128/?a=50%%"
Environment="no_proxy=10.0.0.0/8"
ExecStart="/home/ada/crewlet/bin/crewlet" run "/home/ada/crewlet/crewlet.yaml"
Restart=on-failure
RestartSec=5
KillMode=mixed
TimeoutStopSec=450
OOMPolicy=continue

[Install]
WantedBy=default.target
`
		if got := s.unit(t, "home/ada/.config/systemd/user/crewlet.service"); !sameLines(got, unit) {
			t.Errorf("the unit is\n%s\nwant\n%s", got, unit)
		}
	})
}

// sameLines compares two units, whose proxies stand in whatever order the environment had.
func sameLines(got, want string) bool {
	return slices.Equal(slices.Sorted(strings.Lines(got)), slices.Sorted(strings.Lines(want)))
}

// AS ROOT NOTHING OF CREWLET'S RUNS AS ROOT. A user is made for it, everything in the directory is done as that user, and root does no more than tell
// systemd: what belongs to that user is an agent's to change, and root would run it.
//
// Mutations, each red: get a program as root; join as root; run the unit without a user; make the user again each time; leave the programs with
// the data; leave them without their label; make their directory as root, which follows a link that the user put there.
func TestAsRootCrewletGetsAUserOfItsOwn(t *testing.T) {
	t.Parallel()
	each(t, func(t *testing.T, s *newServer) {
		s.has(t, "root", "")
		s.home = filepath.Join(s.root, "root")
		said, calls, well := s.runs(t, code)
		if !well {
			t.Fatalf("it ended with:\n%s", said)
		}
		asRoot := func(calls []string) []string {
			return slices.DeleteFunc(slices.Clone(calls), func(c string) bool {
				return strings.HasPrefix(c, "as crewlet: ") || strings.HasPrefix(c, "runuser -u crewlet -- env HOME=/var/lib/crewlet ")
			})
		}
		want := []string{
			"useradd --comment Crewlet --home-dir /var/lib/crewlet --no-create-home --user-group --shell /bin/sh crewlet",
			"install -d -o crewlet -g crewlet -m 750 /var/lib/crewlet",
			"install -d -o crewlet -g crewlet -m 755 /opt/crewlet",
			"getent passwd crewlet",
			"restorecon /opt/crewlet/bin",
			"systemctl daemon-reload",
			"systemctl enable --quiet crewlet.service",
			"systemctl restart crewlet.service",
		}
		if got := asRoot(calls); !slices.Equal(got, want) {
			t.Errorf("as root it asked\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
		if join := "as crewlet: crewlet join " + address + " " + code + " -dir /var/lib/crewlet -installed"; !slices.Contains(calls, join) {
			t.Errorf("it asked\n%s\nwant among it %s", strings.Join(calls, "\n"), join)
		}
		unit := s.unit(t, "etc/systemd/system/crewlet.service")
		for _, line := range []string{"User=crewlet", "WantedBy=multi-user.target", "After=network-online.target",
			`ExecStart="/opt/crewlet/bin/crewlet" run "/var/lib/crewlet/crewlet.yaml"`, `Environment="PATH=/var/lib/crewlet/.local/bin:$PATH"`} {
			if !strings.Contains(unit, "\n"+line+"\n") {
				t.Errorf("the unit is without %s:\n%s", line, unit)
			}
		}

		for _, name := range []string{"crewlet", "notehelper-linux-amd64"} {
			if _, err := os.Stat(filepath.Join(s.bin(), name)); err != nil {
				t.Errorf("the program %s isn't where systemd may start it: %v", name, err)
			}
		}

		want = append(want[1:len(want)-1:len(want)-1], "systemctl start crewlet.service")
		if said, calls, well = s.runs(t, code); !well || !slices.Equal(asRoot(calls), want) {
			t.Errorf("run again it ended well: %t, asked as root\n%s\nand said\n%s", well, strings.Join(asRoot(calls), "\n"), said)
		}
	})
}

// RUN AGAIN IT DOES WHAT IS LEFT. A server that has everything is only started, and one whose company runs another release by now gets that and is
// started over. Neither joins again.
//
// Mutations, each red: get every program each time; join each time; only start a server whose program changed, or what systemd is told of it.
func TestTheLineRunAgainDoesWhatIsLeft(t *testing.T) {
	t.Parallel()
	each(t, func(t *testing.T, s *newServer) {
		if said, _, well := s.runs(t, code); !well {
			t.Fatalf("it ended with:\n%s", said)
		}
		did := func(calls []string) (out []string) {
			for _, call := range calls {
				if words := strings.Fields(call); words[0] == "curl" || words[0] == "crewlet" || strings.HasSuffix(call, "start crewlet.service") {
					out = append(out, words[0]+" "+words[len(words)-2])
				}
			}
			return out
		}
		said, calls, well := s.runs(t, code)
		if got := did(calls); !well || !slices.Equal(got, []string{"systemctl start"}) {
			t.Errorf("with everything there it did %q, want it only started\n%s", got, said)
		}
		// SO IS ONE THAT FINDS ITS AGENTS' TOOLS ELSEWHERE NOW.
		s.env = []string{"https_proxy=http://proxy.example.com:3128"}
		said, calls, well = s.runs(t, code)
		if got := did(calls); !well || !slices.Equal(got, []string{"systemctl restart"}) {
			t.Errorf("behind a proxy since it did %q, want it started over\n%s", got, said)
		}
		s.gets(t, "the helper of the next release")
		said, calls, well = s.runs(t, code)
		if got := did(calls); !well || !slices.Equal(got, []string{"curl " + s.bin()[len(s.root):] + "/notehelper-linux-amd64.new", "systemctl restart"}) {
			t.Errorf("of a new release it did %q, want it to get what changed, and start over\n%s", got, said)
		}
		if got, err := os.ReadFile(filepath.Join(s.bin(), "notehelper-linux-amd64")); err != nil || string(got) != "the helper of the next release" {
			t.Errorf("the helper holds %q (%v), want that of the next release", got, err)
		}
	})
}

// A RELEASE THAT DOES NOT START WITH THIS SERVER'S SETTINGS TAKES NO PLACE: the server goes on with the one it has, and whoever ran the line reads
// why. One that does is put there, and the server started over. It is asked as the user that is to run it.
//
// Mutations, each red: put it there unasked; ask it once it is there; ask it as root; keep to oneself what it said.
func TestAReleaseThatWouldNotStartTakesNoPlace(t *testing.T) {
	t.Parallel()
	for name, root := range map[string]bool{"an ordinary user's": false, "root's": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			each(t, func(t *testing.T, s *newServer) {
				as, held := "", "/home/ada/crewlet"
				if root {
					s.has(t, "root", "")
					s.home, as, held = filepath.Join(s.root, "root"), "as crewlet: ", "/var/lib/crewlet"
				}
				if said, _, well := s.runs(t, code); !well {
					t.Fatalf("it ended with:\n%s", said)
				}
				before := s.holds(t)
				s.getsNext(t)
				asks := as + "crewlet run " + held + "/crewlet.yaml -check"
				s.has(t, "turned-away", "")
				said, calls, well := s.runs(t, code)
				if well || !strings.Contains(said, "crewlet: this machine was turned away\n") || !strings.Contains(said, "goes on with the one that it has") {
					t.Errorf("it ended well: %t, and said\n%s\nwant what the new release said, and what follows of it", well, said)
				}
				if !slices.Contains(calls, asks) || slices.ContainsFunc(calls, func(c string) bool { return strings.HasPrefix(c, "systemctl ") }) {
					t.Errorf("it asked\n%s\nwant %s among it, and nothing of systemd", strings.Join(calls, "\n"), asks)
				}
				if got := s.holds(t); got != before {
					t.Error("the server has another program than before")
				}
				if err := os.Remove(filepath.Join(s.machine, "turned-away")); err != nil {
					t.Fatal(err)
				}
				said, calls, well = s.runs(t, code)
				if !well || !slices.Contains(calls, asks) || !strings.HasSuffix(strings.Join(calls, "\n"), "restart crewlet.service") {
					t.Errorf("of one that starts it ended well: %t, and asked\n%s\nwant %s among it, and a restart at the end\n%s", well, strings.Join(calls, "\n"),
						asks, said)
				}
				if got := s.holds(t); got == before {
					t.Error("the server has the program from before, want the next release's")
				}
			})
		})
	}
}

// holds is the sum of the server's program.
func (s *newServer) holds(t *testing.T) string {
	t.Helper()
	is, err := os.ReadFile(filepath.Join(s.bin(), "crewlet"))
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%x", sha256.Sum256(is))
}

// WHAT CANNOT BECOME A SERVER IS LEFT AS IT WAS, and told why.
//
// Mutations, each red: take a machine of another processor; take one without the C library; take the place of a node that is there already.
func TestAMachineThatCannotJoinIsLeftAsItWas(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		args []string
		with func(t *testing.T, s *newServer)
		want string
	}{
		"no code":           {nil, nil, "The code is missing."},
		"half a code":       {[]string{"7k3m9qxv-"}, nil, "The code is missing."},
		"something else":    {[]string{"$(touch gone)-a"}, nil, "The code is missing."},
		"another system":    {[]string{code}, func(t *testing.T, s *newServer) { s.has(t, "system", "Darwin\n") }, "this machine is Darwin on"},
		"another processor": {[]string{code}, func(t *testing.T, s *newServer) { s.has(t, "processor", "riscv64\n") }, "this machine is Linux on riscv64"},
		"without the C library": {[]string{code}, func(t *testing.T, s *newServer) {
			s.script = replaced(t, s.script, "\nloader=", "\nloader=/nowhere")
		}, "Crewlet needs a Linux with glibc"},
		"another node's settings": {[]string{code}, func(t *testing.T, s *newServer) {
			s.writes(t, "home/ada/crewlet/crewlet.yaml", "node:\n  id: core-1\n")
		}, "This machine has Crewlet already, with settings of its own in /home/ada/crewlet/crewlet.yaml."},
		"another node's unit": {[]string{code}, func(t *testing.T, s *newServer) {
			s.writes(t, "home/ada/.config/systemd/user/crewlet.service", "[Service]\nExecStart=/usr/local/bin/crewlet run\n")
		}, "This machine has Crewlet already: /home/ada/.config/systemd/user/crewlet.service isn't from here."},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			each(t, func(t *testing.T, s *newServer) {
				if tc.with != nil {
					tc.with(t, s)
				}
				said, calls, well := s.runs(t, tc.args...)
				if well || !strings.Contains(said, tc.want) {
					t.Errorf("it ended well: %t, and said\n%s\nwant it to say %q", well, said, tc.want)
				}
				if slices.ContainsFunc(calls, func(c string) bool { return !strings.HasPrefix(c, "mkdir -p /home/ada/crewlet") }) {
					t.Errorf("it asked\n%s\nwant nothing done", strings.Join(calls, "\n"))
				}
			})
		})
	}
}

// writes writes the file at path of the machine.
func (s *newServer) writes(t *testing.T, path, text string) {
	t.Helper()
	path = filepath.Join(s.root, path)
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

// replaced is text with what follows after on its line replaced by with.
func replaced(t *testing.T, text, after, with string) string {
	t.Helper()
	before, rest, found := strings.Cut(text, after)
	if !found {
		t.Fatalf("there is no %q in it", after)
	}
	_, rest, _ = strings.Cut(rest, "\n")
	return before + with + "\n" + rest
}

// ONLY WHAT THE COMPANY'S SERVER RUNS IS RUN HERE. What came otherwise is never put in place, and a server of another release, which has no such
// program, is asked again, as the next may be the one that has it.
//
// Mutations, each red: run what came whatever its sum; give up at the first refusal; ask for ever.
func TestOnlyWhatTheCompanyRunsIsRun(t *testing.T) {
	t.Parallel()
	t.Run("changed on its way", func(t *testing.T) {
		t.Parallel()
		each(t, func(t *testing.T, s *newServer) {
			s.has(t, "served/"+sumsIn(t, s.script)[0], "somebody else's program")
			said, calls, well := s.runs(t, code)
			if well || !strings.Contains(said, "isn't what the company's server runs") {
				t.Errorf("it ended well: %t, and said\n%s", well, said)
			}
			if _, err := os.Stat(filepath.Join(s.bin(), "crewlet")); !os.IsNotExist(err) {
				t.Errorf("the program is in its place (%v), after\n%s", err, strings.Join(calls, "\n"))
			}
		})
	})
	t.Run("another release", func(t *testing.T) {
		t.Parallel()
		each(t, func(t *testing.T, s *newServer) {
			s.has(t, "refusals", strings.Repeat("no\n", 3))
			if said, _, well := s.runs(t, code); !well {
				t.Errorf("after three servers without it, it ended with\n%s", said)
			}
			s.gets(t, "the helper of a release that no server has any more")
			s.has(t, "refusals", strings.Repeat("no\n", 50))
			said, calls, well := s.runs(t, code)
			asked := len(slices.DeleteFunc(calls, func(c string) bool { return !strings.HasPrefix(c, "curl ") }))
			if well || asked != 10 || !strings.Contains(said, "didn't give this machine the program notehelper-linux-amd64. Get another line") {
				t.Errorf("it ended well: %t, after %d tries, and said\n%s", well, asked, said)
			}
		})
	})
}

// IT SAYS THAT CREWLET RUNS ONLY WHERE IT DOES, and else what is left for somebody to do.
//
// Mutations, each red: say so before it is up; keep quiet about the lingering; end well where nothing starts it.
func TestItSaysWhatIsLeftToDo(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		has, want string
	}{
		"turned away":             {"turned-away", "crewlet: this machine was turned away"},
		"never up":                {"never-up", "Crewlet has been started, and isn't up yet. See why with: journalctl --user -u crewlet"},
		"stops with its user":     {"no-lingering", "Crewlet runs, and stops once you sign out"},
		"no systemd for its user": {"no-systemd-of-its-own", "Start Crewlet with: /home/ada/crewlet/bin/crewlet run /home/ada/crewlet/crewlet.yaml"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			each(t, func(t *testing.T, s *newServer) {
				s.has(t, tc.has, "")
				if said, calls, well := s.runs(t, code); well || !strings.Contains(said, tc.want) || strings.Contains(said, "starts with it") {
					t.Errorf("it ended well: %t, and said\n%s\nwant it to say %q, after\n%s", well, said, tc.want, strings.Join(calls, "\n"))
				}
			})
		})
	}
	t.Run("without systemd", func(t *testing.T) {
		t.Parallel()
		each(t, func(t *testing.T, s *newServer) {
			if err := os.Remove(filepath.Join(s.root, "run/systemd/system")); err != nil {
				t.Fatal(err)
			}
			said, calls, well := s.runs(t, code)
			if well || !strings.Contains(said, "it runs without systemd. Start Crewlet with: /home/ada/crewlet/bin/crewlet run") ||
				!slices.ContainsFunc(calls, func(c string) bool { return strings.HasPrefix(c, "crewlet join ") }) {
				t.Errorf("it ended well: %t, asked\n%s\nand said\n%s", well, strings.Join(calls, "\n"), said)
			}
		})
	})
	t.Run("where an administrator let it linger", func(t *testing.T) {
		t.Parallel()
		each(t, func(t *testing.T, s *newServer) {
			s.has(t, "no-lingering", "")
			s.writes(t, "var/lib/systemd/linger/ada", "")
			if said, _, well := s.runs(t, code); !well || !strings.Contains(said, "starts with it") {
				t.Errorf("it ended well: %t, and said\n%s", well, said)
			}
		})
	})
}

// A SCRIPT THAT CAME IN PART DOES NOTHING, since a shell runs what it has read of it by then.
func TestHalfAScriptDoesNothing(t *testing.T) {
	t.Parallel()
	s := aServer(t, shells(t)["dash"])
	whole := strings.LastIndex(s.script, "main \"$@\"")
	for at, line := range slices.Collect(strings.Lines(s.script)) {
		if at%7 != 0 {
			continue
		}
		if part := s.script[:strings.Index(s.script, line)+len(line)/2]; len(part) < whole {
			if _, calls, _ := s.pastes(t, part, code); len(calls) != 0 {
				t.Fatalf("with %d of its %d bytes it asked\n%s", len(part), len(s.script), strings.Join(calls, "\n"))
			}
		}
	}
}

// OVER HTTP THE LINE KNOWS THE SCRIPT, so that whoever stands in between has nothing of theirs run.
//
// Mutations, each red: leave the sum out; run the script whatever its sum.
func TestALineOverHTTPRunsNoOtherScript(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		instead string
		want    bool
	}{"the company's": {"", true}, "somebody else's": {"echo theirs\n", false}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			each(t, func(t *testing.T, s *newServer) {
				const plain = "http://10.0.0.4:8000"
				s.has(t, "served/join.sh", s.programs.Script(plain))
				if tc.instead != "" {
					s.has(t, "served/join.sh", tc.instead)
				}
				// The script says that the code is missing, which is enough to tell that it ran.
				line := strings.TrimSuffix(s.programs.Line(plain, code), " "+code)
				said, calls, _ := s.pastes(t, line)
				if !slices.Equal(calls, []string{"curl -fsSo join.sh " + plain + "/join.sh"}) {
					t.Errorf("the line %s asked\n%s", line, strings.Join(calls, "\n"))
				}
				if got := strings.Contains(said, "The code is missing."); got != tc.want || strings.Contains(said, "theirs") {
					t.Errorf("the script ran: %t, want %t; it said\n%s", got, tc.want, said)
				}
			})
		})
	}
}
