package executor

import (
	"context"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/mcphttp"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// THE COMPANY'S MCP SERVERS OF A RUN whose harness reads its servers from a
// settings file in the box's home (Codex, Grok Build, Kimi Code, Muse Code).
// That file is a person's: the run's entry there names a program, and what the
// company set for the server is in the run's own files, closed to others and
// cleared with them: a script that starts a command with its
// variables, or for an address the file the note helper reaches it by
// (internal/mcphttp). The engine's own servers stay addresses, which the
// harness's guard compares. Pi is handed its servers in a file of the run's own,
// and has the helper reach only one its own client would drop ([silentAnswer]).

// MCPServers is the directory of the run's own files for the company's MCP servers.
func (p Paths) MCPServers() string { return p.WorkDir() + "/mcp-servers" }

// mcpNetwork is how the harness reaches the network, as its script had it: a
// NAME=value a line (internal/notehelper's readNetwork).
func (p Paths) mcpNetwork() string { return p.MCPServers() + "/network" }

// mcpMissing is the servers the harness said it started without, a name a line,
// and behind a tab the seconds it gave the server, where they are known. OF THE
// RUN'S START ALONE: a server the run had and lost is none it went without.
func (p Paths) mcpMissing() string { return p.MCPServers() + "/missing" }

// mcpServerFile is the run's own file for the server name.
func (p Paths) mcpServerFile(name string) string {
	return p.MCPServers() + "/mcp-" + url.PathEscape(name)
}

// mcpServerPid is where [pidScript] leaves the process id of the server name.
func (p Paths) mcpServerPid(name string) string { return p.mcpServerFile(name) + ".pid" }

// mcpStart is where a run keeps [pidScript].
func (p Paths) mcpStart() string { return p.MCPServers() + "/start" }

// pidScript starts a server's command, its second argument on, leaving its
// process id in the file its first names, for a harness that does not say when a
// command is over. IN ITS PLACE (exec), so the id is the command's own and a stop
// reaches it.
//
// NO VARIABLE OF ITS OWN, which would replace the server's of that name.
const pidScript = `{ printf '%s\n' $$ > "$1.next" && mv -f "$1.next" "$1"; } 2> /dev/null
shift
exec "$@"
`

// mcpNotStarted is what a server's script leaves for a command the box cannot run.
const mcpNotStarted = "could not be started"

// callLimitMargin is how far behind the helper's limit for a call the harness's
// own is put. Muse kills a stdio server with the call it gives up and does not
// start it again, so every later call of the run to that server fails (measured
// on 1.5.5); it never comes to that while the helper answers first.
const callLimitMargin = 10 * time.Second

// silentAnswer is how long an answer over HTTP may stay away before some
// harnesses' own client drops it, whatever limit they were told for the call:
// Grok Build, Kimi Code and Pi, each of which waits for the same answer through
// the note helper (measured on 2.0.31, 2.12.0 and 1.12.0: a tool silent for 330 s
// under a limit of 600).
const silentAnswer = 5 * time.Minute

// outlasts reports whether a call to s may go unanswered for longer than that.
// Never one of the bridge's, whose progress keeps a call going, or whose run is
// parked on it.
func outlasts(s sandbox.MCPServer) bool {
	return s.InBox() && s.Transport == sandbox.TransportHTTP && s.CallTimeout > silentAnswer
}

// serversTaken is how a harness takes the servers of a run.
type serversTaken struct {
	// helper is the note helper in the box, and noHelper why there is none.
	helper   string
	noHelper error
	// ahead has the helper hold a call to the server's limit before the harness
	// does ([callLimitMargin]); without it every call is the harness's to time.
	ahead bool
	// drops is a harness whose own client drops a silent answer ([silentAnswer]).
	drops bool
	// private is a harness that is handed its servers in a file of the run's own,
	// where a value of the company's may stand, and not in a person's.
	private bool
}

// runServers writes the run's own files for servers and is servers as the
// file the harness reads names them. An address without a header or a resolved
// reference stays one, but where the harness would drop its answer
// ([outlasts]) and the box has the helper; one with either is refused by name
// where the box has none.
func runServers(ctx context.Context, box sandbox.Sandbox, paths Paths, by serversTaken,
	servers map[string]sandbox.MCPServer) (map[string]sandbox.MCPServer, error) {

	out := maps.Clone(servers)
	for _, name := range slices.Sorted(maps.Keys(servers)) {
		s, at := servers[name], paths.mcpServerFile(name)
		hidden := !by.private && (s.Transport != sandbox.TransportHTTP || len(s.Headers) > 0 || len(s.Secrets) > 0)
		dropped := by.drops && by.noHelper == nil && outlasts(s)
		if s.AlwaysLoaded || !hidden && !dropped {
			continue
		}
		run := s
		run.Transport, run.Env, run.URL, run.Headers, run.Secrets = sandbox.TransportStdio, nil, "", nil, nil
		var err error
		if s.Transport == sandbox.TransportHTTP {
			if by.noHelper != nil {
				return nil, fmt.Errorf("executor: the MCP server %q is reached at an address with a value of the company's, "+
					"which this run's harness is handed through the note helper: %w", name, by.noHelper)
			}
			run.Command, run.Args = by.helper, []string{"-adapter", "mcp-http", "-config", at}
			file := map[string]any{"url": s.URL, "headers": s.Headers,
				"network": paths.mcpNetwork(), "outcome": at + ".outcome"}
			if by.ahead && s.CallTimeout > 0 {
				file["call_limit_seconds"], run.CallTimeout = waitSeconds(s.CallTimeout), s.CallTimeout+callLimitMargin
			}
			err = writeJSON(ctx, box, at, file)
		} else {
			run.Command, run.Args = "/bin/sh", []string{at}
			err = box.WriteFile(ctx, at, []byte(serverScript(s, at+".outcome")))
		}
		if err != nil {
			return nil, fmt.Errorf("executor: writing the run's file for the MCP server %q: %w", name, err)
		}
		out[name] = run
	}
	return out, nil
}

// freshServers is fresh, the servers of the session the run starts where it
// can't continue its own, with served's own files: the two differ in the
// engine's addresses alone ([sandbox.RunRequest.FreshWiring]).
func freshServers(fresh, served map[string]sandbox.MCPServer) map[string]sandbox.MCPServer {
	out := maps.Clone(fresh)
	for name, s := range served {
		if _, ok := out[name]; ok && s.Transport == sandbox.TransportStdio {
			out[name] = s
		}
	}
	return out
}

// serverScript starts the server s with its variables, leaving in outcome that
// the box cannot run its command, where it can't. IN ITS PLACE (exec), so what
// the harness sends the script, a stop above all, reaches the command.
func serverScript(s sandbox.MCPServer, outcome string) string {
	q := shellword.Quote
	var b strings.Builder
	command := q(s.Command)
	for _, arg := range s.Args {
		command += " " + q(arg)
	}
	var odd []string
	for _, name := range slices.Sorted(maps.Keys(s.Env)) {
		if !shellExports(name) {
			odd = append(odd, q(name+"="+s.Env[name]))
			continue
		}
		fmt.Fprintf(&b, "unset %s\nexport %[1]s=%s\n", name, q(s.Env[name]))
	}
	there := "command -v " + q(s.Command) + " > /dev/null 2>&1"
	if strings.Contains(s.Command, "/") {
		there = "[ -f " + q(s.Command) + " ] && [ -x " + q(s.Command) + " ]"
	}
	fmt.Fprintf(&b, "%s || printf '%%s' %s > %s\n", there, q(mcpNotStarted), q(outcome))
	if len(odd) > 0 {
		command = "env -- " + strings.Join(odd, " ") + " " + command
	}
	fmt.Fprintf(&b, "exec %s\n", command)
	return b.String()
}

// shellOwn is every variable a shell keeps its own value of even once it was
// unset, which ends that for the rest (bash's RANDOM, mksh's USER_ID).
var shellOwn = []string{"_", "BASHOPTS", "BASH_ARGC", "BASH_ARGV", "BASH_LINENO", "BASH_SOURCE", "BASH_VERSINFO", "EUID",
	"HISTSIZE", "KSH_VERSION", "OPTIND", "PIPESTATUS", "PPID", "SHELLOPTS", "SHLVL", "UID"}

// shellExports reports whether every shell a box may have as its /bin/sh hands
// a command the variable name as exported, once unset. ANY OTHER GOES THROUGH
// env, whose arguments the machine's other users may read for an instant: a
// name of a shell's own, or one no variable has, which the config refuses.
func shellExports(name string) bool {
	for i, c := range []byte(name) {
		if c != '_' && (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (i == 0 || c < '0' || c > '9') {
			return false
		}
	}
	return name != "" && !slices.Contains(shellOwn, name)
}

// networkNames is what says how a program reaches the network: what
// [github.com/crewlet/crewlet/internal/httpx] reads its proxy and its authorities by.
var networkNames = []string{"HTTP_PROXY", "http_proxy", "HTTPS_PROXY", "https_proxy", "ALL_PROXY", "all_proxy",
	"NO_PROXY", "no_proxy", "NODE_EXTRA_CA_CERTS", "SSL_CERT_FILE", "SSL_CERT_DIR"}

// serversReady is the part of a run's script that records how its harness
// reaches the network, for the servers' own files, just before the harness
// starts: Codex, for one, starts its servers without the variables that say it;
// and makes helper, which the box holds as a plain file, one they can run.
// Nothing for a run with no such server.
func serversReady(paths Paths, helper string, servers map[string]sandbox.MCPServer) string {
	if len(companyServers(servers)) == 0 {
		return ""
	}
	return fmt.Sprintf(`[ ! -f %[4]s ] || chmod 0755 %[4]s
( umask 077; mkdir -p %[1]s; for cn in %[2]s; do eval "cv=\${$cn-}"; [ -z "$cv" ] || printf '%%s=%%s\n' "$cn" "$cv"; done > %[3]s )
`, shellword.Quote(paths.MCPServers()), strings.Join(networkNames, " "), shellword.Quote(paths.mcpNetwork()),
		shellword.Quote(helper))
}

// companyServers is the names of servers but the engine's own, sorted.
func companyServers(servers map[string]sandbox.MCPServer) []string {
	return slices.DeleteFunc(slices.Sorted(maps.Keys(servers)), func(name string) bool { return servers[name].AlwaysLoaded })
}

// serversSaid is the part of a run's script that names on its error stream,
// once its harness has stopped, each of the company's servers the run went
// without: as its own file says ([mcpNotStarted], [mcphttp.Outcome]), else as
// the harness said it of the run's start ([Paths.mcpMissing]), which a server that
// answered may miss too, never listing its tools. BY THESE WORDS ALONE, never the
// harness's own reason: it may quote what the server printed, and a value in it.
func serversSaid(paths Paths, servers map[string]sandbox.MCPServer) string {
	names := companyServers(servers)
	if len(names) == 0 {
		return ""
	}
	q := shellword.Quote
	var known []string
	for _, words := range []string{mcpNotStarted, string(mcphttp.Unanswered), string(mcphttp.Unreachable), string(mcphttp.SignedOut), string(mcphttp.Refused)} {
		known = append(known, q(words))
	}
	var b strings.Builder
	fmt.Fprintf(&b, `crwithout() { cw=; [ ! -f "$2" ] || cw=$(head -c 64 "$2" 2> /dev/null)
cg=; ct=; [ ! -f %[2]s ] || while IFS='	' read -r cn cs; do [ "$cn" != "$1" ] || { cg=1; ct=${cs:+ in ${cs}s}; break; }; done < %[2]s
case "$cw" in %[3]s) cw=$cw$ct ;; %[1]s) ;; *) cw=; [ -z "$cg" ] || cw="did not start$ct" ;; esac
[ -z "$cw" ] || printf 'crewlet: the MCP server %%s %%s, so the run went without its tools\n' "$1" "$cw" >&2; }
`, strings.Join(known, "|"), q(paths.mcpMissing()), q(string(mcphttp.Unanswered)))
	for _, name := range names {
		fmt.Fprintf(&b, "crwithout %s %s\n", q(name), q(paths.mcpServerFile(name)+".outcome"))
	}
	return b.String()
}
