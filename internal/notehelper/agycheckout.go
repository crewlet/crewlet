package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

// runAgyNested is one firing of an Antigravity CLI run's second PreInvocation
// hook (internal/sandbox/executor's agyCheckouts): 1.5.30 loads a repository's
// instructions from the `--add-dir` roots it starts with and from no other
// directory (measured), so a checkout cloned during the turn reaches it from
// the next start as a root, and this turn through the request's injected
// system message ([agyNestedContext]). The launch claimed every checkout the
// run started with (the runner's script writes them into the state's
// handed file), so a firing hands only what was cloned since. A SUB-AGENT'S
// FIRING HANDS NOTHING, as a checkout is handed once, and its main agent's next
// request would find it handed. Every failure exits 0 with nothing on stdout,
// its trouble on stderr.
func runAgyNested(ctx context.Context, f flags, stdin io.Reader, stdout, stderr io.Writer,
	_ func(string) string) int {
	var in agyHookInput
	raw, err := io.ReadAll(io.LimitReader(stdin, agyInputBytes))
	if err != nil || json.Unmarshal(raw, &in) != nil {
		fmt.Fprintln(stderr, "notehelper: the hook's input is not the JSON object Antigravity CLI hands a hook")
		return exitDone
	}
	if in.Event != "PreInvocation" || in.Conversation != in.Root {
		return exitDone
	}
	c, err := readNested(f.config)
	if err != nil {
		fmt.Fprintf(stderr, "notehelper: the nested config: %v\n", err)
		return exitDone
	}
	handed, skipped, err := handNested(ctx, c, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "notehelper: handing a checkout: %v\n", err)
	}
	answer := agyNestedContext(handed, skipped)
	if answer == "" {
		return exitDone
	}
	out, _ := json.Marshal(map[string]any{"injectSteps": []any{map[string]any{
		"systemMessage": map[string]string{"systemMessage": answer}}}})
	_, _ = stdout.Write(append(out, '\n'))
	return exitDone
}

// agyNestedContext is the checkouts handed as one system message: each
// checkout's files under a line naming its root, each framed as 1.5.30 frames
// a root's rule it loads, `<RULE[<path>]>` to `</RULE[<path>]>` (measured),
// within [framedCost]'s frame; then what the firing left out
// ([skippedListing]).
func agyNestedContext(handed []handedCheckout, skipped []string) string {
	var blocks []string
	for _, h := range handed {
		if len(h.parts) == 0 {
			continue
		}
		files := []string{"Instructions of " + h.root + ", cloned during this turn:"}
		for _, p := range h.parts {
			files = append(files, "<RULE["+p.path+"]>\n"+p.text+"\n</RULE["+p.path+"]>")
		}
		blocks = append(blocks, strings.Join(files, "\n\n"))
	}
	return strings.Join(appendNonEmpty(blocks, skippedListing(skipped)), "\n\n")
}
