package main

import (
	"context"
	"fmt"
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

// askNode runs ask, one git of the import's that talks to the node, under the
// environment it hands it, and runs it again after each wait the node asks for
// (nodeAskedWait), up to imp.refusedFor of waiting. what names the request in
// the line that tells the person of a wait. Any other failure is the answer.
//
// ASKING AGAIN CANNOT LAND A PUSH TWICE: git reads the node's refs afresh and
// sends only what they lack, so a step that did land is up to date, and one
// landing meanwhile has moved its ref past the value this push names, which the
// node refuses. A push cut off with no answer is no 503, and ends the import.
func (imp *importer) askNode(ctx context.Context, what string, ask func(env []string) error) error {
	var waited time.Duration
	for {
		trace, err := os.CreateTemp(imp.work, "answers-")
		if err != nil {
			return fmt.Errorf("make the file git writes the node's answers to: %w", err)
		}
		_ = trace.Close() // empty: git opens it by name
		failed := ask(tracingAnswers(imp.g.targetEnv(), trace.Name()))
		answers, err := os.ReadFile(trace.Name())
		_ = os.Remove(trace.Name())
		if failed == nil {
			return nil
		}
		wait := nodeAskedWait(string(answers))
		switch {
		case err != nil || wait == 0:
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

// tracingAnswers is env with git's own trace of its HTTP headers written to
// file: git reads no Retry-After and prints a refusal's words alone, so the
// trace is where a program finds the status and the header. No body is traced,
// and git redacts the credential (GIT_TRACE_REDACT, pinned on).
//
// A person tracing git themselves keeps their trace, as git writes only one, and
// the import then waits for nothing. (GIT_CURL_VERBOSE outranks file by itself.)
func tracingAnswers(env []string, file string) []string {
	for _, kv := range slices.Backward(env) {
		if v, ok := strings.CutPrefix(kv, "GIT_TRACE_CURL="); ok {
			if v != "" && v != "0" && !strings.EqualFold(v, "false") {
				return env
			}
			break
		}
	}
	return append(env, "GIT_TRACE_CURL="+file, "GIT_TRACE_CURL_NO_DATA=1", "GIT_TRACE_REDACT=1")
}

// nodeAskedWait is how long the node asks a git to wait before it asks again,
// read from trace, git's trace of the answers' headers ([tracingAnswers]): the
// last answer's Retry-After where that answer is a 503 the engine marks its own
// (httpjson.Marked; a proxy's says nothing of the node), and zero otherwise.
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
