package standintest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	seatbrowser "github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/toolname"
)

// THE STAND-IN WHOSE BROWSER A PERSON TAKES: [ModeTaken], [ModeBrowse]'s run
// making the calls its case expects refused while a person holds the
// browser, and as their control ends, waiting for it back once, and filing
// each answer for the case.

// browseScript is what a browse mode's runs do: the first run's, which asks,
// and the script of the run carrying it on.
type browseScript struct {
	ask, carryOn func(ctx context.Context, args codingArgs, hooks codingHooks, thread *codingSessionThread,
		stream codingStream) error
}

// browseScripts is each browse mode's script.
var browseScripts = map[string]browseScript{
	ModeBrowse: {ask: browseAsk, carryOn: browseCarryOn},
	ModeTaken:  {ask: takenAsk, carryOn: takenCarryOn},
}

// TakenCall is one browser call a [ModeTaken] run made, or its wait for the
// browser back, as it files it in [TakenCalls]: the tool it called, whether it
// was answered as an error, as the box answers a call it refused or stopped,
// and the text it was answered.
type TakenCall struct {
	Tool  string `json:"tool"`
	Error bool   `json:"error"`
	Text  string `json:"text"`
}

// BrowserCall is a call of one of the box's browser tools a [ModeTaken] run
// makes, as [NextCall] names it.
type BrowserCall struct {
	Tool      string         `json:"tool"`
	Arguments map[string]any `json:"arguments"`
}

// NextCall is the file, beside release, a [ModeTaken] run reads before each
// browser call for the call to make: a [BrowserCall] in JSON, written whole
// before the release it is made at, and removed once read, so a case or a
// live proof can have the call await a page's promise. Absent, the run lists
// its tabs, a call that changes nothing.
func NextCall(release string) string { return filepath.Join(filepath.Dir(release), "next-call.json") }

// TakenCalls is the file a [ModeTaken] run files each browser call's answer
// in, a JSON line each ([TakenCall]): beside release, the file it waits for,
// which its case writes from the host side.
func TakenCalls(release string) string { return filepath.Join(filepath.Dir(release), "calls.jsonl") }

// takenAsk is a first [ModeTaken] run: told a person can take its browser, it
// opens the first still page, holds until released, makes the call [NextCall]
// names, holds again, then asks the seat's manager as [browseAsk] does.
func takenAsk(ctx context.Context, args codingArgs, hooks codingHooks, thread *codingSessionThread,
	stream codingStream) error {
	if told, err := toldOfTakes(args); err != nil || !told {
		return fmt.Errorf("the run's standing instructions never say a person can take its browser "+
			"(%q): %v", takesTold, err)
	}
	s, err := openBrowse(ctx, args)
	if err != nil {
		return err
	}
	defer s.close()
	stream.init([]string{"browser_navigate", "browser_tabs", toolname.AskAndWait})
	if err = s.browse(ctx, hooks, thread, stream, "browser_navigate",
		map[string]any{"url": browsePage(BrowseFirstTitle, BrowseBlue, false)}); err != nil {
		return err
	}
	release := os.Getenv(ReleaseEnv)
	if err = browseHold(release); err != nil {
		return err
	}
	if err = s.file(ctx, hooks, thread, stream, release); err != nil {
		return err
	}
	if err = browseHold(release); err != nil {
		return err
	}
	return s.ask(ctx, hooks, thread, stream)
}

// takenCarryOn is a [ModeTaken] run carrying on one that asked: it makes two
// calls, holds until released, waits for its browser back over the bridge,
// holds again, makes a third call, its first since its wait was answered,
// holds again, makes a fourth, its first since its case next handed its
// browser back, holds again, then submits as [browseCarryOn] does.
func takenCarryOn(ctx context.Context, args codingArgs, hooks codingHooks, thread *codingSessionThread,
	stream codingStream) error {
	s, err := openBrowse(ctx, args)
	if err != nil {
		return err
	}
	defer s.close()
	stream.init([]string{"browser_tabs", toolname.WaitForBrowser, toolname.SubmitWork})
	release := os.Getenv(ReleaseEnv)
	for range 2 {
		if err = s.file(ctx, hooks, thread, stream, release); err != nil {
			return err
		}
	}
	if err = browseHold(release); err != nil {
		return err
	}
	if err = s.waitFiled(ctx, hooks, thread, stream, release); err != nil {
		return err
	}
	for range 2 {
		if err = browseHold(release); err != nil {
			return err
		}
		if err = s.file(ctx, hooks, thread, stream, release); err != nil {
			return err
		}
	}
	if err = browseHold(release); err != nil {
		return err
	}
	return s.submit(ctx, hooks, thread, stream)
}

// file has the box's browser make the call [NextCall] beside release names,
// as [browseSessions.browse] makes a call, and files its answer in
// [TakenCalls] beside release, an error or not.
func (s browseSessions) file(ctx context.Context, hooks codingHooks, thread *codingSessionThread,
	stream codingStream, release string) error {
	call, err := nextCall(release)
	if err != nil {
		return err
	}
	id := ClaudeID("toolu_")
	stream.toolUseOn(seatbrowser.ServerName, id, call.Tool, call.Arguments)
	if err = hooks.allow(ctx, thread, seatbrowser.ServerName, id, call.Tool, call.Arguments); err != nil {
		return err
	}
	res, err := s.browser.CallTool(ctx, &mcp.CallToolParams{Name: call.Tool, Arguments: call.Arguments})
	if err != nil {
		return fmt.Errorf("the browser's %s: %w", call.Tool, err)
	}
	text := CallText(res)
	stream.toolResult(id, text, res.IsError)
	return fileTaken(release, TakenCall{Tool: call.Tool, Error: res.IsError, Text: text})
}

// fileTaken appends call to the [TakenCalls] file beside release, a JSON line.
func fileTaken(release string, call TakenCall) error {
	raw, err := json.Marshal(call)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(TakenCalls(release), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("filing the %s answer: %w", call.Tool, err)
	}
	_, err = f.Write(append(raw, '\n'))
	return errors.Join(err, f.Close())
}

// waitFiled calls the seat's wait for its browser back over the bridge, as
// [browseSessions.ask] asks, and files its answer in [TakenCalls] beside
// release, refused or not, as [browseSessions.file] files a browser call's.
func (s browseSessions) waitFiled(ctx context.Context, hooks codingHooks, thread *codingSessionThread,
	stream codingStream, release string) error {
	id := ClaudeID("toolu_")
	input := map[string]any{}
	stream.toolUse(id, toolname.WaitForBrowser, input)
	out, failed, err := callOverBridge(ctx, hooks, thread, s.bridge, toolServerName, id, toolname.WaitForBrowser,
		input)
	if err != nil {
		return err
	}
	stream.toolResult(id, out, failed)
	return fileTaken(release, TakenCall{Tool: toolname.WaitForBrowser, Error: failed, Text: out})
}

// nextCall is the call the [NextCall] file beside release names, removed once
// read, or a list of the run's tabs where there is none. A file that names no
// tool, or a key a [BrowserCall] lacks, fails the run naming it, never making
// a call nobody named.
func nextCall(release string) (BrowserCall, error) {
	file := NextCall(release)
	raw, err := os.ReadFile(file)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return BrowserCall{Tool: "browser_tabs", Arguments: map[string]any{"action": "list"}}, nil
	case err != nil:
		return BrowserCall{}, fmt.Errorf("reading the run's next call: %w", err)
	}
	var call BrowserCall
	read := json.NewDecoder(bytes.NewReader(raw))
	read.DisallowUnknownFields()
	if err = read.Decode(&call); err == nil && call.Tool == "" {
		err = errors.New("it names no tool")
	}
	if err != nil {
		return BrowserCall{}, fmt.Errorf("%s names no browser call as {\"tool\", \"arguments\"}: %w: %s", file,
			err, raw)
	}
	if call.Arguments == nil {
		call.Arguments = map[string]any{}
	}
	return call, os.Remove(file)
}

// takesTold is what the engine's brief says of a browser a person can take
// (sandbox.BrowserOutcome.Brief), and of no other.
const takesTold = "can take control of your browser from the dashboard"

// toldOfTakes reports whether the run's standing instructions tell it a
// person can take its browser.
func toldOfTakes(args codingArgs) (bool, error) {
	if args.systemFile == "" {
		return false, errors.New("the run was handed no system prompt")
	}
	raw, err := os.ReadFile(args.systemFile)
	if err != nil {
		return false, err
	}
	return strings.Contains(string(raw), takesTold), nil
}
