package executor_test

import (
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// A RUN SAYS WHICH SERVER ITS HARNESS GAVE UP, and after how long, on its error stream,
// from what the harness itself reports as it starts: Claude Code's init event, Copilot's
// stream, and Codex's and Hermes's logs, of which Hermes's keeps earlier runs' and gives no
// time of the run's. The run goes on and ends as it would have.
//
// Mutation: leave out any one harness's reading, or the words after it.
func TestARunSaysWhichServerItsHarnessGaveUp(t *testing.T) {
	t.Parallel()
	docs := map[string]sandbox.MCPServer{"docs": {Name: "docs", Transport: sandbox.TransportStdio, Command: "true",
		StartTimeout: time.Minute}}
	said := regexp.MustCompile(`(?m)^crewlet: the MCP server docs did not start in [0-9]+s, so the run went without its tools$`)
	check := func(t *testing.T, box sandbox.Sandbox) {
		t.Helper()
		if stderr := boxFile(t, box, executor.PathsFor(box).Err()); len(said.FindAllString(stderr, -1)) != 1 {
			t.Errorf("the run's error stream does not say once that docs did not start:\n%s", stderr)
		}
	}
	t.Run("Claude Code", func(t *testing.T) {
		t.Parallel()
		runner, box := realBox(t)
		writeBoxStandIn(t, box, executor.PathsFor(box).BinDir()+"/claude",
			claudeInitThenWait(`["Bash"]`, `[{"name":"docs","status":"failed","source":"dynamic"}]`, false))
		if _, res := runToEnd(t, runner, box, sandbox.RunRequest{Brief: "go", MCPServers: docs}); !res.Success {
			t.Errorf("the run failed: %s", res.Error)
		}
		check(t, box)
	})
	t.Run("Copilot", func(t *testing.T) {
		t.Parallel()
		status := func(at, status string) string {
			return `{"type":"session.mcp_server_status_changed","data":{"serverName":"docs","status":"` + status +
				`"},"ephemeral":true,"id":"x","timestamp":"2026-12-31T` + at + `.1Z"}` + "\n"
		}
		runner, box := standInBox(t, executor.NewCopilot(), map[string]string{"copilot": copilotLoadsStandIn +
			"cat <<'LINES'\n" + status("03:11:16", "pending") + status("03:12:16", "failed") + "LINES\n"})
		runObserved(t, runner, box, sandbox.RunRequest{Brief: "go", MCPServers: docs})
		check(t, box)
	})
	t.Run("Codex", func(t *testing.T) {
		t.Parallel()
		// As the run's thread starts, which `exec` has the server do.
		runner, box, _ := codexBox(t, "0.171.0")
		bin := executor.PathsFor(box).BinDir() + "/codex"
		standIn, err := box.ReadFile(t.Context(), bin)
		if err != nil || strings.Count(string(standIn), "\nexec)\n") != 1 {
			t.Fatalf("the codex stand-in has no exec branch (%v)", err)
		}
		writeBoxStandIn(t, box, bin, strings.Replace(string(standIn), "\nexec)\n", "\nexec)\n  "+scenarioRun, 1))
		scenario := "{ " + appendTo(executor.PathsFor(box).CodexServerLog()) + "; } <<'LINE'\n" +
			codexRecord("codex_mcp::rmcp_client", "MCP server startup failed", "error", "it printed placeholder-token",
				"server_name", "docs") + "\nLINE\n"
		if err := box.WriteFile(t.Context(), box.Home()+"/scenario.sh", []byte(scenario)); err != nil {
			t.Fatal(err)
		}
		runObserved(t, runner, box, sandbox.RunRequest{Brief: "begin", MCPServers: docs,
			Env: launchEnv(t, executor.CodexName, runner, box, seatEnv())})
		check(t, box)
	})
	t.Run("Hermes Agent", func(t *testing.T) {
		t.Parallel()
		gaveUp := func(name string) string {
			return "2026-12-31 03:40:33,511 WARNING tools.mcp.client: Failed to connect to MCP server '" + name +
				"' (command=/bin/x): CancelledError   child stderr tail: placeholder-token\n"
		}
		runner, box := standInBox(t, executor.NewHermes(), map[string]string{"hermes": strings.Replace(hermesLoadsStandIn,
			observedRun, "cat >> \"$HERMES_HOME/logs/errors.log\" <<'LINE'\n"+gaveUp("docs")+"LINE\n"+observedRun, 1)})
		plantFile(t, box.Home()+"/.hermes/logs/errors.log", gaveUp("files"))
		both := map[string]sandbox.MCPServer{"docs": docs["docs"], "files": docs["docs"]}
		runObserved(t, runner, box, sandbox.RunRequest{Brief: "go", MCPServers: both})
		stderr := boxFile(t, box, executor.PathsFor(box).Err())
		if strings.Count(stderr, "crewlet: the MCP server docs did not start, so the run went without its tools\n") != 1 ||
			strings.Contains(stderr, "MCP server files") || strings.Contains(stderr, "placeholder-token") {
			t.Errorf("the run's error stream does not name docs alone, once, by our words:\n%s", stderr)
		}
	})
}
