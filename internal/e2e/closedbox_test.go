package e2e

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/agent/toolloop"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/imagetest"
	"github.com/crewlet/crewlet/internal/notehelper/helperbuild"
	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/providers/llm/harness"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/boxrun"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/toolsession"
)

// closedBoxClaude is the `claude` of the case's image, as far as the case asks it to be
// Claude Code: its record on stdout, a command of its own, a call of the engine's tool
// through the server that it is configured with, a login that it renews, and what it finds
// of the world outside. Its login is said in its answer, as a steered model could.
const closedBoxClaude = `#!/bin/sh
cat >/tmp/prompt
conf=
while [ $# -gt 0 ]; do
  if [ "$1" = --mcp-config ]; then conf=$2; fi
  shift
done
login=$HOME/.claude/.credentials.json
usage='"usage":{"input_tokens":1,"output_tokens":1}'
asks() {
  printf '{"type":"assistant","message":{"id":"msg_%s","model":"boxed","content":[{"type":"tool_use","id":"toolu_%s","name":"%s","input":%s}],%s}}\n' \
    "$1" "$1" "$2" "$3" "$usage"
}
answered() {
  printf '{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_%s","content":"%s","is_error":false}]}}\n' "$1" "$2"
}

echo '{"type":"system","subtype":"init","model":"boxed","mcp_servers":[{"name":"crewlet","status":"connected"}]}'
asks 1 Bash '{"command":"echo run >>runs; grep -c run runs"}'
echo run >>runs
answered 1 "$(grep -c run runs)"

mkfifo /tmp/to /tmp/from
relay=$(sed -n 's/.*"command":"\([^"]*\)","args":\[\([^]]*\)\].*/\1 \2/p' "$conf" | tr -d '"' | tr , ' ')
$relay </tmp/to >/tmp/from &
exec 3>/tmp/to 4</tmp/from
request() {
  printf '%s\n' "$2" >&3
  while read -r line <&4; do
    case $line in *'"id":'"$1"[,}]*) printf '%s' "$line"; return ;; esac
  done
}
request 1 '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"claude","version":"1"}}}' >/dev/null
printf '%s\n' '{"jsonrpc":"2.0","method":"notifications/initialized"}' >&3
request 2 '{"jsonrpc":"2.0","id":2,"method":"tools/list"}' >/dev/null
asks 2 mcp__crewlet__look '{"at":"seats-2"}'
answered 2 "$(request 3 '{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"_meta":{"claudecode/toolUseId":"toolu_2"},"name":"look","arguments":{"at":"seats-2"}}}' |
  sed 's/.*"text":"\([^"]*\)".*/\1/')"
exec 3>&- 4<&-

model=$(wget -q -O - "$ANTHROPIC_BASE_URL/v1/messages")
elsewhere=$(wget -q -O - http://example.com/ 2>/dev/null || echo refused)
around=$(http_proxy= wget -q -T 2 -O - "$ANTHROPIC_BASE_URL/v1/messages" 2>/dev/null || echo nothing)
said="asked $(grep -c seats-2 /tmp/prompt), run $(grep -c run runs), model $model, elsewhere $elsewhere, around $around, links $(ls /sys/class/net | tr '\n' ' '), login $(sed 's/.*"accessToken":"\([^"]*\)".*/\1/' "$login")"
sed 's/the-first/renewed/g' "$login" >/tmp/login && cat /tmp/login >"$login"
printf '{"type":"assistant","message":{"id":"msg_3","model":"boxed","content":[{"type":"text","text":"%s"}],%s}}\n' "$said" "$usage"
printf '{"type":"result","subtype":"success","is_error":false,"result":"%s",%s}\n' "$said" "$usage"
`

// A RUN IN A CLOSED BOX IS ITS ENTRY'S RUN AND REACHES ITS MODEL ALONE, on a real container
// runtime: an entry's harness, started by the engine's own helper in a container with no
// network, asks its model's address and the engine's tool and gets no answer from anywhere
// else; a command of its own is on the record with what it answered; a login that it renews
// is the entry's, and never in its words; the files that it leaves are there in the next
// box; and no box is left behind.
//
// Mutation: give the box a network, or leave its gate, its relay, its copies or its files
// out of its job.
func TestARunInAClosedBoxReachesItsModelAlone(t *testing.T) {
	t.Parallel()
	runtime := imagetest.Require(t)
	base := imagetest.SandboxImage()
	imagetest.Pull(t, base)
	image := imagetest.Provide(t, imagetest.Image{Repo: "crewlet-e2e-closedbox", Name: base, Text: "FROM " + base +
		"\nRUN echo " + base64.StdEncoding.EncodeToString([]byte(closedBoxClaude)) +
		" | base64 -d >/usr/local/bin/claude && chmod 755 /usr/local/bin/claude\n"})
	local, err := sandbox.NewLocal(sandbox.LocalOptions{Placement: sandbox.Container, StateDir: t.TempDir(),
		Image: image, Runtime: runtime})
	if err != nil {
		t.Fatalf("NewLocal: %v", err)
	}

	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "answers "+r.URL.Path)
	}))
	t.Cleanup(model.Close)
	entry, err := engine.BuildHarness("boxed", config.LLMProvider{Harness: config.HarnessClaudeCode, Model: "opus",
		StateDir: t.TempDir(), Env: map[string]string{"ANTHROPIC_BASE_URL": model.URL}},
		config.NewResolver(nodeEnvironment(nil)), nil)
	if err != nil {
		t.Fatalf("BuildHarness: %v", err)
	}
	login := filepath.Join(entry.Workspace().CredentialsDir(), ".credentials.json")
	const first = `{"claudeAiOauth":{"accessToken":"sk-ant-oat01-the-first","expiresAt":1,"refreshToken":"sk-ant-ort01-the-first"}}`
	if err := errors.Join(os.MkdirAll(filepath.Dir(login), 0o700), os.WriteFile(login, []byte(first), 0o600)); err != nil {
		t.Fatal(err)
	}

	var files []byte
	boxed, err := entry.Boxed(harness.Box{
		Open: func(ctx context.Context, needs harness.BoxNeeds) (harness.OpenBox, error) {
			return boxrun.Open(ctx, func(ctx context.Context, argv []string, stdin io.Reader, stdout, stderr io.Writer) error {
				return local.RunClosed(ctx, sandbox.ClosedSpec{Dirs: needs.Dirs, FilesBytes: 32 << 20, MemoryBytes: 256 << 20},
					argv, stdin, stdout, stderr)
			}, func(string) ([]byte, error) {
				return os.ReadFile(filepath.Join(os.Getenv(helperbuild.DirEnv),
					helperbuild.File(helperbuild.Platform{OS: "linux", Arch: goruntime.GOARCH})))
			}, nil)
		},
		Files: harness.BoxFiles{Dir: "/work", Bytes: 1 << 20, Laid: func() []byte { return files },
			Left: func(archive []byte, lost string) {
				if files = archive; lost != "" {
					t.Errorf("the box's files are lost: %s", lost)
				}
			}},
	})
	if err != nil {
		t.Fatalf("Boxed: %v", err)
	}
	host, err := toolsession.NewHost()
	if err != nil {
		t.Fatalf("toolsession.NewHost: %v", err)
	}
	t.Cleanup(func() { _ = host.Close() })

	for run := range 2 {
		work := &phaseTools{names: []string{"look"}}
		res, err := toolloop.Run(t.Context(), toolloop.Config{Provider: boxed, Surface: work, Host: host, MaxRounds: 4,
			OwnPrompt: true, Messages: []llm.Message{
				{Role: llm.RoleSystem, Content: "You are Ask Crewlet."},
				{Role: llm.RoleUser, Content: "Why is seats-2 slow?"},
			}})
		if err != nil {
			t.Fatalf("run %d: %v", run+1, err)
		}
		count := strconv.Itoa(run + 1)
		want := "asked 1, run " + count + ", model answers /v1/messages, elsewhere refused, around nothing, links lo , login [withheld]"
		if res.Text != want {
			t.Errorf("run %d answered\n%s\nwant\n%s", run+1, res.Text, want)
		}
		if got := work.calls(); len(got) != 1 || got[0].Arguments["at"] != "seats-2" {
			t.Errorf("run %d: the engine's tool was asked %+v", run+1, got)
		}
		if len(res.Executions) != 2 || res.Executions[0].Name != "Bash" || res.Executions[0].Output != count ||
			res.Executions[1].Name != "look" || res.Executions[1].Output != "look recorded" {
			t.Errorf("run %d is recorded as %+v, want its command and its call with their answers", run+1, res.Executions)
		}
		if now, err := os.ReadFile(login); err != nil || string(now) != strings.ReplaceAll(first, "the-first", "renewed") {
			t.Errorf("run %d: the entry's login is %s, %v; want the one that was renewed in the box", run+1, now, err)
		}
	}
	// A Podman that runs as a person's own keeps its containers apart from another's, and
	// the image is this case's alone.
	left, err := exec.Command(runtime, "ps", "--all", "--quiet", "--filter", "ancestor="+image).CombinedOutput()
	if err != nil || strings.TrimSpace(string(left)) != "" {
		t.Errorf("the boxes left behind: %s, %v", left, err)
	}
}
