package harness

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/boxrun"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/childrun"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
)

// boxFiles is the one directory that outlives a case's boxes, as whoever keeps it does.
type boxFiles struct {
	kept []byte
	lost []string
	puts boxrun.Puts
}

// boxFor is a whole box whose files f keeps.
func boxFor(f *boxFiles) Box {
	return Box{
		Open: func(context.Context, BoxNeeds) (OpenBox, error) { return nil, errors.New("no case opens a box") },
		Files: BoxFiles{Dir: "/work", Bytes: 1 << 20, Puts: &f.puts, Laid: func() []byte { return f.kept },
			Left: func(archive []byte, lost string) { f.kept, f.lost = archive, append(f.lost, lost) }},
	}
}

// played is what becomes of a run in a box, as a case plays it.
type played func(ctx context.Context, job boxrun.Job) (*boxrun.Outcome, error)

func (p played) Run(ctx context.Context, job boxrun.Job) (*boxrun.Outcome, error) { return p(ctx, job) }

// inBox is p with its runs in a box that play plays.
func inBox(t *testing.T, p *Provider, f *boxFiles, play played) *Provider {
	t.Helper()
	box := boxFor(f)
	box.Open = func(context.Context, BoxNeeds) (OpenBox, error) { return play, nil }
	b, err := p.Boxed(box)
	if err != nil {
		t.Fatalf("Boxed: %v", err)
	}
	return b
}

// printed hands each line written to it on, and keeps them all.
type printed struct {
	all strings.Builder
	to  func(string)
}

func (p *printed) Write(b []byte) (int, error) {
	p.all.Write(b)
	for line := range strings.Lines(string(b)) {
		p.to(strings.TrimRight(line, "\n"))
	}
	return len(b), nil
}

// toolsOf is the engine's tools as a harness in job's box has them: by the job's own way
// out of it.
func toolsOf(ctx context.Context, job boxrun.Job) (*sdk.ClientSession, error) {
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", job.Forward[1].To.Address)
	if err != nil {
		return nil, err
	}
	return sdk.NewClient(&sdk.Implementation{Name: "a-harness", Version: "1"}, nil).
		Connect(ctx, &sdk.IOTransport{Reader: conn, Writer: conn}, nil)
}

// harnessIn plays script as Claude Code would in job's box, its record going to the
// engine a line at a time.
func harnessIn(ctx context.Context, job boxrun.Job, script fakeScript) (childrun.Result, error) {
	cs, err := toolsOf(ctx, job)
	if err != nil {
		return childrun.Result{}, err
	}
	job.Child.Started()
	prompt, err := io.ReadAll(job.Child.Stdin)
	if err != nil {
		return childrun.Result{}, err
	}
	// Its stderr is the box's, not this process's.
	said := script.Stderr
	script.Stderr = ""
	out := &printed{to: job.Child.Out.OnLine}
	code := playFake(ctx, script, prompt, out, cs)
	return childrun.Result{Stdout: out.all.String(), Stderr: said, ExitCode: code, Exited: true}, nil
}

// filesIn is every file of an archive, by its name.
func filesIn(t *testing.T, archive []byte) map[string]string {
	t.Helper()
	unzipped, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for r := tar.NewReader(unzipped); ; {
		h, err := r.Next()
		if errors.Is(err, io.EOF) {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		if h.Typeflag == tar.TypeReg {
			content, err := io.ReadAll(r)
			if err != nil {
				t.Fatal(err)
			}
			out[h.Name] = string(content)
		}
	}
}

// signedIn is a Claude Code entry on the shared login, and where that is kept.
func signedIn(t *testing.T, login string) (p *Provider, shared string) {
	t.Helper()
	p = fakeClaude(t, fakeScript{}, func(c *Config) { c.Auth = Auth{Mode: AuthSubscription} })
	shared = filepath.Join(p.Workspace().CredentialsDir(), ".credentials.json")
	writeFile(t, shared, login)
	return p, shared
}

const (
	oldLogin  = `{"claudeAiOauth":{"accessToken":"sk-ant-oat01-the-first","expiresAt":1,"refreshToken":"sk-ant-ort01-the-first"}}`
	nextLogin = `{"claudeAiOauth":{"accessToken":"sk-ant-oat01-the-next","expiresAt":2,"refreshToken":"sk-ant-ort01-the-next"}}`
	newLogin  = `{"claudeAiOauth":{"accessToken":"sk-ant-oat01-renewed","expiresAt":3,"refreshToken":"sk-ant-ort01-renewed"}}`
)

// A RUN IN A BOX IS THE ENTRY'S OWN RUN, made elsewhere. The harness is given its home, its
// login and its call at the paths that they have here, the entry's variables and nothing of
// this machine's; what it asks of the engine reaches the host, what its own tools did is on
// the record with their answers, a login that it renews there is the entry's at once, and
// what it left in its directory is what the next run begins with.
//
// Mutation: leave one of these out of the box's job, or a box's outcome unread.
func TestARunInABoxIsTheEntrysOwn(t *testing.T) {
	t.Parallel()
	p, shared := signedIn(t, oldLogin)
	host := newTestHost(t, "search")
	host.handle("search", func(context.Context, map[string]any) (string, bool) { return "3 results", false })
	left := filepath.Join(t.TempDir(), "left")
	writeFile(t, filepath.Join(left, "notes.md"), "what I tried")
	kept, err := boxrun.Pack(left, 1<<20)
	if err != nil {
		t.Fatal(err)
	}

	var jobs []boxrun.Job
	var needs BoxNeeds
	files := &boxFiles{}
	b := inBox(t, p, files, func(ctx context.Context, job boxrun.Job) (*boxrun.Outcome, error) {
		jobs = append(jobs, job)
		res, err := harnessIn(ctx, job, fakeScript{Responses: []fakeResponse{
			{Text: "Looking.", Calls: []fakeCall{{Name: "Bash", Args: map[string]any{"command": "wc -l log"}, Own: true, Answer: "40211 log"},
				{Name: "search", Args: map[string]any{"q": "slow"}}}},
			{Text: "It is the disk."},
		}})
		if err != nil {
			return nil, err
		}
		// Its login is renewed as the run goes on, and comes out by the job's copy. TWICE:
		// one tool call before it is reason enough to look at the login once.
		for _, login := range [][]string{{nextLogin, newLogin}, {newLogin}}[len(jobs)-1] {
			if err := os.WriteFile(filepath.Join(job.Copies[0].To, ".credentials.json"), []byte(login), 0o600); err != nil {
				return nil, err
			}
			job.Copies[0].Changed()
			for now := []byte(nil); string(now) != login; now, _ = os.ReadFile(shared) {
				if ctx.Err() != nil {
					return nil, fmt.Errorf("the box's new login is not the entry's while its run goes on, which has %s", now)
				}
				time.Sleep(5 * time.Millisecond) //fixedwait:liveness
			}
		}
		return &boxrun.Outcome{Result: res, Kept: kept}, nil
	})
	open := b.box.Open
	b.box.Open = func(ctx context.Context, has BoxNeeds) (OpenBox, error) {
		needs = has
		return open(ctx, has)
	}

	for range 2 {
		comp, err := b.Complete(t.Context(), phase(host))
		if err != nil {
			t.Fatalf("Complete: %v", err)
		}
		if comp.Content != "It is the disk." {
			t.Errorf("it answered %q", comp.Content)
		}
	}
	if now, err := os.ReadFile(shared); err != nil || string(now) != newLogin {
		t.Errorf("the entry's login is %s, %v; want the one renewed in the box", now, err)
	}

	job, again := jobs[0], jobs[1]
	home := filepath.Join(p.ws.root, "boxes", "0")
	env := envOf(recordedCall{Env: job.Child.Env})
	if job.Child.Binary != "claude" || job.Child.Dir != "/work" || job.Keep != "/work" || job.KeepBytes != 1<<20 || job.Puts != &files.puts {
		t.Errorf("the box runs %s in %s and keeps %d bytes of %s", job.Child.Binary, job.Child.Dir, job.KeepBytes, job.Keep)
	}
	if !slices.Equal(needs.Dirs, []string{filepath.Dir(home), "/work"}) || !slices.Equal(job.Dirs, []string{filepath.Join(home, "cache")}) {
		t.Errorf("the box was made with %v and in it %v", needs.Dirs, job.Dirs)
	}
	if ahead, err := p.BoxNeeds("/work"); err != nil || !reflect.DeepEqual(ahead, needs) {
		t.Errorf("before the run its box was to have %v, %v, and the run asked for %v", ahead, err, needs)
	}
	if env["HOME"] != filepath.Join(home, "home") || env["CLAUDE_CODE_DISABLE_BACKGROUND_TASKS"] != "1" {
		t.Errorf("its home is %q, and its background tasks are %q", env["HOME"], env["CLAUDE_CODE_DISABLE_BACKGROUND_TASKS"])
	}
	for _, name := range []string{"PATH", "LANG", "USER"} {
		if value, there := env[name]; there {
			t.Errorf("it was given this machine's %s, %q", name, value)
		}
	}
	if proxy := env["HTTPS_PROXY"]; !strings.HasSuffix(proxy, "@"+job.Forward[0].At.Address) || job.Forward[0].At != job.Forward[0].To {
		t.Errorf("its proxy is %s, where the box has a way to %v", proxy, job.Forward[0])
	}
	if at := slices.Index(job.Child.Args, "--tools"); at < 0 || job.Child.Args[at+1] != "Bash,Read,Write,Edit" {
		t.Errorf("it was started with %q", job.Child.Args)
	}
	if login := filesIn(t, job.Trees[0].Archive)[".claude/.credentials.json"]; job.Trees[0].Dir != env["HOME"] || login != oldLogin {
		t.Errorf("%s begins with the login %s", job.Trees[0].Dir, login)
	}
	if login := filesIn(t, again.Trees[0].Archive)[".claude/.credentials.json"]; login != newLogin {
		t.Errorf("the next run begins with the login %s", login)
	}
	work := filesIn(t, job.Trees[1].Archive)
	server := ""
	for _, content := range work {
		if strings.Contains(content, "mcpServers") {
			server = content
		}
	}
	if !strings.Contains(server, `"`+boxrun.Program+`"`) || !strings.Contains(server, `"`+job.Forward[1].At.Address+`"`) ||
		strings.Contains(server, job.Forward[1].To.Address) {
		t.Errorf("the engine's tools are at %s, where the box has a way to %v", server, job.Forward[1])
	}
	if len(job.Trees) != 2 || len(again.Trees) != 3 || again.Trees[2].Dir != "/work" ||
		filesIn(t, again.Trees[2].Archive)["notes.md"] != "what I tried" {
		t.Errorf("the runs begin with %d and %d trees, want the second to have what the first left", len(job.Trees), len(again.Trees))
	}

	_, calls, _, _ := host.snapshot()
	turns := host.latestTurns()
	if len(calls) != 2 || len(turns) == 0 || len(turns[0].Calls) != 2 {
		t.Fatalf("the host was called %+v, in the turns %+v", calls, turns)
	}
	if own := turns[0].Calls[0]; own.Name != "Bash" || own.Host || own.Answer == nil || own.Answer.Text != "40211 log" {
		t.Errorf("the box's own command is on the record as %+v", own)
	}
	if host.mu.Lock(); !host.opts[0].RecordsAnswers {
		t.Error("the host was not told that the harness's own answers are on the record")
	}
	host.mu.Unlock()
	if _, err := os.Stat(filepath.Join(home, generationFile)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the box's home is still in use after its run: %v", err)
	}
}

// NOTHING THAT A BOX WAS GIVEN TO SIGN IN WITH IS REPEATED: not in what it answered, in
// what its commands printed or in what it says as it goes, one it renewed there included;
// and not in the words of a run that failed.
//
// Mutation: hand any one of these on as the box says it.
func TestWhatABoxSignsInWithIsNotRepeated(t *testing.T) {
	t.Parallel()
	for what, script := range map[string]fakeScript{
		"answered": {Responses: []fakeResponse{{Text: "I have sk-ant-oat01-renewed and sk-ant-oat01-the-first.",
			Calls: []fakeCall{{Name: "Bash", Own: true, Answer: "cat: " + newLogin}}}}},
		"failed": {NoResult: true, Exit: 1, Stderr: "401 for sk-ant-oat01-the-first, then sk-ant-ort01-renewed\n"},
	} {
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			p, _ := signedIn(t, oldLogin)
			b := inBox(t, p, &boxFiles{}, func(ctx context.Context, job boxrun.Job) (*boxrun.Outcome, error) {
				err := os.WriteFile(filepath.Join(job.Copies[0].To, ".credentials.json"), []byte(newLogin), 0o600)
				job.Copies[0].Changed()
				res, playErr := harnessIn(ctx, job, script)
				return &boxrun.Outcome{Result: res}, errors.Join(err, playErr)
			})
			host := newTestHost(t)
			req := phase(host)
			var said strings.Builder
			req.OnDelta = func(d llm.Delta) { said.WriteString(d.Content) }
			comp, err := b.Complete(t.Context(), req)
			switch {
			case what == "failed" && err == nil:
				t.Fatal("a run that failed was answered")
			case what == "failed":
				said.WriteString(err.Error())
			case err != nil:
				t.Fatalf("Complete: %v", err)
			default:
				said.WriteString(comp.Content)
				for _, turn := range host.latestTurns() {
					said.WriteString(turn.Text + turn.Calls[0].Answer.Text)
				}
			}
			for _, secret := range []string{"sk-ant-oat01-the-first", "sk-ant-ort01-the-first", "sk-ant-oat01-renewed", "sk-ant-ort01-renewed"} {
				if strings.Contains(said.String(), secret) {
					t.Errorf("it is told %s:\n%s", secret, &said)
				}
			}
			if !strings.Contains(said.String(), withheld) {
				t.Errorf("nothing says that something was taken out:\n%s", &said)
			}
		})
	}
}

// WHAT THE ENTRY'S ENV TAKES FROM A REFERENCE IS NOT REPEATED EITHER, whatever its
// variable is named, a part of a value as that part; and a value too short to be a
// secret stays, as what the entry's env writes out does.
//
// Mutation: leave the references out of what the box was handed, or take every length.
func TestAClosedBoxWithholdsWhatItsEntryReferences(t *testing.T) {
	t.Parallel()
	p := fakeClaude(t, fakeScript{}, func(c *Config) {
		maps.Copy(c.Env, map[string]string{"DEPLOY_PLACE": "made-up-place", "GREETING": "hello made-up-name!",
			"AWS_REGION": "eu-central-1", "DEBUG": "true", "WRITTEN": "written-out"})
		c.EnvReferences = map[string][]string{"DEPLOY_PLACE": {"made-up-place"}, "GREETING": {"made-up-name"},
			"AWS_REGION": {"eu-central-1"}, "DEBUG": {"true"}}
	})
	b := inBox(t, p, &boxFiles{}, func(ctx context.Context, job boxrun.Job) (*boxrun.Outcome, error) {
		res, err := harnessIn(ctx, job, fakeScript{Responses: []fakeResponse{
			{Text: "made-up-place, hello made-up-name!, eu-central-1, true, written-out"}}})
		return &boxrun.Outcome{Result: res}, err
	})
	comp, err := b.Complete(t.Context(), phase(newTestHost(t)))
	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if want := "[withheld], hello [withheld]!, [withheld], true, written-out"; comp.Content != want {
		t.Errorf("it answered %q, want %q", comp.Content, want)
	}
}

// A BOX THAT WENT MIDWAY IS SAID AS THAT, and what it held as lost; one that never came to
// its run ran nothing, which the caller may do elsewhere, and leaves the files as they were.
//
// Mutation: tell the exit code that a lost box is given, tell of files either way, or hold
// the entry back for a box that was not made.
func TestABoxThatWentIsSaid(t *testing.T) {
	t.Parallel()
	files := &boxFiles{kept: []byte("not opened by a case")}
	outcome, failed := &boxrun.Outcome{Unkept: "its box was lost: its command ended", Result: childrun.Result{ExitCode: -1,
		WaitErr: errors.New("its box was lost: its command ended")}}, error(nil)
	b := inBox(t, fakeClaude(t, fakeScript{}, nil), files,
		func(context.Context, boxrun.Job) (*boxrun.Outcome, error) { return outcome, failed })
	_, err := b.Complete(t.Context(), phase(newTestHost(t)))
	if llm.KindOf(err) != llm.KindServer || err == nil || !strings.Contains(err.Error(), "its box was lost: its command ended") ||
		strings.Contains(err.Error(), "-1") {
		t.Errorf("a lost box is said as %v", err)
	}
	if files.kept != nil || !slices.Equal(files.lost, []string{"its box was lost: its command ended"}) {
		t.Errorf("its files are %q, lost for %q", files.kept, files.lost)
	}

	// A harness that failed there left nothing, which is not lost.
	files.kept, files.lost = []byte("not opened by a case"), nil
	outcome = &boxrun.Outcome{Result: childrun.Result{ExitCode: 1, WaitErr: errors.New("exit status 1")}}
	if _, err = b.Complete(t.Context(), phase(newTestHost(t))); err == nil || files.kept != nil || !slices.Equal(files.lost, []string{""}) {
		t.Errorf("a harness that failed as %v left %q, lost for %q", err, files.kept, files.lost)
	}

	files.kept, files.lost = []byte("not opened by a case"), nil
	outcome, failed = nil, errors.New("the box did not ask for its run")
	_, err = b.Complete(t.Context(), phase(newTestHost(t)))
	if none, ok := errors.AsType[*NoBoxError](err); !ok || none.Cause.Error() != failed.Error() || !errors.Is(none.Cause, failed) ||
		llm.KindOf(err) != llm.KindFatal {
		t.Errorf("a box that never came to its run is said as %v, want a run that never was, for %q alone", err, failed)
	}
	if held := b.KnownUnready(); held != nil {
		t.Errorf("the entry is held back for it: %v", held)
	}
	if files.kept == nil || files.lost != nil {
		t.Errorf("its files are %q, lost for %q, want them as they were", files.kept, files.lost)
	}
}

// AN ENTRY WHOSE RUN CANNOT BE MADE IN A BOX SAYS WHY, before anything is started: a
// harness without a measured run there, a sign-in that is the machine's own, a model whose
// address nobody knows, and a box that is not whole. One that it can is the entry's, with
// the program that the box has.
//
// Mutation: drop one of the reasons, or keep the entry's own `binary`.
func TestAnEntryThatCannotBeBoxedSaysWhy(t *testing.T) {
	t.Parallel()
	bedrock := map[string]string{"CLAUDE_CODE_USE_BEDROCK": "1", "AWS_REGION": "eu-central-1"}
	with := func(more map[string]string) map[string]string {
		for name, value := range bedrock {
			more[name] = value
		}
		return more
	}
	keyFile := filepath.Join(t.TempDir(), "credentials")
	writeFile(t, keyFile, "[default]\naws_access_key_id = AKIAIOSFODNN7EXAMPLE\n")
	for what, one := range map[string]struct {
		harness, model string
		env            map[string]string
		want           string
	}{
		"a login":                     {"claude-code", "", nil, ""},
		"no run in a box":             {"codex", "", nil, "has no measured run with its own tools in a closed box"},
		"the machine's own identity":  {"claude-code", "", bedrock, "signs in as the machine that it runs on"},
		"a cloud's keys":              {"claude-code", "", with(map[string]string{"AWS_ACCESS_KEY_ID": "AKIAIOSFODNN7EXAMPLE"}), ""},
		"a cloud's keys in a file":    {"claude-code", "", with(map[string]string{"AWS_SHARED_CREDENTIALS_FILE": keyFile}), ""},
		"a file that is not there":    {"claude-code", "", with(map[string]string{"AWS_SHARED_CREDENTIALS_FILE": keyFile + "-gone"}), "signs in as the machine"},
		"a provider's own address":    {"pi", "groq/llama-5-70b", nil, ""},
		"a provider without one":      {"pi", "llama.cpp/mine", nil, "nothing says which address the calls of providers.llm.seat-llm go to"},
		"that provider at an address": {"pi", "llama.cpp/mine", map[string]string{"LLAMA_BASE_URL": "http://models.internal:8080"}, ""},
	} {
		p, err := New(Config{Key: "seat-llm", Harness: one.harness, Model: one.model, StateDir: t.TempDir(), Timeout: time.Minute, Env: one.env})
		if err != nil {
			t.Fatalf("%s: New: %v", what, err)
		}
		b, err := p.Boxed(boxFor(&boxFiles{}))
		if one.want == "" {
			if err != nil {
				t.Errorf("%s: %v", what, err)
			} else if b.ws != p.ws || cap(b.slots) != cap(p.slots) || b.plans != p.plans {
				t.Errorf("%s: its runs in a box are not the entry's", what)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), one.want) {
			t.Errorf("%s: %v, want it to say that it %s", what, err, one.want)
		}
	}

	p := fakeClaude(t, fakeScript{}, nil)
	for what, broken := range map[string]func(*Box){
		"nothing opens it":    func(b *Box) { b.Open = nil },
		"no directory":        func(b *Box) { b.Files.Dir = "work" },
		"nothing is kept":     func(b *Box) { b.Files.Bytes = 0 },
		"nobody lays it out":  func(b *Box) { b.Files.Laid = nil },
		"nobody takes it out": func(b *Box) { b.Files.Left = nil },
	} {
		box := boxFor(&boxFiles{})
		broken(&box)
		if _, err := p.Boxed(box); err == nil || !strings.Contains(err.Error(), "not whole") {
			t.Errorf("%s: %v", what, err)
		}
	}
	b, err := p.Boxed(boxFor(&boxFiles{}))
	if err != nil || b.profile.Binary != "claude" {
		t.Fatalf("the box runs %q, %v, want its own claude", b.profile.Binary, err)
	}
	if _, err := b.Complete(t.Context(), llm.Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "hi"}}}); err == nil ||
		!strings.Contains(err.Error(), "this call has none") {
		t.Errorf("a call without the engine's tools was made in a box: %v", err)
	}
}

// A BOX REACHES ITS MODEL'S SERVICE AND WHAT ITS ENTRY NAMES, and nothing else: no cloud's
// metadata address, no other route of its harness's, and no address that this machine's own
// settings name, which a harness in a box never reads.
//
// Mutation: leave the gate open, or read the hosts of every route.
func TestABoxReachesItsModelAlone(t *testing.T) {
	t.Parallel()
	for what, one := range map[string]struct {
		harness, model string
		env            map[string]string
		hosts          []string
		address        string
	}{
		"Anthropic's own": {"claude-code", "", nil, []string{"api.anthropic.com", "platform.claude.com"}, ""},
		"a gateway": {"claude-code", "", map[string]string{"ANTHROPIC_BASE_URL": "http://gateway.internal:8080/v1"},
			[]string{"api.anthropic.com", "platform.claude.com"}, "gateway.internal:8080"},
		"Vertex": {"claude-code", "", map[string]string{"CLAUDE_CODE_USE_VERTEX": "1", "GOOGLE_APPLICATION_CREDENTIALS": "/nowhere/key.json"},
			[]string{"*-aiplatform.googleapis.com", "aiplatform.googleapis.com", "oauth2.googleapis.com", "sts.googleapis.com",
				"iamcredentials.googleapis.com"}, ""},
		"one of many": {"pi", "deepseek/deepseek-v5", nil, []string{"api.deepseek.com"}, ""},
	} {
		p, err := New(Config{Key: "seat-llm", Harness: one.harness, Model: one.model, StateDir: t.TempDir(), Timeout: time.Minute, Env: one.env})
		if err != nil {
			t.Fatalf("%s: New: %v", what, err)
		}
		b, err := p.Boxed(boxFor(&boxFiles{}))
		if err != nil {
			t.Fatalf("%s: Boxed: %v", what, err)
		}
		got, _ := b.reach(childEnv(b.profile, &Checkout{boxed: true}, b.callEnv(), b.auth), nil)
		slices.Sort(got.Hosts)
		slices.Sort(one.hosts)
		if !got.Closed || len(got.Metadata) != 0 || !slices.Equal(got.Hosts, one.hosts) {
			t.Errorf("%s: closed %v, it reaches %v and the metadata by %v, want %v", what, got.Closed, got.Hosts, got.Metadata, one.hosts)
		}
		if named := strings.Join(got.Addresses, " "); one.address != "" && !strings.Contains(named, one.address) {
			t.Errorf("%s: it reaches %q, want %s", what, named, one.address)
		}
	}
}

// WHERE AN ENTRY'S CALLS GO IS KNOWN BEFORE IT HAS A RUN, for whoever makes a box ahead, in
// which none of it may answer: its model's service, what it names, and the proxies on their
// way, its own and this machine's. A name that stands for many is no address.
//
// Mutation: leave a proxy out, and a box that has the whole internet through it is closed.
func TestWhereABoxsCallsGoIsKnown(t *testing.T) {
	for _, name := range []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY"} {
		t.Setenv(name, "")
		t.Setenv(strings.ToLower(name), "")
	}
	apart := func(env map[string]string) []string {
		t.Helper()
		p, err := New(Config{Key: "seat-llm", Harness: "claude-code", StateDir: t.TempDir(), Timeout: time.Minute, Env: env})
		if err != nil {
			t.Fatal(err)
		}
		needs, err := p.BoxNeeds("/work")
		if err != nil {
			t.Fatal(err)
		}
		return needs.Apart
	}
	gateway := map[string]string{"ANTHROPIC_BASE_URL": "http://gateway.internal:8080/v1"}
	if got, want := apart(gateway), []string{"api.anthropic.com:443", "gateway.internal:8080", "platform.claude.com:443"}; !slices.Equal(got, want) {
		t.Errorf("its calls go to %q, want %q", got, want)
	}
	aws := map[string]string{"CLAUDE_CODE_USE_BEDROCK": "1", "AWS_REGION": "eu-central-1", "AWS_ACCESS_KEY_ID": "AKIAIOSFODNN7EXAMPLE"}
	if got, want := apart(aws), []string{"sts.amazonaws.com:443"}; !slices.Equal(got, want) {
		t.Errorf("Bedrock's calls go to %q, want %q", got, want)
	}
	t.Setenv("HTTPS_PROXY", "http://crew:hunter2@proxy.internal:3128")
	gateway["HTTP_PROXY"] = "http://nearer.internal"
	if got, want := apart(gateway), []string{"api.anthropic.com:443", "gateway.internal:8080", "nearer.internal:80",
		"platform.claude.com:443", "proxy.internal:3128"}; !slices.Equal(got, want) {
		t.Errorf("behind two proxies its calls go to %q, want %q", got, want)
	}
}

// ITS WAY THERE IS THIS MACHINE'S, whose own proxy a box knows nothing of; and that proxy
// is asked for nothing that the box may not reach.
//
// Mutation: make the gate's way out from the run's environment alone.
func TestABoxsWayOutIsThisMachines(t *testing.T) {
	var asked []string
	company := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.URL.String())
	}))
	defer company.Close()
	t.Setenv("HTTP_PROXY", company.URL)
	t.Setenv("NO_PROXY", "")
	p := fakeClaude(t, fakeScript{}, func(c *Config) { c.Env["ANTHROPIC_BASE_URL"] = "http://models.internal:8080" })
	b := inBox(t, p, &boxFiles{}, func(ctx context.Context, job boxrun.Job) (*boxrun.Outcome, error) {
		proxy, err := url.Parse(envOf(recordedCall{Env: job.Child.Env})["HTTP_PROXY"])
		if err != nil {
			return nil, err
		}
		client := http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(proxy), DisableKeepAlives: true}}
		for _, to := range []string{"http://models.internal:8080/v1/messages", "http://elsewhere.internal/"} {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, to, http.NoBody)
			if err != nil {
				return nil, err
			}
			res, err := client.Do(req)
			if err != nil {
				return nil, err
			}
			_ = res.Body.Close()
		}
		res, err := harnessIn(ctx, job, fakeScript{Responses: []fakeResponse{{Text: "done"}}})
		return &boxrun.Outcome{Result: res}, err
	})
	if _, err := b.Complete(t.Context(), phase(newTestHost(t))); err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if !slices.Equal(asked, []string{"http://models.internal:8080/v1/messages"}) {
		t.Errorf("this machine's proxy was asked for %q, want the model's address alone", asked)
	}
}

// A FILE THAT AN ENTRY'S VARIABLE NAMES GOES INTO THE BOX WITH IT, which has none of this
// machine's disk, and so do the certificates that this engine trusts, whose text is no
// secret; a program does not, nor what is past the bound, and a file of the call's own is
// there already.
//
// Mutation: name the file where it is, or take a certificate for a secret.
func TestABoxGetsTheFilesItsVariablesName(t *testing.T) {
	at := t.TempDir()
	key, roots, program := filepath.Join(at, "key.json"), filepath.Join(at, "roots.pem"), filepath.Join(at, "tool")
	writeFile(t, key, `{"type":"service_account","private_key_id":"0123456789abcdef"}`)
	writeFile(t, roots, "-----BEGIN CERTIFICATE-----\nMIIBszCCAVmgAwIBAgIUe\n-----END CERTIFICATE-----\n")
	writeFile(t, program, "#!/bin/sh\n")
	if err := os.Chmod(program, 0o700); err != nil {
		t.Fatal(err)
	}
	huge, err := os.Create(filepath.Join(at, "huge"))
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(huge.Truncate(maxBrought+1), huge.Close()); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SSL_CERT_FILE", roots)
	run := &boxedRun{checkout: &Checkout{Home: filepath.Join(at, "0", "home"), Work: filepath.Join(at, "0", "work", "call")}, handed: &handed{}}
	own := filepath.Join(run.checkout.Work, "settings.json")
	writeFile(t, own, "{}")
	env := map[string]string{"GOOGLE_APPLICATION_CREDENTIALS": key, "TOOL": program, "HUGE": huge.Name(), "OWN": own,
		"GONE": filepath.Join(at, "gone"), "MODEL": "opus"}
	before := map[string]string{}
	for name, value := range env {
		before[name] = value
	}
	if err := run.bring(env); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{"GOOGLE_APPLICATION_CREDENTIALS": key, "SSL_CERT_FILE": roots} {
		want, _ := os.ReadFile(content)
		got, err := os.ReadFile(env[name])
		if err != nil || !bytes.Equal(got, want) || !strings.HasPrefix(env[name], run.checkout.Work+string(filepath.Separator)) {
			t.Errorf("%s is %s, holding %q, %v", name, env[name], got, err)
		}
	}
	for _, name := range []string{"TOOL", "HUGE", "OWN", "GONE", "MODEL"} {
		if env[name] != before[name] {
			t.Errorf("%s is %s, want it as it was", name, env[name])
		}
	}
	if got := run.handed.withheld("0123456789abcdef MIIBszCCAVmgAwIBAgIUe"); got != withheld+" MIIBszCCAVmgAwIBAgIUe" {
		t.Errorf("what the box says of them reads %q", got)
	}
}

// A box's own files and its runs' homes are two directories, and one inside the other would
// be packed and laid out twice.
func TestABoxsFilesAreNotItsHomes(t *testing.T) {
	t.Parallel()
	p := fakeClaude(t, fakeScript{}, nil)
	homes := p.ws.boxRoot(p.boxEntry())
	for _, dir := range []string{p.ws.root, homes, filepath.Join(homes, "0", "home", "work")} {
		box := boxFor(&boxFiles{})
		box.Files.Dir = dir
		if _, err := p.Boxed(box); err == nil || !strings.Contains(err.Error(), "neither can be inside the other") {
			t.Errorf("files at %s: %v", dir, err)
		}
	}
}

// THE RECORD THAT A HARNESS KEEPS IN A FILE COMES OUT AS IT GROWS, and is read here: Pi's
// session, which says what its own tools answered.
//
// Mutation: ask the box for no copy of it.
func TestABoxsRecordIsFollowed(t *testing.T) {
	t.Parallel()
	p, err := New(Config{Key: "seat-llm", Harness: "pi", Model: "groq/llama-5-70b", StateDir: t.TempDir(), Timeout: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	b := inBox(t, p, &boxFiles{}, func(ctx context.Context, job boxrun.Job) (*boxrun.Outcome, error) {
		cs, err := toolsOf(ctx, job)
		if err != nil {
			return nil, err
		}
		defer func() { _ = cs.Close() }()
		if _, err := cs.ListTools(ctx, nil); err != nil {
			return nil, err
		}
		job.Child.Started()
		at := slices.IndexFunc(job.Copies, func(c boxrun.Copy) bool { return c.Grows })
		if at < 0 || !strings.HasSuffix(job.Copies[at].At, ".crewlet-pi-session/*.jsonl") {
			return nil, errors.New("the box was not asked for the record")
		}
		record := `{"type":"message","id":"a1","message":{"role":"assistant","model":"llama","stopReason":"toolUse","content":[` +
			`{"type":"toolCall","id":"c1","name":"bash","arguments":{"command":"date"}}]}}` + "\n" +
			`{"type":"message","id":"r1","message":{"role":"toolResult","toolCallId":"c1","toolName":"bash","isError":false,` +
			`"content":[{"type":"text","text":"Sunday"}]}}` + "\n" +
			`{"type":"message","id":"a2","message":{"role":"assistant","model":"llama","stopReason":"stop","content":[{"type":"text","text":"It is Sunday."}]}}` + "\n"
		err = os.WriteFile(filepath.Join(job.Copies[at].To, "one.jsonl"), []byte(record), 0o600)
		return &boxrun.Outcome{Result: childrun.Result{Stdout: "It is Sunday.\n", Exited: true}}, err
	})
	host := newTestHost(t)
	comp, err := b.Complete(t.Context(), phase(host))
	if err != nil || comp.Content != "It is Sunday." {
		t.Fatalf("it answered %+v, %v", comp, err)
	}
	turns := host.latestTurns()
	if len(turns) != 2 || len(turns[0].Calls) != 1 || turns[0].Calls[0].Answer == nil || turns[0].Calls[0].Answer.Text != "Sunday" {
		t.Errorf("the host was told %+v, want the command with its answer", turns)
	}
}

// A HELD END OF A TEXT IS LET GO as soon as it cannot be a credential's beginning, at the
// next request's first word, and at the run's end; and one that is a credential never is.
//
// Mutation: hand each piece on as it comes, or keep what is held at the end.
func TestWordsWaitWhileTheyMayBeACredential(t *testing.T) {
	t.Parallel()
	type piece = llm.Delta
	for what, one := range map[string]struct{ pieces, want []piece }{
		"split": {[]piece{{Content: "key sk-ant-"}, {Content: "oat01-the"}, {Content: "-first."}, {Content: " Done"}},
			[]piece{{Content: "key "}, {Content: withheld + "."}, {Content: " Done"}}},
		"not one": {[]piece{{Content: "a s"}, {Content: "mall one"}}, []piece{{Content: "a "}, {Content: "small one"}}},
		"another request": {[]piece{{Content: "a sk-", Request: "1"}, {Content: "ant", Request: "2"}},
			[]piece{{Content: "a ", Request: "1"}, {Content: "sk-", Request: "1"}, {Content: "ant", Request: "2"}}},
		"the end": {[]piece{{Content: "is sk-ant"}}, []piece{{Content: "is "}, {Content: "sk-ant"}}},
	} {
		h := &handed{}
		h.add("sk-ant-oat01-the-first")
		var got []piece
		l := &liveProse{handed: h, send: func(d llm.Delta) { got = append(got, d) }}
		for _, p := range one.pieces {
			l.delta(p)
		}
		l.flush()
		if !slices.Equal(got, one.want) {
			t.Errorf("%s: %+v, want %+v", what, got, one.want)
		}
	}
	(*liveProse)(nil).flush()
}

// WHAT SIGNS A BOX IN IS KNOWN IN EACH FORM IT IS HANDED IN: a variable's value, the
// credential of a header it holds, an address's password, a document's strings, a git
// setting's name with a login in it, and its value; and a word too short to be one is
// left alone, as is any other setting's name.
func TestWhatABoxWasHandedIsKnown(t *testing.T) {
	t.Parallel()
	profile, _ := harnessprofile.Builtin("claude-code")
	h := &handed{}
	h.add(credentialsOf(&profile, map[string]string{
		"ANTHROPIC_AUTH_TOKEN": "gateway-key-1", "ANTHROPIC_CUSTOM_HEADERS": "X-Team: ops\nX-Api-Key: header-key-2",
		"ANTHROPIC_BASE_URL": "https://bot:password-3@gateway.example.com", "SOME_SERVICE_TOKEN": "token-four",
		"CLAUDE_CODE_USE_BEDROCK": "1", "AWS_REGION": "eu-central-1", "TINY_KEY": "short",
		"GIT_CONFIG_KEY_0": "core.abbrev", "GIT_CONFIG_KEY_1": "url.https://bot:made%up-six@git.example.com/.insteadOf",
		"GIT_CONFIG_KEY_2": "http.extraHeader", "GIT_CONFIG_VALUE_2": "Authorization: Bearer made-up-seven",
	})...)
	h.add(`{"claudeAiOauth":{"accessToken":"sk-ant-oat01-five"}}`)
	said := "gateway-key-1 header-key-2 password-3 token-four sk-ant-oat01-five " +
		"url.https://bot:made%up-six@git.example.com/.insteadOf made-up-seven eu-central-1 1 short core.abbrev"
	want := strings.Repeat(withheld+" ", 7) + "eu-central-1 1 short core.abbrev"
	if got := h.withheld(said); got != want {
		t.Errorf("it reads %q, want %q", got, want)
	}
}
