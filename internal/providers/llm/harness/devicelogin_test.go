package harness

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/procgroup"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/childrun"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
)

// fakeDeviceLogin plays Codex's `login --device-auth`: the steps in ANSI colour,
// the address, the code's lifetime on the line before the code, then a wait for
// approval, after which it writes its login file and exits 0. It writes its pid
// to FAKE_DEVICE_PID first, where that names a file.
//
//   - FAKE_DEVICE_STREAM=stderr prints the steps on stderr instead of stdout;
//   - FAKE_DEVICE_MINUTES is the lifetime it prints (15 when unset);
//   - FAKE_DEVICE_PRINT=none prints the first step and no code, then exits
//     FAKE_EXIT, having written its login file where FAKE_DEVICE_WRITE=1;
//     =hang prints nothing and waits;
//   - FAKE_DEVICE_APPROVE names the file whose appearance is the approval:
//     $HOME/.fake/creds.json is then written with FAKE_LOGIN_KEY.
func fakeDeviceLogin() {
	if pidFile := os.Getenv("FAKE_DEVICE_PID"); pidFile != "" {
		_ = os.WriteFile(pidFile, []byte(strconv.Itoa(os.Getpid())), 0o600)
	}
	w := os.Stdout
	if os.Getenv("FAKE_DEVICE_STREAM") == "stderr" {
		w = os.Stderr
	}
	minutes := os.Getenv("FAKE_DEVICE_MINUTES")
	if minutes == "" {
		minutes = "15"
	}
	switch os.Getenv("FAKE_DEVICE_PRINT") {
	case "none":
		fmt.Fprint(w, "\x1b[1mFollow these steps to sign in with ChatGPT using device code authorization:\x1b[0m\n")
		fmt.Fprint(os.Stderr, "error: the device authorization endpoint answered 503\n")
		if os.Getenv("FAKE_DEVICE_WRITE") == "1" {
			file := filepath.Join(os.Getenv("HOME"), ".fake", "creds.json")
			_ = os.MkdirAll(filepath.Dir(file), 0o700)
			_ = os.WriteFile(file, []byte(`{"token":"`+os.Getenv("FAKE_LOGIN_KEY")+`"}`), 0o600)
		}
		code, _ := strconv.Atoi(os.Getenv("FAKE_EXIT"))
		os.Exit(code)
	case "hang":
		time.Sleep(fakeAwaitBound)
		os.Exit(0)
	}
	fmt.Fprintf(w, "\n\x1b[1mFollow these steps to sign in with ChatGPT using device code authorization:\x1b[0m\n\n"+
		"1. Open this link in your browser and sign in to your account\n"+
		"   \x1b[94mhttps://auth.openai.com/codex/device\x1b[0m\n\n"+
		"2. Enter this one-time code \x1b[90m(expires in %s minutes)\x1b[0m\n"+
		"   \x1b[94mNJR6-SRA6K\x1b[0m\n\n"+
		"\x1b[90mDevice codes are a common phishing target. Never share this code.\x1b[0m\n\n", minutes)
	approve := os.Getenv("FAKE_DEVICE_APPROVE")
	deadline := time.Now().Add(fakeAwaitBound)
	for _, err := os.Stat(approve); err != nil; _, err = os.Stat(approve) {
		if !time.Now().Before(deadline) {
			fmt.Fprintln(os.Stderr, "fake: never approved")
			os.Exit(1)
		}
		time.Sleep(10 * time.Millisecond)
	}
	file := filepath.Join(os.Getenv("HOME"), ".fake", "creds.json")
	_ = os.MkdirAll(filepath.Dir(file), 0o700)
	_ = os.WriteFile(file, []byte(`{"token":"`+os.Getenv("FAKE_LOGIN_KEY")+`"}`), 0o600)
	fmt.Fprintln(w, "Successfully logged in")
}

// deviceProvider is a provider whose harness keeps its login in one file and signs
// in by [fakeDeviceLogin], read with the SHIPPED codex profile's
// device_code_patterns, so the patterns are held to the output they were
// measured on.
func deviceProvider(t *testing.T, env map[string]string) *Provider {
	t.Helper()
	codex, err := harnessprofile.Load("codex", nil)
	if err != nil {
		t.Fatal(err)
	}
	patterns := codex.DeviceCodePatterns
	merged := map[string]string{"FAKE_STORE": "1", "FAKE_DEVICE_APPROVE": filepath.Join(t.TempDir(), "approved")}
	for k, v := range env {
		merged[k] = v
	}
	run := "-test.run=TestFakeHarness"
	return fakeProvider(t, merged, map[string]any{
		"credential_paths":  []any{".fake/creds.json"},
		"volatile_paths":    []any{".local/share/fake"},
		"device_login_args": []any{run, "store-device-login"},
		"device_code_patterns": map[string]any{
			"url": patterns.URL, "code": patterns.Code, "lifetime": patterns.Lifetime,
		},
	})
}

// approve is the person approving the code at the vendor.
func approve(t *testing.T, p *Provider) {
	t.Helper()
	if err := os.WriteFile(p.env["FAKE_DEVICE_APPROVE"], nil, 0o600); err != nil {
		t.Error(err)
	}
}

// wanted is whoever may still sign the entry in as the harness ends.
func wanted(context.Context) error { return nil }

// codes collects what a device sign-in relays.
type codes struct {
	mu  sync.Mutex
	got []DeviceCode
}

func (c *codes) relay(then func(DeviceCode)) func(DeviceCode) {
	return func(code DeviceCode) {
		c.mu.Lock()
		c.got = append(c.got, code)
		c.mu.Unlock()
		if then != nil {
			then(code)
		}
	}
}

func (c *codes) all() []DeviceCode {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]DeviceCode(nil), c.got...)
}

// A DEVICE SIGN-IN RELAYS THE ADDRESS AND THE CODE, ONCE, AND AN APPROVAL
// SIGNS THE ENTRY IN. The code is read off Codex's own output, colour and all,
// on whichever stream it is written; its lifetime off the line before it; and
// once the person approves, the login the harness wrote is the entry's, under a new
// install record.
//
// Mutation: strip no ANSI (the code is read with its colour), read stdout alone
// (the stderr case relays nothing), or call out per line (twice), and this is
// red.
func TestADeviceSignInRelaysItsCodeOnceAndAnApprovalSignsIn(t *testing.T) {
	t.Parallel()
	for _, stream := range []string{"stdout", "stderr"} {
		t.Run(stream, func(t *testing.T) {
			t.Parallel()
			p := deviceProvider(t, map[string]string{"FAKE_DEVICE_STREAM": stream, "FAKE_LOGIN_KEY": "k-device"})
			var relayed codes
			err := DeviceLogin(t.Context(), p, ownTime, relayed.relay(func(DeviceCode) { approve(t, p) }), wanted)
			if err != nil {
				t.Fatalf("DeviceLogin: %v", err)
			}
			got := relayed.all()
			if len(got) != 1 {
				t.Fatalf("relayed %d codes, want exactly one: %+v", len(got), got)
			}
			if got[0].URL != "https://auth.openai.com/codex/device" || got[0].Code != "NJR6-SRA6K" {
				t.Errorf("relayed %+v, want the address and the code the harness printed", got[0])
			}
			if got[0].Lifetime != 15*time.Minute {
				t.Errorf("the code lives %s, want the 15 minutes the harness printed", got[0].Lifetime)
			}
			if creds := readCreds(t, p); creds != `{"token":"k-device"}` {
				t.Errorf("the approved login is not the entry's: %q", creds)
			}
			if installRecord(t, p).IsZero() {
				t.Error("the device sign-in installed a login with no install record")
			}
		})
	}
}

// A LOGIN THAT MAY NOT BE KEPT LEAVES NOTHING BEHIND, however its harness ended: whoever
// may say so is asked once it has written it and before the entry has it. Refused, the
// entry keeps the login it had, and no later command finds one to carry out.
//
// Mutations: ask for a harness that signed in alone; leave the login home as it is; ask
// once it was carried out.
func TestALoginThatMayNotBeKeptLeavesNothing(t *testing.T) {
	t.Parallel()
	notTheirs := errors.New("whoever asked is signed out")
	for name, tc := range map[string]struct {
		env  map[string]string
		says string
	}{
		"signed in": {says: notTheirs.Error()},
		"failed after it": {says: "without printing a device code", env: map[string]string{
			"FAKE_DEVICE_PRINT": "none", "FAKE_EXIT": "1", "FAKE_DEVICE_WRITE": "1"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := deviceProvider(t, map[string]string{"FAKE_LOGIN_KEY": "k-held"})
			signsIn := func(keep func(context.Context) error) error {
				return DeviceLogin(t.Context(), p, ownTime, func(DeviceCode) { approve(t, p) }, keep)
			}
			if err := signsIn(wanted); err != nil {
				t.Fatalf("sign the entry in: %v", err)
			}
			for k, v := range tc.env {
				p.env[k] = v
			}
			p.env["FAKE_LOGIN_KEY"] = "k-unwanted"
			written, asked := filepath.Join(p.ws.loginHome(), ".fake", "creds.json"), 0
			err := signsIn(func(ctx context.Context) error {
				asked++
				if raw, err := os.ReadFile(written); err != nil || string(raw) != `{"token":"k-unwanted"}` {
					t.Errorf("asked while the harness has written %q (%v), want the new login", raw, err)
				}
				if creds := readCreds(t, p); creds != `{"token":"k-held"}` {
					t.Errorf("asked while the entry's login is %q, want the one before", creds)
				}
				return errors.Join(notTheirs, ctx.Err())
			})
			if err == nil || !strings.Contains(err.Error(), tc.says) || asked != 1 {
				t.Errorf("DeviceLogin = %v after asking %d times, want %q after once", err, asked, tc.says)
			}
			if creds := readCreds(t, p); creds != `{"token":"k-held"}` {
				t.Errorf("the entry's login is %q, want the one it had", creds)
			}
			for _, left := range []string{written, filepath.Join(p.ws.Root(), loginGenerationFile)} {
				if _, err := os.Stat(left); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("%s is left (%v): the next command carries that login out", left, err)
				}
			}
		})
	}
}

// NOR DOES ONE THAT NOBODY HAD SAID YES TO as its process was killed: the next command finds it
// in the login home and drops it. One that somebody had said yes to is carried out then.
//
// Mutations: carry out whatever is found; have the record say nothing of it; leave the record as
// it was after the yes.
func TestALoginLeftBeforeAnybodyAllowedItIsDropped(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		allowed bool
		want    string
	}{
		"killed before the yes": {want: `{"token":"k-held"}`},
		"killed after the yes":  {allowed: true, want: `{"token":"k-new"}`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := deviceProvider(t, map[string]string{"FAKE_LOGIN_KEY": "k-held"})
			p.profile.StatusArgs = []string{"-test.run=TestFakeHarness", "store-list"}
			signsIn := func(keep func(context.Context) error) error {
				return DeviceLogin(t.Context(), p, ownTime, func(DeviceCode) { approve(t, p) }, keep)
			}
			if err := signsIn(wanted); err != nil {
				t.Fatalf("sign the entry in: %v", err)
			}
			p.env["FAKE_LOGIN_KEY"] = "k-new"
			written, record := filepath.Join(p.ws.loginHome(), ".fake", "creds.json"), filepath.Join(p.ws.Root(), loginGenerationFile)
			// left is what a process that is killed now leaves on disk.
			left, killed := map[string][]byte{}, make(chan struct{})
			kill := func() {
				defer close(killed)
				for _, path := range []string{written, record} {
					raw, err := os.ReadFile(path)
					if err != nil {
						t.Error(err)
					}
					left[path] = raw
				}
			}
			err := signsIn(func(ctx context.Context) error {
				if !tc.allowed {
					kill()
					return errors.New("its process is gone")
				}
				// The carry waits for this lock, so it is killed after the yes and before that.
				unlock, err := p.ws.lockShared(ctx)
				go func() {
					defer unlock()
					defer kill()
					for limit := time.After(20 * time.Second); ; { //fixedwait:liveness
						if gen, open, err := readGeneration(record); err == nil && open && !gen.Asks {
							return
						}
						select {
						case <-time.After(5 * time.Millisecond): //fixedwait:liveness
						case <-limit:
							t.Error("the record of the home never said that the login may be kept")
							return
						}
					}
				}()
				return err
			})
			if <-killed; (err == nil) != tc.allowed {
				t.Fatalf("DeviceLogin = %v", err)
			}
			writeCreds(t, p, `{"token":"k-held"}`)
			if err := os.MkdirAll(filepath.Dir(written), 0o700); err != nil {
				t.Fatal(err)
			}
			for path, raw := range left {
				if err := os.WriteFile(path, raw, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if err := p.Status(t.Context(), &bytes.Buffer{}, &bytes.Buffer{}); err != nil {
				t.Fatalf("Status: %v", err)
			}
			if creds := readCreds(t, p); creds != tc.want {
				t.Errorf("the entry's login is %q once a later command ran, want %q", creds, tc.want)
			}
			for _, path := range []string{written, record} {
				if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("%s is still there (%v)", path, err)
				}
			}
		})
	}
}

// A CODE THAT LAPSES STOPS THE SIGN-IN, its process group with it, and signs
// nothing in: the deadline is the lifetime the harness printed plus the grace.
//
// Mutation: drop the deadline after the code is read, and this case waits
// for the fake's own bound and is red.
func TestADeviceCodeThatLapsesStopsTheSignIn(t *testing.T) {
	t.Parallel()
	pidFile := filepath.Join(t.TempDir(), "pid")
	p := deviceProvider(t, map[string]string{"FAKE_DEVICE_MINUTES": "2", "FAKE_DEVICE_PID": pidFile})
	timing := deviceTiming{codeWait: 20 * time.Second, lifetime: time.Hour, minute: 100 * time.Millisecond,
		grace: 100 * time.Millisecond}
	var relayed codes
	started := time.Now()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	err := deviceLogin(ctx, p, ownTime, relayed.relay(nil), wanted, timing)
	if !errors.Is(err, ErrDeviceCodeExpired) {
		t.Fatalf("DeviceLogin with a lapsed code = %v, want ErrDeviceCodeExpired", err)
	}
	if took := time.Since(started); took > 10*time.Second {
		t.Errorf("the lapsed sign-in took %s, want about the printed lifetime and the grace", took)
	}
	if got := relayed.all(); len(got) != 1 || got[0].Lifetime != 2*timing.minute {
		t.Errorf("relayed %+v, want one code living the printed two (short) minutes", got)
	}
	assertGone(t, pidFile)
	if creds := readCreds(t, p); creds != "" {
		t.Errorf("a lapsed sign-in left a login: %q", creds)
	}
}

// A CODE RELAYED AS THE WAIT FOR IT RUNS OUT IS NOT AN EXPIRED ONE. The relay
// is slow (in the engine, a write to the coordination store), and the minute
// the harness has to print its code runs out while it is relayed: the code is
// fresh, with its whole lifetime ahead, so the sign-in waits for its approval
// until that lifetime and the grace are out, and the approval signs the
// entry in.
//
// Mutation: read a code as expired whenever the wait for one runs out once it
// was read, and the sign-in fails as expired.
func TestACodeRelayedAsTheWaitForItRunsOutIsNotExpired(t *testing.T) {
	t.Parallel()
	p := deviceProvider(t, map[string]string{"FAKE_LOGIN_KEY": "k-device"})
	codeWait, rearmed := make(chan time.Time), make(chan time.Time, 4)
	var asked atomic.Int32
	timing := deviceLoginTimingDefault
	timing.after = func(at time.Time) <-chan time.Time {
		if asked.Add(1) == 1 {
			return codeWait
		}
		rearmed <- at
		return nil
	}
	// A FROZEN CLOCK, so the lapse the code is read with is exactly its
	// lifetime from this instant.
	read := time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)
	timing.now = func() time.Time { return read }
	var relayed codes
	var by time.Time
	err := deviceLogin(t.Context(), p, ownTime, relayed.relay(func(DeviceCode) {
		close(codeWait)
		select {
		case by = <-rearmed:
		case <-time.After(30 * time.Second): //fixedwait:liveness
			t.Error("the sign-in never waited on the relayed code's own lifetime")
		}
		approve(t, p)
	}), wanted, timing)
	if err != nil {
		t.Fatalf("DeviceLogin: %v", err)
	}
	if got := relayed.all(); len(got) != 1 || !by.Equal(read.Add(got[0].Lifetime+timing.grace)) {
		t.Errorf("relayed %+v and waited until %v, want one code waited for until its lapse and the grace",
			got, by)
	}
}

// A SIGN-IN THE ENGINE ENDED OVER ITS OUTPUT SAYS SO. The volume under
// state_dir refuses the room kept ahead of the sign-in's output once it has
// printed its code: the engine kills the harness, and the failure names the
// room and state_dir, never a harness that was killed.
//
// Mutation: read the wait's status before the cut, and the sign-in "did not
// finish (signal: killed)".
func TestADeviceSignInEndedOverItsOutputSaysSo(t *testing.T) {
	t.Parallel()
	p := deviceProvider(t, nil)
	p.hooks = &runHooks{Hooks: childrun.Hooks{Reserve: func(_ *os.File, off, _ int64) error {
		if off > 0 {
			return syscall.ENOSPC
		}
		return nil
	}}}
	err := DeviceLogin(t.Context(), p, ownTime, func(DeviceCode) {}, wanted)
	if err == nil {
		t.Fatal("a sign-in whose room was refused succeeded")
	}
	for _, want := range []string{"room", "state_dir"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("err = %v, want it to name %q", err, want)
		}
	}
	if strings.Contains(err.Error(), "signal: killed") {
		t.Errorf("err = %v, which reads the engine's own kill as the harness's failure", err)
	}
}

// A CANCELLED SIGN-IN KILLS ITS HARNESS and answers the cancellation, so a person
// who cancels from the dashboard leaves no process polling the vendor. Who says whether
// its login may be kept is told that it is over, so that nobody waits for them.
//
// Mutations: start the harness on a context the cancellation does not reach, and
// the call waits on the harness for the fake's whole bound here; ask on such a one.
func TestACancelledDeviceSignInKillsItsHarness(t *testing.T) {
	t.Parallel()
	pidFile := filepath.Join(t.TempDir(), "pid")
	p := deviceProvider(t, map[string]string{"FAKE_DEVICE_PID": pidFile})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var relayed codes
	started := time.Now()
	var asked error
	err := DeviceLogin(ctx, p, ownTime, relayed.relay(func(DeviceCode) { cancel() }), func(ctx context.Context) error {
		asked = ctx.Err()
		return nil
	})
	if !errors.Is(err, context.Canceled) || !errors.Is(asked, context.Canceled) {
		t.Fatalf("DeviceLogin cancelled = %v, whether to keep its login asked on %v; want context.Canceled twice", err, asked)
	}
	if took := time.Since(started); took > termGrace+5*time.Second {
		t.Errorf("the cancelled sign-in returned after %s, want once its harness was stopped", took)
	}
	assertGone(t, pidFile)
	if creds := readCreds(t, p); creds != "" {
		t.Errorf("a cancelled sign-in left a login: %q", creds)
	}
}

// assertGone fails the case unless the process whose pid is in pidFile, and
// its group, is gone.
func assertGone(t *testing.T, pidFile string) {
	t.Helper()
	raw, err := os.ReadFile(pidFile) //nolint:gosec // the case's own file
	if err != nil {
		t.Fatalf("the fake never wrote its pid: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	if procgroup.Exists(pid) {
		t.Errorf("the device sign-in's harness (pid %d) outlived the sign-in", pid)
	}
}

// A HARNESS THAT PRINTS NO CODE IS A FAILURE THAT SAYS SO, and relays nothing:
// one that exits without one is reported with what it did print, and one that
// prints nothing at all is stopped once the code's wait is out rather than held
// for a code's whole lifetime.
//
// Mutation: read a code-less exit 0 as approval, or drop the code's wait, and
// this is red.
func TestADeviceSignInThatPrintsNoCodeFails(t *testing.T) {
	t.Parallel()
	t.Run("exits", func(t *testing.T) {
		t.Parallel()
		p := deviceProvider(t, map[string]string{"FAKE_DEVICE_PRINT": "none", "FAKE_EXIT": "1"})
		var relayed codes
		err := DeviceLogin(t.Context(), p, ownTime, relayed.relay(nil), wanted)
		if err == nil || !strings.Contains(err.Error(), "without printing a device code") ||
			!strings.Contains(err.Error(), "503") {
			t.Errorf("DeviceLogin = %v, want a failure naming the missing code and what the harness said", err)
		}
		if got := relayed.all(); len(got) != 0 {
			t.Errorf("relayed %+v from a harness that printed no code", got)
		}
	})
	t.Run("exits 0", func(t *testing.T) {
		t.Parallel()
		// Even one that left a login: nobody was shown a code to approve.
		p := deviceProvider(t, map[string]string{"FAKE_DEVICE_PRINT": "none", "FAKE_EXIT": "0",
			"FAKE_DEVICE_WRITE": "1", "FAKE_LOGIN_KEY": "k-unshown"})
		if err := DeviceLogin(t.Context(), p, ownTime, func(DeviceCode) {}, wanted); err == nil {
			t.Error("a harness that exited 0 without a code was taken as approved")
		}
	})
	t.Run("hangs", func(t *testing.T) {
		t.Parallel()
		p := deviceProvider(t, map[string]string{"FAKE_DEVICE_PRINT": "hang"})
		timing := deviceLoginTimingDefault
		timing.codeWait = 200 * time.Millisecond
		started := time.Now()
		err := deviceLogin(t.Context(), p, ownTime, func(DeviceCode) {}, wanted, timing)
		if err == nil || !strings.Contains(err.Error(), "printed no device code within") {
			t.Errorf("DeviceLogin = %v, want the code's wait reported", err)
		}
		if took := time.Since(started); took > 20*time.Second {
			t.Errorf("a harness that printed nothing held the sign-in for %s", took)
		}
	})
}

// A DEVICE SIGN-IN IS REFUSED WHERE IT COULD SIGN NOTHING IN: a harness with no
// device sign-in, and an entry whose calls read no login (api-key, env). The
// refusal comes before any process starts.
//
// Mutation: drop either refusal, and its case is red.
func TestADeviceSignInIsRefusedWhereNoLoginIsRead(t *testing.T) {
	t.Parallel()
	t.Run("no device sign-in", func(t *testing.T) {
		t.Parallel()
		p := fileProvider(t, nil)
		if err := DeviceLogin(t.Context(), p, ownTime, func(DeviceCode) {}, wanted); !errors.Is(err, ErrNoLoginCommand) {
			t.Errorf("DeviceLogin on a harness with none = %v, want ErrNoLoginCommand", err)
		}
	})
	for _, mode := range []AuthMode{AuthAPIKey, AuthEnv} {
		t.Run(string(mode), func(t *testing.T) {
			t.Parallel()
			p := deviceProvider(t, nil)
			p.auth = Auth{Mode: mode, APIKey: "sk-entry"}
			err := DeviceLogin(t.Context(), p, ownTime, func(DeviceCode) { t.Error("a refused sign-in relayed a code") }, wanted)
			if err == nil || !strings.Contains(err.Error(), "not signed in by a login") {
				t.Errorf("DeviceLogin under %s = %v, want it refused as reading no login", mode, err)
			}
		})
	}
}
