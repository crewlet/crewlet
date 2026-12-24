package main

import (
	"context"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/statelog"
)

// importRefusedFor is the most one request of an import waits for a node that
// refuses it for now, over all its tries: ten of the longest wait a node names
// (host.StoppingRetryAfter, 30 s), which a restart, a broker election and a
// spell of busy git slots pass within. A node still refusing after that needs
// its operator, and the same command run again resumes.
const importRefusedFor = 5 * time.Minute

// askNode runs ask, one git of the import's that talks to the node, over the
// call it hands it (the environment and the trace; ask adds the rest), and runs
// it again after each wait the node asks for (nodeAskedWait), up to
// imp.refusedFor of waiting. what names the request in the line that tells the
// person of a wait. Any other failure is the answer.
//
// ASKING AGAIN CANNOT LAND A PUSH TWICE, NOR UNDO ANYBODY'S: git reads the node's
// refs afresh and no step is forced, so a step that did land is up to date, and
// one somebody has pushed over since is refused, which ends the import. A push
// cut off with no answer is no 503, and ends it too.
func (imp *importer) askNode(ctx context.Context, what string, ask func(node gitCall) error) error {
	var waited time.Duration
	for {
		answers, failed, err := imp.tracing(ask)
		if err != nil {
			return err
		}
		if failed == nil {
			return nil
		}
		wait := nodeAskedWait(answers)
		switch {
		case wait == 0:
			return failed
		case waited+wait > imp.refusedFor:
			if waited == 0 {
				return failed
			}
			return fmt.Errorf("%w\nthe node still refused it for now after %s of waiting", failed,
				statelog.SpokenWait(waited))
		}
		fmt.Fprintf(imp.stderr, "%s: the node cannot take it right now (503) and asks for %s: asking again then\n",
			what, statelog.SpokenWait(wait))
		if !imp.sleep(ctx, wait) {
			return fmt.Errorf("interrupted while waiting to ask the node again: %w", failed)
		}
		waited += wait
	}
}

// tracing runs ask once, answering git's own trace of its HTTP headers beside
// ask's failure: git reads no Retry-After and prints a refusal's words alone, so
// the trace is where a program finds the status and the header.
//
// THE TRACE HOLDS WHAT THE PERSON'S GIT SENDS (a header of their configuration,
// the address), so it goes nowhere but nodeAskedWait: its file has no name from
// before git starts, and is gone with its descriptor however the import ends.
func (imp *importer) tracing(ask func(node gitCall) error) (answers string, failed, err error) {
	file, err := os.CreateTemp(imp.work, "answers-")
	if err != nil {
		return "", nil, fmt.Errorf("make the file git traces the node's answers to: %w", err)
	}
	defer func() { _ = file.Close() }()
	if err = os.Remove(file.Name()); err != nil {
		return "", nil, fmt.Errorf("unlink the file git traces the node's answers to: %w", err)
	}
	if failed = ask(gitCall{env: tracingAnswers(imp.g.targetEnv()), trace: file}); failed == nil {
		return "", nil, nil
	}
	// From the start, whatever offset git left the descriptor they share at.
	read, err := io.ReadAll(io.NewSectionReader(file, 0, math.MaxInt64))
	if err != nil {
		return "", failed, nil // git's failure is the answer; its trace only told a wait
	}
	return string(read), failed, nil
}

// tracingAnswers is env with git's trace of its HTTP headers written to
// [gitTraceFD]: no body, and the credential redacted, whatever env said of either.
//
// A person tracing git themselves keeps their trace, as git writes only one, and
// the import then waits for nothing. (GIT_CURL_VERBOSE outranks ours by itself.)
func tracingAnswers(env []string) []string {
	for _, kv := range slices.Backward(env) {
		if v, ok := strings.CutPrefix(kv, "GIT_TRACE_CURL="); ok {
			if v != "" && v != "0" && !strings.EqualFold(v, "false") {
				return env
			}
			break
		}
	}
	return append(env, "GIT_TRACE_CURL="+strconv.Itoa(gitTraceFD), "GIT_TRACE_CURL_NO_DATA=1", "GIT_TRACE_REDACT=1")
}

// nodeAskedWait is how long the node asks a git to wait before it asks again,
// read from trace, git's trace of the answers' headers ([tracingAnswers]): the
// last answer's Retry-After where that answer is a 503 the engine marks its own
// (httpjson.Marked; a proxy's says nothing of the node), and zero otherwise, a
// trace this cannot read among them.
func nodeAskedWait(trace string) time.Duration {
	status, header := 0, http.Header{}
	for line := range strings.Lines(trace) {
		_, received, ok := strings.Cut(line, "<= Recv header: ")
		if !ok {
			continue
		}
		received = strings.TrimSpace(received)
		if strings.HasPrefix(received, "HTTP/") {
			// ANOTHER ANSWER BEGINS: a 401 comes before every credential.
			status, header = 0, http.Header{}
			if fields := strings.Fields(received); len(fields) > 1 {
				status, _ = strconv.Atoi(fields[1])
			}
			continue
		}
		if name, value, ok := strings.Cut(received, ":"); ok {
			header.Add(name, strings.TrimSpace(value))
		}
	}
	if status != http.StatusServiceUnavailable || !httpjson.Marked(header) {
		return 0
	}
	return retryAfter(header)
}
