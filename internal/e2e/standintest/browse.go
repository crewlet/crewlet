package standintest

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	seatbrowser "github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/httpx"
	"github.com/crewlet/crewlet/internal/toolname"
)

// THE STAND-IN IN A BROWSER SEAT'S CONTAINER BOX: [ModeBrowse], which
// drives the box's own browser as Claude Code drives an MCP server of the
// run's own (started from the run's --mcp-config over stdio, each call
// streamed as `mcp__browser__<tool>`), run as ./standin built static for a
// box whose libc is its image's (internal/e2e's boxStandIns). Each page it opens is a data: URL a
// case tells apart by its colour alone.

// Colour is a colour as a page's CSS names it and a frame's pixels hold
// it.
type Colour struct{ R, G, B uint8 }

func (c Colour) css() string { return fmt.Sprintf("#%02x%02x%02x", c.R, c.G, c.B) }

// The pages' colours, far apart, so a JPEG's loss never takes one for another:
// the first still page's, the moving page's corners' and the second still
// page's.
var (
	BrowseBlue   = Colour{0x1e, 0x6f, 0xd9}
	BrowseOrange = Colour{0xd9, 0x54, 0x1e}
	BrowseGreen  = Colour{0x2e, 0x9e, 0x4f}
)

// The pages' titles, which a case finds in no answer that carries no word of
// the page.
const (
	BrowseFirstTitle  = "The first still page"
	BrowseMovingTitle = "The moving page"
	BrowseSecondTitle = "The second still page"
)

// browsePage is a page titled title, c whole, as a data: URL. moving spins a
// wheel over its middle, so its screen never rests, and leaves its corners c.
func browsePage(title string, c Colour, moving bool) string {
	style := "html,body{margin:0;height:100%;overflow:hidden;background:" + c.css() + "}"
	body := ""
	if moving {
		style += "#w{position:fixed;left:30%;top:30%;width:40%;height:40%;border-radius:50%;" +
			"background:conic-gradient(#fff,#000,#fff);animation:s 1s linear infinite}" +
			"@keyframes s{to{transform:rotate(1turn)}}"
		body = "<div id=w></div>"
	}
	page := "<!doctype html><title>" + title + "</title><style>" + style + "</style>" + body
	return "data:text/html;base64," + base64.StdEncoding.EncodeToString([]byte(page))
}

// browseReport is what a browse run carrying on reports once released.
const browseReport = "Looked at the second page after the answer."

// browseHoldBackstop bounds a browse run's hold: three times the longest the
// live proof holds one (three 30 s pairs of its measurements and the steps
// between, about five minutes). A run its case abandoned fails by name, as
// [ModeHeld]'s two minutes bound its shorter holds.
const browseHoldBackstop = 15 * time.Minute

// browseAsk is a first [ModeBrowse] run: it lists the bridge's tools,
// opens the first still page, a second tab and the moving page in it, holds
// until released, then asks the seat's manager as [codingAsk] asks, so a run
// nobody asked for can ask too, and plays its Stop hook as it ends its turn.
func browseAsk(ctx context.Context, args codingArgs, hooks codingHooks, thread *codingSessionThread,
	stream codingStream) error {
	s, err := openBrowse(ctx, args)
	if err != nil {
		return err
	}
	defer s.close()
	stream.init([]string{"browser_navigate", "browser_tabs", toolname.AskAndWait})
	for _, step := range []struct {
		tool  string
		input map[string]any
	}{
		{"browser_navigate", map[string]any{"url": browsePage(BrowseFirstTitle, BrowseBlue, false)}},
		{"browser_tabs", map[string]any{"action": "new"}},
		{"browser_navigate", map[string]any{"url": browsePage(BrowseMovingTitle, BrowseOrange, true)}},
	} {
		if err = s.browse(ctx, hooks, thread, stream, step.tool, step.input); err != nil {
			return err
		}
	}
	if err = browseHold(os.Getenv(ReleaseEnv)); err != nil {
		return err
	}
	return s.ask(ctx, hooks, thread, stream)
}

// ask asks the seat's manager over the bridge as [codingAsk] asks, and plays
// the run's Stop hook as it ends its turn.
func (s browseSessions) ask(ctx context.Context, hooks codingHooks, thread *codingSessionThread,
	stream codingStream) error {
	id := ClaudeID("toolu_")
	input := codingQuestionInput()
	input["to"] = askToManager
	stream.toolUse(id, toolname.AskAndWait, input)
	out, failed, err := callOverBridge(ctx, hooks, thread, s.bridge, toolServerName, id,
		toolname.AskAndWait, input)
	if err != nil {
		return err
	}
	stream.toolResult(id, out, failed)
	if failed {
		return fmt.Errorf("asking over the bridge: %s", out)
	}
	_, err = hooks.play(ctx, s.bridge, codingEventFinish, thread, stream)
	return err
}

// browseCarryOn is a [ModeBrowse] run carrying on one that asked: it
// lists the bridge's tools, opens the second still page in the tab its new
// connection to the browser begins on, holds until released again, then
// submits its work as [codingHeldSubmit] does and ends on its report.
func browseCarryOn(ctx context.Context, args codingArgs, hooks codingHooks, thread *codingSessionThread,
	stream codingStream) error {
	s, err := openBrowse(ctx, args)
	if err != nil {
		return err
	}
	defer s.close()
	stream.init([]string{"browser_navigate", toolname.SubmitWork})
	if err = s.browse(ctx, hooks, thread, stream, "browser_navigate",
		map[string]any{"url": browsePage(BrowseSecondTitle, BrowseGreen, false)}); err != nil {
		return err
	}
	if err = browseHold(os.Getenv(ReleaseEnv)); err != nil {
		return err
	}
	return s.submit(ctx, hooks, thread, stream)
}

// submit submits the run's work over the bridge as [codingHeldSubmit] does,
// plays its hooks and ends on its report.
func (s browseSessions) submit(ctx context.Context, hooks codingHooks, thread *codingSessionThread,
	stream codingStream) error {
	id := ClaudeID("toolu_")
	input := map[string]any{"outcome": "delivered", "summary": browseReport}
	stream.toolUse(id, toolname.SubmitWork, input)
	out, failed, err := callOverBridge(ctx, hooks, thread, s.bridge, toolServerName, id,
		toolname.SubmitWork, input)
	if err != nil {
		return err
	}
	stream.toolResult(id, out, failed)
	if failed {
		return fmt.Errorf("submitting over the bridge: %s", out)
	}
	if _, err := hooks.play(ctx, s.bridge, codingEventToolBatch, thread, stream); err != nil {
		return err
	}
	stream.text(browseReport)
	if _, err := hooks.play(ctx, s.bridge, codingEventFinish, thread, stream); err != nil {
		return err
	}
	stream.result("success", browseReport, 1, ReplyUsage{})
	return nil
}

// browseSessions are a browse run's two MCP sessions: the seat's bridge, its
// tools listed as a harness lists them at its startup, and the box's browser.
type browseSessions struct{ bridge, browser *mcp.ClientSession }

// openBrowse opens a browse run's sessions: the bridge its MCP config names,
// listed, and the browser server it names, started as Claude Code starts a
// stdio server of the run's own, in the run's environment and the server's.
func openBrowse(ctx context.Context, args codingArgs) (browseSessions, error) {
	url, err := bridgeURL(args.mcpConfig)
	if err != nil {
		return browseSessions{}, err
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "claude", Version: "e2e"}, nil)
	bridge, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: url, HTTPClient: httpx.Client(0)}, nil)
	if err != nil {
		return browseSessions{}, fmt.Errorf("connecting to the bridge at %s: %w", url, err)
	}
	if err = listBridge(ctx, bridge); err != nil {
		_ = bridge.Close()
		return browseSessions{}, err
	}
	raw, err := os.ReadFile(args.mcpConfig)
	if err != nil {
		_ = bridge.Close()
		return browseSessions{}, fmt.Errorf("reading the MCP config: %w", err)
	}
	var doc struct {
		Servers map[string]struct {
			Command string            `json:"command"`
			Args    []string          `json:"args"`
			Env     map[string]string `json:"env"`
		} `json:"mcpServers"`
	}
	if err = json.Unmarshal(raw, &doc); err != nil {
		_ = bridge.Close()
		return browseSessions{}, fmt.Errorf("reading the MCP config: %w", err)
	}
	server, ok := doc.Servers[seatbrowser.ServerName]
	if !ok || server.Command == "" {
		_ = bridge.Close()
		return browseSessions{}, fmt.Errorf("the MCP config names no %q server with a command: %s",
			seatbrowser.ServerName, raw)
	}
	cmd := exec.CommandContext(ctx, server.Command, server.Args...) //nolint:gosec // the server the engine named
	cmd.Env = os.Environ()
	for name, value := range server.Env {
		cmd.Env = append(cmd.Env, name+"="+value)
	}
	cmd.Stderr = os.Stderr
	browser, err := client.Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		_ = bridge.Close()
		return browseSessions{}, fmt.Errorf("starting the %s server: %w", seatbrowser.ServerName, err)
	}
	return browseSessions{bridge: bridge, browser: browser}, nil
}

// close ends both sessions, the browser's server first, so the run leaves no
// process of its own in the box.
func (s browseSessions) close() {
	_ = s.browser.Close()
	_ = s.bridge.Close()
}

// browse has the box's browser make one call, its PreToolUse hooks played and
// the call streamed as Claude Code makes a call of a server of the run's own;
// an error the browser answers is the run's failure.
func (s browseSessions) browse(ctx context.Context, hooks codingHooks, thread *codingSessionThread,
	stream codingStream, tool string, input map[string]any) error {
	id := ClaudeID("toolu_")
	stream.toolUseOn(seatbrowser.ServerName, id, tool, input)
	if err := hooks.allow(ctx, thread, seatbrowser.ServerName, id, tool, input); err != nil {
		return err
	}
	res, err := s.browser.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: input})
	if err != nil {
		return fmt.Errorf("the browser's %s: %w", tool, err)
	}
	text := CallText(res)
	stream.toolResult(id, text, res.IsError)
	if res.IsError {
		return fmt.Errorf("the browser answered %s with an error: %s", tool, text)
	}
	return nil
}

// browseHold waits for release to exist, then removes it, so the run carrying
// this one on waits for a release of its own: a run held until its case says
// so, polling a file as [ModeHeld] does.
func browseHold(release string) error {
	if release == "" {
		return errors.New("the run names no " + ReleaseEnv + " to wait for")
	}
	for deadline := time.Now().Add(browseHoldBackstop); ; {
		if _, err := os.Stat(release); err == nil {
			return os.Remove(release)
		}
		if time.Now().After(deadline) { //fixedwait:measure a poll's own deadline: the run fails on it
			return fmt.Errorf("browse run never released (%s)", release)
		}
		time.Sleep(100 * time.Millisecond) //fixedwait:liveness
	}
}
