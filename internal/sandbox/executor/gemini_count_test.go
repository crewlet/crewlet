package executor_test

import (
	"bytes"
	"compress/gzip"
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
// beside its request's, and one record whose body quotes the event's name.
func otlpLogs(responses int) string {
	var records []string
	for range responses {
		records = append(records, `{"attributes":[`+geminiRequestAttr+`]}`, `{"attributes":[`+geminiResponseAttr+`]}`)
	}
	records = append(records, `{"body":{"stringValue":"`+strings.ReplaceAll(geminiResponseAttr, `"`, `\"`)+`"}}`)
	return `{"resourceLogs":[{"scopeLogs":[{"logRecords":[` + strings.Join(records, ",") + `]}]}]}`
}

// countReceiver is one receiver started under node in dir: its address, its
// token, its pid, its counter's path, and a client that keeps no connection
// open, so no goroutine of its outlives the case (requireNoStrays).
type countReceiver struct {
	cmd                *exec.Cmd
	client             *http.Client
	base, token, count string
	pid                int
}

// startCountReceiver starts gemini_count.mjs over dir's counter and waits for
// it to say where it listens.
func startCountReceiver(t *testing.T, dir string) *countReceiver {
	t.Helper()
	port, count := filepath.Join(dir, "port"), filepath.Join(dir, "count.json")
	_ = os.Remove(port)
	cmd := exec.CommandContext(t.Context(), geminiNode(t), "gemini_count.mjs", port, count) //nolint:gosec // the receiver under test
	if err := cmd.Start(); err != nil {
		t.Fatalf("starting the receiver: %v", err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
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
	return &countReceiver{cmd: cmd, client: &http.Client{Transport: &http.Transport{DisableKeepAlives: true}},
		base: "http://127.0.0.1:" + fields[0], token: fields[1], count: count, pid: pid}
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

func countIs(n int) string { return fmt.Sprintf(`{"started":true,"requests":%d}`, n) }

// THE GEMINI COUNT RECEIVER COUNTS EACH RESPONSE AND KEEPS A COUNTER, NEVER A
// RECORD: an export's answered requests (never a request's record, nor a body
// that quotes the event) add to one line, rewritten whole, whose size is the
// same after one export and after five hundred, with nothing else written
// beside it; traces and metrics count nothing; a gzipped export counts as
// plain; and an export far past any buffer is counted as it streams, the
// receiver holding none of it.
//
// Mutation: append a line an export, count the request records or every
// mention, count traces, or hold a body whole, and a check goes red.
func TestTheGeminiCountReceiverCountsEachResponseAndKeepsACounter(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	r := startCountReceiver(t, dir)
	if got, _ := r.counted(t); got != countIs(0) {
		t.Fatalf("a receiver that listens holds %q, want it started at 0", got)
	}
	r.logs(t, 3)
	got, first := r.counted(t)
	if got != countIs(3) {
		t.Fatalf("one export of 3 responses holds %q", got)
	}
	for range 500 {
		r.logs(t, 3)
	}
	got, later := r.counted(t)
	if got != countIs(1503) || first != len(countIs(3))+1 || later != len(countIs(1503))+1 || later > 64 {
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
	if got, _ := r.counted(t); got != countIs(1505) {
		t.Fatalf("after traces, metrics and a gzipped export of 2 the counter holds %q, want 1505", got)
	}

	// A BODY FAR PAST ANY BUFFER, 512 MiB, streamed: the receiver's memory is
	// read while the body's last bytes are still being sent, and is under half
	// the body, which a receiver holding it could not be.
	ps := prereqtest.OnPath(t, "ps", "the receiver's memory is read off ps", "install procps")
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
	export := otlpLogs(2)
	head, tail, _ := strings.Cut(export, `"logRecords":[`)
	_, _ = io.WriteString(pw, head+`"logRecords":[{"body":{"stringValue":"`)
	chunk := bytes.Repeat([]byte("x"), 1<<20)
	for range 512 {
		if _, err := pw.Write(chunk); err != nil {
			t.Fatalf("streaming the body: %v", err)
		}
	}
	out, err := exec.CommandContext(t.Context(), ps, "-o", "rss=", "-p", strconv.Itoa(r.pid)).Output()
	rss, _ := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil || rss == 0 || rss > 256<<10 {
		t.Errorf("the receiver held %d KiB (%v) with 512 MiB of one body sent, want it to hold none of the body", rss, err)
	}
	_, _ = io.WriteString(pw, `"}},`+tail)
	_ = pw.Close()
	if status := <-done; status != http.StatusOK {
		t.Fatalf("the long export was answered %d", status)
	}
	if got, _ := r.counted(t); got != countIs(1507) {
		t.Fatalf("after a 512 MiB export of 2 responses the counter holds %q, want 1507", got)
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

// THE GEMINI COUNT RECEIVER COUNTS NOTHING IT WAS NOT SENT AS AN EXPORT, AND
// LIVES ON: a wrong token, another path, another method, another content type
// or encoding, a body that is not one JSON object, one cut off mid-way and a
// gzip that does not inflate each leave the count as it was, are refused, and
// the next export still counts.
//
// Mutation: compare the token loosely, take any method, commit a count before
// the body ends, or count a body that is not one object, and a row goes red.
func TestTheGeminiCountReceiverCountsNothingItWasNotSent(t *testing.T) {
	t.Parallel()
	r := startCountReceiver(t, t.TempDir())
	r.logs(t, 1)
	wrong := strings.Repeat("0", len(r.token))
	cases := []struct {
		name, method, path, contentType, body string
		gzipped                               bool
		want                                  int
	}{
		{"a wrong token", http.MethodPost, "/" + wrong + "/v1/logs", "application/json", otlpLogs(5), false, 404},
		{"a token cut short", http.MethodPost, "/" + r.token[:len(r.token)-1] + "/v1/logs", "application/json", otlpLogs(5), false, 404},
		{"no token", http.MethodPost, "/v1/logs", "application/json", otlpLogs(5), false, 404},
		{"another signal", http.MethodPost, "/" + r.token + "/v1/profiles", "application/json", otlpLogs(5), false, 404},
		{"a GET", http.MethodGet, "/" + r.token + "/v1/logs", "application/json", "", false, 405},
		{"a PUT", http.MethodPut, "/" + r.token + "/v1/logs", "application/json", otlpLogs(5), false, 405},
		{"protobuf", http.MethodPost, "/" + r.token + "/v1/logs", "application/x-protobuf", otlpLogs(5), false, 415},
		{"not one object", http.MethodPost, "/" + r.token + "/v1/logs", "application/json", "[" + otlpLogs(5) + "]", false, 400},
		{"an object cut off", http.MethodPost, "/" + r.token + "/v1/logs", "application/json", strings.TrimSuffix(otlpLogs(5), "}"), false, 400},
		{"words around it", http.MethodPost, "/" + r.token + "/v1/logs", "application/json", "x" + otlpLogs(5) + "x", false, 400},
		{"a gzip that does not inflate", http.MethodPost, "/" + r.token + "/v1/logs", "application/json", otlpLogs(5), true, 400},
	}
	for _, c := range cases {
		if status := r.post(t, c.method, c.path, c.contentType, strings.NewReader(c.body), c.gzipped); status != c.want {
			t.Errorf("%s: answered %d, want %d", c.name, status, c.want)
		}
		if got, _ := r.counted(t); got != countIs(1) {
			t.Fatalf("%s: the counter holds %q, want the one response it was sent", c.name, got)
		}
	}

	// A BODY CUT OFF BY ITS SENDER, its responses sent and its end never.
	conn, err := net.Dial("tcp", strings.TrimPrefix(r.base, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	body := otlpLogs(5)
	fmt.Fprintf(conn, "POST /%s/v1/logs HTTP/1.1\r\nHost: x\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s",
		r.token, len(body)+10, body)
	_ = conn.Close()
	r.logs(t, 2)
	if got, _ := r.counted(t); got != countIs(3) {
		t.Fatalf("after a body cut off and an export of 2 the counter holds %q, want 3", got)
	}
	if err := r.cmd.Process.Signal(syscall.Signal(0)); err != nil {
		t.Fatalf("the receiver did not live through what it refused: %v", err)
	}
}

// A GEMINI COUNT RECEIVER STARTED AGAIN GOES ON FROM ITS COUNT, under a token of
// its own, so its counter never goes back; and one that cannot write its
// counter ends at once, saying so, before it says where it listens, so the run's
// script refuses the run.
//
// Mutation: start the count at 0, keep a fixed token, or listen on though the
// counter cannot be written, and a check goes red.
func TestAGeminiCountReceiverGoesOnFromItsCountOrEnds(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	first := startCountReceiver(t, dir)
	first.logs(t, 4)
	_ = first.cmd.Process.Kill()
	_ = first.cmd.Wait()
	again := startCountReceiver(t, dir)
	if again.token == first.token {
		t.Errorf("the receiver started again under the same token")
	}
	again.logs(t, 1)
	if got, _ := again.counted(t); got != countIs(5) {
		t.Fatalf("the receiver started again holds %q after one more response, want 5", got)
	}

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
// Gemini CLI and the run is never a success, saying why.
//
// Mutation: hand Gemini CLI no address, leave the receiver running, drop the
// guard, or let the loss pass, and a check goes red.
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

	runner, box = geminiBox(t, `: > "$HOME/working"; exec sleep 600`)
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
