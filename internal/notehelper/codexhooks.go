package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// THE CODEX HOOKS ASK (codex-hooks): run once by a Codex run's script right before its app-server
// starts, it prints the setting that has Codex run every hook it finds. Codex runs a hook only
// under the hash its configuration trusts, which a person gives in Codex's own screens. A run has
// nobody there, and what an earlier run wrote for itself, or the box's image brought, would sit
// unused without a word. So the launch trusts them all, for itself alone: nothing is written.
//
// THE HASHES ARE CODEX'S OWN (`hooks/list`), asked of an app-server started as the run's is, by
// the same arguments, so the hooks the run declares on that command line are listed too. The
// question takes some 0.1 s (measured on 0.180.0) and starts no thread and no tool server.

// hooksConfig is what -config names for codex-hooks: the bound on each of the server's answers in
// seconds, and the most bytes of the setting, one argument of a command line.
type hooksConfig struct {
	Wait int `json:"wait_seconds"`
	Room int `json:"room"`
}

// codexHook is one hook of hooks/list's answer.
type codexHook struct {
	Key     string `json:"key"`
	Event   string `json:"eventName"`
	Source  string `json:"source"`
	Enabled bool   `json:"enabled"`
	Hash    string `json:"currentHash"`
	Trust   string `json:"trustStatus"`
}

// codexFlagsSource is the source of a hook the command line declares: the run's own.
const codexFlagsSource = "sessionFlags"

// codexKeepingHooks is each event whose hook can keep something from the run's model
// ([hookWatch]).
var codexKeepingHooks = map[string]bool{"userPromptSubmit": true, "sessionStart": true, "preCompact": true, "postCompact": true}

// runCodexHooks is codex-hooks: exit 0 with two lines on stdout, the setting's value ("" for no
// hook to trust) and `1` where a hook that is not the run's own can keep something from its model;
// 1 where Codex did not list its hooks, saying why on stderr.
func runCodexHooks(ctx context.Context, f flags, _ io.Reader, stdout, stderr io.Writer, _ func(string) string) int {
	hooks, room, err := listCodexHooks(ctx, f)
	if err != nil {
		fmt.Fprintf(stderr, "notehelper: asking Codex which hooks it has: %v\n", err)
		return exitError
	}
	trust, left := trustHooks(hooks, room)
	if left > 0 {
		fmt.Fprintf(stderr, "notehelper: Codex does not run %d of its hooks: the setting that trusts them all is longer than "+
			"the %d bytes it may be\n", left, room)
	}
	keeps := ""
	if slices.ContainsFunc(hooks, codexHook.keeps) {
		keeps = "1"
	}
	if _, err = fmt.Fprintf(stdout, "%s\n%s\n", trust, keeps); err != nil {
		fmt.Fprintf(stderr, "notehelper: saying which hooks the run trusts: %v\n", err)
		return exitError
	}
	return exitDone
}

// keeps reports whether h is a hook of somebody else's that can keep something from the model.
func (h codexHook) keeps() bool {
	return h.Enabled && h.Source != codexFlagsSource && codexKeepingHooks[h.Event]
}

// trustHooks is `hooks.state` with every hook Codex would not run trusted by its hash, within
// room bytes, "" for none, and how many had no room. THE RUN'S OWN COME FIRST, whatever their
// state: the setting takes the place of any other on the command line. A hook that is switched
// off, or trusted as it is, needs none.
func trustHooks(hooks []codexHook, room int) (string, int) {
	own := func(h codexHook) bool { return h.Source == codexFlagsSource }
	var b strings.Builder
	left := 0
	for _, mine := range []bool{true, false} {
		for _, h := range hooks {
			if own(h) != mine || !mine && (!h.Enabled || h.Trust != "untrusted" && h.Trust != "modified") {
				continue
			}
			// A PLUGIN'S HASH IS TWO, of its declaration and of what the plugin holds, which
			// the setting takes apart (0.180.0's app-server/src/config_manager_service.rs).
			declared, content, both := strings.Cut(h.Hash, "/")
			entry := codexText(h.Key) + "={trusted_hash=" + codexText(declared)
			if both {
				entry += ",trusted_content_hash=" + codexText(content)
			}
			entry += "}"
			if b.Len()+len(entry)+len(",hooks.state={}") > room {
				left++
				continue
			}
			if b.Len() > 0 {
				b.WriteByte(',')
			}
			b.WriteString(entry)
		}
	}
	if b.Len() == 0 {
		return "", left
	}
	return "hooks.state={" + b.String() + "}", left
}

// codexText is s as a string of Codex's settings, on one line. JSON's escapes are all TOML's too,
// and DEL alone may stand raw in the one and not in the other. A key's `<session-flags>` stays as
// a person would look for it.
func codexText(s string) string {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s) // a string cannot fail to encode
	return strings.ReplaceAll(strings.TrimSuffix(b.String(), "\n"), "\x7f", `\u007f`)
}

// listCodexHooks is every hook Codex finds from the working directory, asked of the app-server
// f.args start, and the room -config gives the setting.
func listCodexHooks(ctx context.Context, f flags) ([]codexHook, int, error) {
	raw, err := readBounded(f.config, maxConfig)
	if err != nil {
		return nil, 0, err
	}
	var c hooksConfig
	if err = json.Unmarshal(raw, &c); err != nil {
		return nil, 0, fmt.Errorf("the hooks config: %w", err)
	}
	if c.Wait <= 0 || c.Room <= 0 {
		return nil, 0, errors.New("the hooks config names no wait or no room")
	}
	// THE DIRECTORY AS THE RUN'S `codex exec` NAMES IT, links resolved: a repository's hooks go by
	// where its files are.
	cwd, err := os.Getwd()
	if err == nil {
		cwd, err = filepath.EvalSymlinks(cwd)
	}
	if err != nil {
		return nil, 0, err
	}
	server, err := startSpoken(ctx, f.args, nil)
	if err != nil {
		return nil, 0, err
	}
	a, err := initialized(ctx, &appServer{conn: server, bound: time.Duration(c.Wait) * time.Second}, nil)
	if err != nil {
		return nil, 0, server.ended(err)
	}
	answer, err := a.call(ctx, "hooks/list", map[string]any{"cwds": []string{cwd}})
	a.close()
	if err != nil {
		return nil, 0, server.ended(err)
	}
	var listed struct {
		Data []struct {
			Hooks []codexHook `json:"hooks"`
		} `json:"data"`
	}
	if err = json.Unmarshal(answer, &listed); err != nil || listed.Data == nil {
		return nil, 0, errors.New("its answer is no list of hooks")
	}
	var hooks []codexHook
	for _, at := range listed.Data {
		hooks = append(hooks, at.Hooks...)
	}
	return hooks, c.Room, nil
}

// spokenServer is an app-server of the helper's own, which it speaks to over the server's stdin
// and stdout, a message a line.
type spokenServer struct {
	io.Reader
	in  io.WriteCloser
	cmd *exec.Cmd
	end context.CancelFunc
}

// codexSpokenEnds is how long a server has from its stdin's end until it is killed: past the 45 s
// Codex's own watchdog ends it after (0.180.0's transport/stdio.rs). KILLED BEFORE IT IS DONE it
// could lose a sign-in it is renewing. It takes some 20 ms (measured).
const codexSpokenEnds = 50 * time.Second

// startSpoken starts args, an app-server's command line, as set sets it up where it is not nil. What
// it says on stderr otherwise goes nowhere: the run's own server, started next, says the same.
func startSpoken(ctx context.Context, args []string, set func(*exec.Cmd)) (*spokenServer, error) {
	ctx, end := context.WithCancel(ctx)
	cmd := exec.CommandContext(ctx, args[0], args[1:]...) //nolint:gosec // the run's own server
	in, err := cmd.StdinPipe()
	if err != nil {
		end()
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		end()
		return nil, err
	}
	cmd.Cancel, cmd.WaitDelay = in.Close, codexSpokenEnds
	if set != nil {
		set(cmd)
	}
	if err = cmd.Start(); err != nil {
		end()
		return nil, err
	}
	return &spokenServer{Reader: out, in: in, cmd: cmd, end: end}, nil
}

// Write sends one message.
func (s *spokenServer) Write(message []byte) (int, error) {
	n, err := s.in.Write(append(slices.Clone(message), '\n'))
	return min(n, len(message)), err
}

// Close ends the server and waits for it.
func (s *spokenServer) Close() error {
	s.end()
	return s.cmd.Wait()
}

// ended is err, what the closed server left unanswered, with how the server ended where it did
// so by itself.
func (s *spokenServer) ended(err error) error {
	if state := s.cmd.ProcessState; state != nil && !state.Success() {
		return fmt.Errorf("%w (it ended with %s)", err, state)
	}
	return err
}
