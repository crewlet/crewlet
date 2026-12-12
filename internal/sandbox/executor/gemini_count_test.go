package executor_test

import (
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/prereqtest"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/shellword"
)

// geminiResponseAttr is how Gemini CLI 0.70.0's OTLP/HTTP JSON export names an
// answered request's log record (measured), and geminiRequestAttr a request's.
const (
	geminiResponseAttr = `{"key":"event.name","value":{"stringValue":"gemini_cli.api_response"}}`
	geminiRequestAttr  = `{"key":"event.name","value":{"stringValue":"gemini_cli.api_request"}}`
)

// otlpLogs is an export of responses answered requests' log records, each
// beside its request's.
func otlpLogs(responses int) string {
	var records []string
	for range responses {
		records = append(records, `{"attributes":[`+geminiRequestAttr+`]}`, `{"attributes":[`+geminiResponseAttr+`]}`)
	}
	return otlpRecords(records...)
}

// otlpRecords is an export of records.
func otlpRecords(records ...string) string {
	return `{"resourceLogs":[{"scopeLogs":[{"logRecords":[` + strings.Join(records, ",") + `]}]}]}`
}

// countReceiver is one receiver started under node in dir: its address, its
// token, its pid, its counter's path, and a client that keeps no connection
// open, so no goroutine of its outlives the case (requireNoStrays).
type countReceiver struct {
	cmd                *exec.Cmd
	exited             chan struct{}
	stderr             *bytes.Buffer
	client             *http.Client
	base, token, count string
	pid                int
}

// startCountReceiver starts gemini_count.mjs over dir's counter and waits for
// it to say where it listens. With held set, gemini_count_held_probe.mjs is
// loaded first, and says on SIGUSR2 in held what the receiver holds.
func startCountReceiver(t *testing.T, dir, held string) *countReceiver {
	t.Helper()
	port, count := filepath.Join(dir, "port"), filepath.Join(dir, "count.json")
	_ = os.Remove(port)
	args := []string{"gemini_count.mjs", port, count}
	if held != "" {
		args = append([]string{"--expose-gc", "--import", "./gemini_count_held_probe.mjs"}, args...)
	}
	cmd := exec.CommandContext(t.Context(), geminiNode(t), args...) //nolint:gosec // the receiver under test
	if held != "" {
		cmd.Env = append(os.Environ(), "CREWLET_TEST_HELD="+held)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("starting the receiver: %v", err)
	}
	exited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(exited) }()
	t.Cleanup(func() { _ = cmd.Process.Kill(); <-exited })
	waitForFile(t, port, "the receiver to listen")
	raw, err := os.ReadFile(port)
	if err != nil {
		t.Fatal(err)
	}
	fields := strings.Fields(string(raw))
	if len(fields) != 3 || len(fields[1]) < 32 {
		t.Fatalf("the receiver says it listens at %q, want a port, a token of 128 bits or more and a pid", raw)
	}
	pid, _ := strconv.Atoi(fields[2])
	return &countReceiver{
		cmd:    cmd,
		exited: exited,
		stderr: &stderr,
		client: &http.Client{Transport: &http.Transport{DisableKeepAlives: true}},
		base:   "http://127.0.0.1:" + fields[0],
		token:  fields[1],
		count:  count,
		pid:    pid,
	}
}

// ended waits for r to exit, answering its exit code and what it said.
func (r *countReceiver) ended(t *testing.T) (int, string) {
	t.Helper()
	select {
	case <-r.exited:
		return r.cmd.ProcessState.ExitCode(), r.stderr.String()
	case <-time.After(10 * time.Second): //fixedwait:liveness
		t.Fatal("the receiver still runs 10 s after the request it was to end on")
		return 0, ""
	}
}

// send sends body to path on r, answering the status, or 0 where no answer came.
func (r *countReceiver) send(t *testing.T, method, path, contentType string, body io.Reader, gzipped bool) int {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, r.base+path, body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("content-type", contentType)
	if gzipped {
		req.Header.Set("content-encoding", "gzip")
	}
	res, err := r.client.Do(req)
	if err != nil {
		return 0
	}
	_ = res.Body.Close()
	return res.StatusCode
}

// post sends body to path on r, answering the status.
func (r *countReceiver) post(t *testing.T, method, path, contentType string, body io.Reader, gzipped bool) int {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, r.base+path, body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("content-type", contentType)
	if gzipped {
		req.Header.Set("content-encoding", "gzip")
	}
	res, err := r.client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	_ = res.Body.Close()
	return res.StatusCode
}

// logs posts an export of n responses to r's logs path.
func (r *countReceiver) logs(t *testing.T, n int) {
	t.Helper()
	if status := r.post(t, http.MethodPost, "/"+r.token+"/v1/logs", "application/json", strings.NewReader(otlpLogs(n)),
		false); status != http.StatusOK {
		t.Fatalf("an export of %d responses was answered %d", n, status)
	}
}

// counted is r's counter as its file holds it, and the file's size.
func (r *countReceiver) counted(t *testing.T) (string, int) {
	t.Helper()
	raw, err := os.ReadFile(r.count)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(raw)), len(raw)
}

func countIs(n, undecided int) string {
	return fmt.Sprintf(`{"started":true,"requests":%d,"undecided":%d}`, n, undecided)
}

// THE GEMINI COUNT RECEIVER COUNTS EACH RESPONSE AND KEEPS A COUNTER, NEVER A
// RECORD: an export's answered requests (never a request's record) add to one
// line, rewritten whole, nothing undecided, whose size is the
// same after one export and after five hundred, with nothing else written
// beside it; traces and metrics count nothing; and a gzipped export counts as
// plain.
//
// Mutation: append a line an export, count the request records, or count
// traces, and a check goes red.
func TestTheGeminiCountReceiverCountsEachResponseAndKeepsACounter(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	r := startCountReceiver(t, dir, "")
	if got, _ := r.counted(t); got != countIs(0, 0) {
		t.Fatalf("a receiver that listens holds %q, want it started at 0", got)
	}
	r.logs(t, 3)
	got, first := r.counted(t)
	if got != countIs(3, 0) {
		t.Fatalf("one export of 3 responses holds %q", got)
	}
	for range 500 {
		r.logs(t, 3)
	}
	got, later := r.counted(t)
	if got != countIs(1503, 0) || first != len(countIs(3, 0))+1 || later != len(countIs(1503, 0))+1 || later > 64 {
		t.Fatalf("after 501 exports the counter holds %q in %d bytes (%d after one), want 1503 in its one line",
			got, later, first)
	}
	for _, signal := range []string{"traces", "metrics"} {
		if status := r.post(t, http.MethodPost, "/"+r.token+"/v1/"+signal, "application/json",
			strings.NewReader(otlpLogs(4)), false); status != http.StatusOK {
			t.Errorf("an export of %s was answered %d", signal, status)
		}
	}
	var zipped bytes.Buffer
	zw := gzip.NewWriter(&zipped)
	_, _ = zw.Write([]byte(otlpLogs(2)))
	_ = zw.Close()
	if status := r.post(t, http.MethodPost, "/"+r.token+"/v1/logs", "application/json", &zipped, true); status != http.StatusOK {
		t.Errorf("a gzipped export was answered %d", status)
	}
	if got, _ := r.counted(t); got != countIs(1505, 0) {
		t.Fatalf("after traces, metrics and a gzipped export of 2 the counter holds %q, want 1505", got)
	}

	entries, _ := os.ReadDir(dir)
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if !slices.Equal(names, []string{"count.json", "port"}) {
		t.Errorf("the receiver's directory holds %v, want its counter and where it listens alone", names)
	}
}

// THE GEMINI COUNT RECEIVER HOLDS NONE OF A BODY FAR PAST ANY BUFFER: what it
// holds live, read off the probe before the body and again while the body's
// last bytes are still being sent, grows by under an eighth of the body, and
// the export is counted. Its RSS cannot decide it: node drops each chunk it has
// read, but its bytes stay in RSS until the collector runs (#2409). Even read
// mid-stream, a receiver holding the body holds all but what the socket's
// buffers still carry, a few MiB of the 64.
//
// Mutation: keep each chunk the body hands the scan, and the case goes red.
func TestTheGeminiCountReceiverHoldsNoneOfALongBody(t *testing.T) {
	t.Parallel()
	held := filepath.Join(t.TempDir(), "held")
	r := startCountReceiver(t, t.TempDir(), held)
	holds := func() int {
		t.Helper()
		_ = os.Remove(held)
		if err := r.cmd.Process.Signal(syscall.SIGUSR2); err != nil {
			t.Fatalf("asking the receiver what it holds: %v", err)
		}
		waitForFile(t, held, "the receiver to say what it holds")
		raw, err := os.ReadFile(held)
		n, _ := strconv.Atoi(strings.TrimSpace(string(raw)))
		if err != nil || n <= 0 {
			t.Fatalf("the receiver's holding could not be read (%v): %q", err, raw)
		}
		return n
	}
	r.logs(t, 1)
	const bodyMiB = 64
	before := holds()
	pr, pw := io.Pipe()
	done := make(chan int, 1)
	go func() {
		status := 0
		if res, err := r.client.Post(r.base+"/"+r.token+"/v1/logs", "application/json", pr); err == nil { //nolint:noctx // ends with the body
			status = res.StatusCode
			_ = res.Body.Close()
		}
		done <- status
	}()
	head, tail, _ := strings.Cut(otlpLogs(2), `"logRecords":[`)
	_, _ = io.WriteString(pw, head+`"logRecords":[{"body":{"stringValue":"`)
	chunk := bytes.Repeat([]byte("x"), 1<<20)
	for range bodyMiB {
		if _, err := pw.Write(chunk); err != nil {
			t.Fatalf("streaming the body: %v", err)
		}
	}
	if grew := holds() - before; grew > bodyMiB<<20/8 {
		t.Errorf("the receiver held %d KiB, then grew by %d KiB with %d MiB of one body sent, want it to hold none of the body",
			before>>10, grew>>10, bodyMiB)
	}
	_, _ = io.WriteString(pw, `"}},`+tail)
	_ = pw.Close()
	if status := <-done; status != http.StatusOK {
		t.Fatalf("the long export was answered %d", status)
	}
	if got, _ := r.counted(t); got != countIs(3, 0) {
		t.Fatalf("after a %d MiB export of 2 responses the counter holds %q, want 3", bodyMiB, got)
	}
}

// THE GEMINI COUNT RECEIVER COUNTS NOTHING IT WAS NOT SENT AS AN EXPORT, AND
// LIVES ON: a request without its token (wrong, cut short, none) is refused and
// changes nothing, so nothing outside the run can sway its count; a logs body
// bearing it, read whole but not one JSON object, is refused and holds as many
// requests undecided as it names, the most it can hold; and the next export
// still counts.
//
// Mutation: compare the token loosely, act on a request without the token,
// count a body that is not one object, or doubt none of it, and a row goes red.
func TestTheGeminiCountReceiverCountsNothingItWasNotSent(t *testing.T) {
	t.Parallel()
	r := startCountReceiver(t, t.TempDir(), "")
	r.logs(t, 1)
	wrong := strings.Repeat("0", len(r.token))
	logs := "/" + r.token + "/v1/logs"
	undecided := 0
	for _, c := range []struct {
		name, method, path, contentType, body string
		want, doubt                           int
	}{
		{"a wrong token", http.MethodPost, "/" + wrong + "/v1/logs", "application/json", otlpLogs(5), 404, 0},
		{"a token cut short", http.MethodPost, "/" + r.token[:len(r.token)-1] + "/v1/logs", "application/json", otlpLogs(5), 404, 0},
		{"no token", http.MethodPost, "/v1/logs", "application/json", otlpLogs(5), 404, 0},
		{"a wrong token on another signal", http.MethodPost, "/" + wrong + "/v1/profiles", "application/json", otlpLogs(5), 404, 0},
		{"a wrong token's GET", http.MethodGet, "/" + wrong + "/v1/logs", "application/json", "", 404, 0},
		{"a wrong token's protobuf", http.MethodPost, "/" + wrong + "/v1/logs", "application/x-protobuf", otlpLogs(5), 404, 0},
		{"not one object", http.MethodPost, logs, "application/json", "[" + otlpLogs(5) + "]", 400, 5},
		{"an object cut off", http.MethodPost, logs, "application/json", strings.TrimSuffix(otlpLogs(5), "}"), 400, 5},
		{"words around it", http.MethodPost, logs, "application/json", "x" + otlpLogs(4) + "x", 400, 4},
		{"words naming nothing", http.MethodPost, logs, "application/json", "nothing to count", 400, 0},
	} {
		if status := r.post(t, c.method, c.path, c.contentType, strings.NewReader(c.body), false); status != c.want {
			t.Errorf("%s: answered %d, want %d", c.name, status, c.want)
		}
		undecided += c.doubt
		if got, _ := r.counted(t); got != countIs(1, undecided) {
			t.Fatalf("%s: the counter holds %q, want %q", c.name, got, countIs(1, undecided))
		}
	}
	r.logs(t, 2)
	if got, _ := r.counted(t); got != countIs(3, undecided) {
		t.Fatalf("after an export of 2 the counter holds %q, want %q", got, countIs(3, undecided))
	}
	if err := r.cmd.Process.Signal(syscall.Signal(0)); err != nil {
		t.Fatalf("the receiver did not live through what it refused: %v", err)
	}
}

// A GEMINI COUNT RECEIVER ENDS ON A REQUEST BEARING ITS TOKEN THAT IT COULD NOT
// READ WHOLE: another signal, another method, a logs body of another content
// type, a gzip that does not inflate, or one its sender cut off may hold any
// number of responses, so the count is no longer known. The receiver says why
// and exits 3, its count as it was, for the run's guard to end the run.
//
// Mutation: answer and live on, or count what it could read of such a request,
// and a row goes red.
func TestAGeminiCountReceiverEndsOnAnExportItCannotRead(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, method, signal, contentType string
		gzipped, cut                      bool
	}{
		{name: "another signal", method: http.MethodPost, signal: "v1/profiles", contentType: "application/json"},
		{name: "a GET", method: http.MethodGet, signal: "v1/logs", contentType: "application/json"},
		{name: "a PUT", method: http.MethodPut, signal: "v1/logs", contentType: "application/json"},
		{name: "protobuf", method: http.MethodPost, signal: "v1/logs", contentType: "application/x-protobuf"},
		{name: "a gzip that does not inflate", method: http.MethodPost, signal: "v1/logs", contentType: "application/json", gzipped: true},
		{name: "a body cut off", method: http.MethodPost, signal: "v1/logs", contentType: "application/json", cut: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := startCountReceiver(t, t.TempDir(), "")
			if c.cut {
				conn, err := net.Dial("tcp", strings.TrimPrefix(r.base, "http://"))
				if err != nil {
					t.Fatal(err)
				}
				body := otlpLogs(5)
				fmt.Fprintf(conn, "POST /%s/v1/logs HTTP/1.1\r\nHost: x\r\nContent-Type: application/json\r\n"+
					"Content-Length: %d\r\n\r\n%s", r.token, len(body)+10, body)
				_ = conn.Close()
			} else {
				r.send(t, c.method, "/"+r.token+"/"+c.signal, c.contentType, strings.NewReader(otlpLogs(5)), c.gzipped)
			}
			code, said := r.ended(t)
			if code != 3 || !strings.Contains(said, "can no longer be counted") {
				t.Errorf("the receiver exited %d saying %q, want 3 and that the requests can no longer be counted",
					code, said)
			}
			if got, _ := r.counted(t); got != countIs(0, 0) {
				t.Errorf("the counter holds %q, want nothing counted of what was not read", got)
			}
		})
	}
}

// A GEMINI EXPORT NAMING A RESPONSE IN A SHAPE THE SCAN DOES NOT READ IS
// UNDECIDED: a body naming gemini_cli.api_response more often than its records
// carry the attribute the scan counts holds a record of another shape, so each
// name past the matches is a response the count may have missed, never none.
//
// Mutation: drop the name count, and the body reads as one response, certain.
func TestAGeminiExportNamingAResponseOtherwiseIsUndecided(t *testing.T) {
	t.Parallel()
	r := startCountReceiver(t, t.TempDir(), "")
	export := otlpRecords(`{"attributes":[`+geminiResponseAttr+`]}`,
		`{"attributes":[{"key":"event.name","value":{"stringValue":"gemini_cli.api_response","kind":1}}]}`,
		`{"body":{"stringValue":"saw gemini_cli.api_response"}}`)
	if status := r.post(t, http.MethodPost, "/"+r.token+"/v1/logs", "application/json", strings.NewReader(export),
		false); status != http.StatusOK {
		t.Fatalf("the export was answered %d", status)
	}
	if got, _ := r.counted(t); got != countIs(1, 2) {
		t.Fatalf("an export of one response read and two names past it holds %q, want 1 counted and 2 undecided", got)
	}
}

// A GEMINI EXPORT'S RESPONSE ACROSS THE GUNZIP'S CHUNKS IS COUNTED ONCE: node's
// gunzip hands its output on in 16 KiB chunks, so a gzipped export whose
// response attribute starts 30 bytes before the 16,384th byte reaches the scan
// split across two of them, and is counted, as is the name it carries.
//
// Mutation: drop the check across a chunk's edge, and the response is missed.
func TestAGeminiResponseAcrossTheGunzipsChunksIsCountedOnce(t *testing.T) {
	t.Parallel()
	r := startCountReceiver(t, t.TempDir(), "")
	const edge = 16384
	head := `{"resourceLogs":[{"scopeLogs":[{"logRecords":[{"body":{"stringValue":"`
	mid := `"}},{"attributes":[`
	pad := edge - 30 - len(head) - len(mid)
	export := head + strings.Repeat("x", pad) + mid + geminiResponseAttr + `]}]}]}]}`
	if at := strings.Index(export, geminiResponseAttr); at != edge-30 {
		t.Fatalf("the premise: the attribute starts at %d, want %d", at, edge-30)
	}
	var zipped bytes.Buffer
	zw := gzip.NewWriter(&zipped)
	_, _ = zw.Write([]byte(export))
	_ = zw.Close()
	if status := r.post(t, http.MethodPost, "/"+r.token+"/v1/logs", "application/json", &zipped, true); status != http.StatusOK {
		t.Fatalf("the export was answered %d", status)
	}
	if got, _ := r.counted(t); got != countIs(1, 0) {
		t.Fatalf("a response across the gunzip's 16 KiB edge holds %q, want it counted once", got)
	}
}

// THE GEMINI COUNT RECEIVER CLOSES A CONNECTION THAT SENDS NOTHING, so no number
// of idle connections from any local process keeps an export out: with 64
// connections held open sending nothing and one sending its headers a byte at a
// time, an export is answered and counted, and an idle connection is closed
// within 6 s: the headers' 2 s and the half-second check, where node's default
// would hold it for the whole request's 10 s.
//
// Mutation: cap the connections, or leave node's header timeout, and a check
// goes red.
func TestTheGeminiCountReceiverClosesConnectionsThatSendNothing(t *testing.T) {
	t.Parallel()
	r := startCountReceiver(t, t.TempDir(), "")
	addr := strings.TrimPrefix(r.base, "http://")
	var idle []net.Conn
	for range 64 {
		conn, err := net.Dial("tcp", addr)
		if err != nil {
			t.Fatalf("opening an idle connection: %v", err)
		}
		idle = append(idle, conn)
	}
	t.Cleanup(func() {
		for _, c := range idle {
			_ = c.Close()
		}
	})
	slow, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer slow.Close()
	_, _ = slow.Write([]byte("PO"))
	r.logs(t, 2)
	if got, _ := r.counted(t); got != countIs(2, 0) {
		t.Fatalf("beside 65 idle connections an export of 2 holds %q", got)
	}
	// A BOUND, NOT WHAT DECIDES: the receiver closing the connection does.
	_ = idle[0].SetReadDeadline(time.Now().Add(6 * time.Second))
	// CLOSED, its 408 read or not: reading to the end ends, never at the bound.
	var timeout net.Error
	if said, err := io.ReadAll(idle[0]); errors.As(err, &timeout) && timeout.Timeout() {
		t.Errorf("an idle connection was still open after 6 s, having said %q", said)
	}
}

// A GEMINI COUNT RECEIVER THAT CANNOT WRITE ITS COUNTER ENDS AT ONCE, saying so,
// before it says where it listens, so the run's script refuses the run.
//
// Mutation: listen on though the counter cannot be written, and the check goes
// red.
func TestAGeminiCountReceiverThatCannotWriteEnds(t *testing.T) {
	t.Parallel()
	broken := t.TempDir()
	if err := os.Mkdir(filepath.Join(broken, "count.json.next"), 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), geminiNode(t), "gemini_count.mjs", filepath.Join(broken, "port"), //nolint:gosec // the receiver under test
		filepath.Join(broken, "count.json"))
	out, err := cmd.CombinedOutput()
	if code := cmd.ProcessState.ExitCode(); err == nil || code != 2 || !strings.Contains(string(out), "count could not be written") {
		t.Fatalf("a receiver that cannot write its counter exited %d (%v): %s", code, err, out)
	}
	if _, err := os.Stat(filepath.Join(broken, "port")); !os.IsNotExist(err) {
		t.Errorf("a receiver that cannot write its counter said where it listens (%v)", err)
	}
}

// A CAPPED GEMINI RUN IS COUNTED OFF ITS RECEIVER, AND ENDED WHERE IT IS LOST:
// the run's script starts the receiver before Gemini CLI, hands Gemini CLI its
// address, and stops it once Gemini CLI exits, so a run's exports are its
// count; and where the receiver ends while Gemini CLI runs, the guard ends
// Gemini CLI, and the child it relaunched itself as, though both ignore
// SIGTERM, leaving no process of it, and the run is never a success, saying
// why.
//
// Mutation: hand Gemini CLI no address, leave the receiver running, drop the
// guard, spare the child, or let the loss pass, and a check goes red.
func TestACappedGeminiRunIsCountedOffItsReceiverAndEndedWhereItIsLost(t *testing.T) {
	t.Parallel()
	const export = `node -e 'fetch(process.env.GEMINI_TELEMETRY_OTLP_ENDPOINT + "/v1/logs", {method: "POST", ` +
		`headers: {"content-type": "application/json"}, body: process.argv[1]}).then((r) => process.exit(r.ok ? 0 : 1))' `
	capped := sandbox.RunRequest{Brief: "go", Model: "gemini-2.5-pro", Limits: sandbox.Limits{MaxTurns: 5}}

	runner, box := geminiBox(t, export+shellword.Quote(otlpLogs(3))+` || exit 7
echo '{"type":"result","status":"success"}'
`)
	handle, err := runner.Start(t.Context(), box, capped)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	awaitOver(t, runner, box, handle, time.Minute, "a stand-in that exports once takes a second")
	handle.TurnCap = 2
	res, err := runner.Collect(t.Context(), box, handle, queue.NewAnswerBudget(nil))
	if err != nil || res.Success || !res.TurnCapExceeded {
		t.Errorf("a run that exported 3 responses under a cap of 2 collected as success %v, exceeded %v (%v): %s",
			res.Success, res.TurnCapExceeded, err, res.Error)
	}
	receiverGone(t, box)

	// AS 0.70.0 RUNS: a parent that relaunched itself as a child, here both
	// deaf to SIGTERM, so only the guard's SIGKILL of each ends them.
	runner, box = geminiBox(t, `trap '' TERM
sh -c 'echo $$ > "$HOME/child"; exec sleep 600' &
echo $$ > "$HOME/parent"; : > "$HOME/working"; wait`)
	handle, err = runner.Start(t.Context(), box, capped)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	waitForFile(t, filepath.Join(box.Home(), "working"), "the stand-in to work")
	if err := syscall.Kill(receiverPID(t, box), syscall.SIGKILL); err != nil {
		t.Fatalf("killing the receiver: %v", err)
	}
	awaitOver(t, runner, box, handle, time.Minute, "the guard ends Gemini CLI within a second of its receiver")
	res, err = runner.Collect(t.Context(), box, handle, queue.NewAnswerBudget(nil))
	if err != nil || res.Success || !strings.Contains(res.Error, "could no longer be counted") {
		t.Errorf("a run whose receiver was killed collected as success %v, error %q (%v); want a failure saying "+
			"its requests could no longer be counted", res.Success, res.Error, err)
	}
	for _, who := range []string{"parent", "child"} {
		pid, err := strconv.Atoi(strings.TrimSpace(boxFile(t, box, filepath.Join(box.Home(), who))))
		if err != nil {
			t.Fatalf("the stand-in's %s pid: %v", who, err)
		}
		if running(t, pid) {
			t.Errorf("Gemini CLI's %s, %d, still runs after the guard ended the run", who, pid)
		}
	}
}

// running reports whether pid is a process that has not exited: a zombie no
// init reaped, as a box without one leaves, is not running.
func running(t *testing.T, pid int) bool {
	t.Helper()
	if syscall.Kill(pid, 0) != nil {
		return false
	}
	ps := prereqtest.OnPath(t, "ps", "a process's state is read off ps", "install procps")
	out, err := exec.CommandContext(t.Context(), ps, "-o", "stat=", "-p", strconv.Itoa(pid)).Output()
	state := strings.TrimSpace(string(out))
	return err == nil && state != "" && !strings.HasPrefix(state, "Z")
}

// A CAPPED GEMINI RUN IS NEVER COUNTED AS FINE ON AN EXPORT ITS RECEIVER COULD
// NOT COUNT. One it could not read whole (here, protobuf) ends the receiver, so
// the guard ends the run as it ends one whose receiver died, the run saying its
// requests could no longer be counted. One it read whole but could not count
// holds the responses it names undecided: the live count and the collection
// judge the run by them, so a run whose undecided may take it past its cap is
// ended by the watch and fails saying so, and only one within its cap even if
// every one of them was a request is judged within it.
//
// Mutation: answer and live on after the unreadable export, or drop the
// counter's undecided from the count or the verdict, and a check goes red.
func TestACappedGeminiRunIsNeverCountedFineOnAnExportItsReceiverCouldNotCount(t *testing.T) {
	t.Parallel()
	post := func(contentType, body string) string {
		return `node -e 'fetch(process.env.GEMINI_TELEMETRY_OTLP_ENDPOINT + "/v1/logs", {method: "POST", headers: ` +
			`{"content-type": "` + contentType + `"}, body: process.argv[1]}).catch(() => {}).finally(() => process.exit(0))' ` +
			shellword.Quote(body)
	}
	capped := sandbox.RunRequest{Brief: "go", Model: "gemini-2.5-pro", Limits: sandbox.Limits{MaxTurns: 5}}

	runner, box := geminiBox(t, post("application/x-protobuf", otlpLogs(3))+`
: > "$HOME/working"; exec sleep 600`)
	handle, err := runner.Start(t.Context(), box, capped)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	awaitOver(t, runner, box, handle, time.Minute, "the guard ends Gemini CLI once its receiver ends on the export")
	res, err := runner.Collect(t.Context(), box, handle, queue.NewAnswerBudget(nil))
	if err != nil || res.Success || !strings.Contains(res.Error, "could no longer be counted") {
		t.Errorf("an unreadable export collected as success %v, error %q (%v); want the run ended, its requests "+
			"no longer counted", res.Success, res.Error, err)
	}

	runner, box = geminiBox(t, post("application/json", "["+otlpLogs(3)+"]")+`
echo '{"type":"result","status":"success"}'`)
	handle, err = runner.Start(t.Context(), box, capped)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	awaitOver(t, runner, box, handle, time.Minute, "a stand-in that exports once takes a second")
	for turnCap, past := range map[int]bool{2: true, 3: false} {
		handle.TurnCap = turnCap
		live, err := executor.Watch(runner, runner.Count(handle)).Read(t.Context(), box)
		if err != nil || live.Undecided != 3 || live.PastCap(turnCap) != past {
			t.Errorf("under a cap of %d the live count reads %+v (%v), want 3 undecided, past the cap %v", turnCap, live,
				err, past)
		}
		res, err := runner.Collect(t.Context(), box, handle, queue.NewAnswerBudget(nil))
		doubted := strings.Contains(res.Error, "leaves out up to 3 more its counter was sent but could not count")
		if err != nil || res.Success == past || doubted != past {
			t.Errorf("under a cap of %d an export of 3 it could not count collected as success %v, error %q (%v)",
				turnCap, res.Success, res.Error, err)
		}
	}
}

// A GEMINI RUN WHOSE COUNT WAS LOST IS NEVER A SUCCESS, whatever Gemini CLI
// reported: the script's line saying the receiver ended while Gemini CLI ran
// fails a run that reported success, and says why.
//
// Mutation: let a reported success stand beside the line, and the check goes
// red.
func TestAGeminiRunWhoseCountWasLostIsNeverASuccess(t *testing.T) {
	t.Parallel()
	res := executor.GeminiCLI{}.Parse([]byte(streamOf(
		`{"type":"init","session_id":"0b5e0000-0000-4000-8000-000000000001","model":"gemini-2.5-pro"}`,
		`{"type":"message","role":"assistant","content":"done","delta":true}`,
		`{"type":"result","status":"success"}`, `{"type":"crewlet_gemini_count_lost"}`)))
	if res.Success || !strings.Contains(res.Error, "could no longer be counted") {
		t.Fatalf("a run that reported success after its count was lost parsed as success %v, error %q", res.Success,
			res.Error)
	}
}

// receiverPID is the pid the receiver in box said it runs as.
func receiverPID(t *testing.T, box sandbox.Sandbox) int {
	t.Helper()
	port := executor.PathsFor(box).GeminiCountPort()
	boxFileAppears(t, box, port, "the receiver to listen")
	fields := strings.Fields(boxFile(t, box, port))
	pid, err := strconv.Atoi(fields[len(fields)-1])
	if err != nil || pid <= 1 {
		t.Fatalf("the receiver's pid reads %v (%v)", fields, err)
	}
	return pid
}

// receiverGone fails the test where the receiver box's run started still runs.
func receiverGone(t *testing.T, box sandbox.Sandbox) {
	t.Helper()
	pid := receiverPID(t, box)
	for range 100 {
		if syscall.Kill(pid, 0) != nil {
			return
		}
		// A BOUND ON HOW LONG A KILLED PROCESS TAKES TO GO, never what decides.
		time.Sleep(50 * time.Millisecond) //fixedwait:liveness
	}
	t.Errorf("the receiver %d still runs after its run ended", pid)
}
