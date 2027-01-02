package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/fleetlink"
	"github.com/crewlet/crewlet/internal/hostbox"
	"github.com/crewlet/crewlet/internal/machine"
	"github.com/crewlet/crewlet/internal/nodejoin"
	"github.com/crewlet/crewlet/internal/shellword"
	"github.com/crewlet/crewlet/internal/version"
)

// `crewlet join` makes the machine that it runs on a server of a company's. Somebody makes a code for it under Settings › Nodes, which shows
// this command whole. It says what machine this is, waits until a person has let it in, and writes the settings file that it is given. Why it
// can take the company for the company, and the company it for the machine that was let in, is internal/nodejoin's to say.
//
// IT RUNS AS WHOEVER IS TO RUN CREWLET, and keeps to one directory. The same line run again goes on where it was, since this machine's key
// stays in there until the settings are: whoever lets the machine in lets that key in.

const joinUsage = "usage: crewlet join <address> <code> [-dir DIR] [-installed]"

const (
	// joinTerm is how long one request may take, its answer and all. A node gives itself less for one.
	joinTerm = 30 * time.Second

	// joinPatience is how long it goes on without a word of the company's. No machine is waited for longer.
	joinPatience = 24 * time.Hour

	// joinAsksAnew is how often in a row a node that knows no such code is asked again: it may not have heard yet of the key that the code
	// was made with.
	joinAsksAnew = 3

	// joinKeyFile is the name of the file that keeps this machine's key until it has joined.
	joinKeyFile = "join.key"
)

func runJoin(args []string, stdout, stderr io.Writer) error {
	var named []string
	for word, rest := splitSubject(args); word != ""; word, rest = splitSubject(args) {
		named, args = append(named, word), rest
	}
	flags := flag.NewFlagSet("join", flag.ContinueOnError)
	flags.SetOutput(stderr)
	dir := flags.String("dir", ".", "the directory for this server's settings file and its data, made where it isn't there")
	installed := flags.Bool("installed", false, "for the script that the dashboard's line runs, which starts the server itself: leave out how to")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if named = append(named, flags.Args()...); len(named) != 2 {
		fmt.Fprintln(stderr, joinUsage)
		return errors.New("name the address that the company's dashboard is opened at, and the code that it shows for this server")
	}
	address, err := joinAddress(named[0])
	if err != nil {
		return err
	}
	code, err := nodejoin.ParseCode(named[1])
	if err != nil {
		return err
	}
	whole, err := filepath.Abs(*dir)
	if err != nil {
		return fmt.Errorf("find the directory of this server: %w", err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return (&joiner{address: address, code: code, dir: whole, client: fleetlink.Client(), every: nodejoin.AskEvery, installed: *installed,
		out: stdout}).join(ctx)
}

// joinAddress is the address that a person named, as the paths of the company's API go behind it.
func joinAddress(named string) (string, error) {
	at, err := url.Parse(strings.TrimSpace(named))
	if err != nil || at.Scheme != "https" && at.Scheme != "http" || at.Hostname() == "" || at.User != nil || at.RawQuery != "" || at.Fragment != "" {
		// NOT WHAT WAS NAMED, which may hold a password, or be the code.
		return "", errors.New("the first word is no address that a dashboard is opened at: it reads as https://crewlet.example.com does, with no " +
			"name, password or query in it")
	}
	return strings.TrimRight(at.String(), "/"), nil
}

// joiner is a machine that joins the company whose dashboard is opened at address.
type joiner struct {
	address string
	code    nodejoin.Code
	// dir is the whole path of the directory that everything of this server goes into.
	dir    string
	client *http.Client
	// every is how long it waits before it asks again.
	every time.Duration
	// installed is that whoever runs this starts the server then.
	installed bool
	out       io.Writer

	key nodejoin.Key
	ask nodejoin.Ask
}

// settings is where this server's settings file goes: where `crewlet run` looks for one in that directory.
func (j *joiner) settings() string { return filepath.Join(j.dir, defaultBootstrapPath) }

func (j *joiner) join(ctx context.Context) error {
	switch _, err := os.Lstat(j.settings()); {
	case err == nil:
		return fmt.Errorf("this machine has settings already, in %s: start it with `%s`, or name another directory with -dir", j.settings(),
			j.start())
	case !errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("see whether this machine has settings already: %w", err)
	}
	if err := os.MkdirAll(j.dir, hostbox.DirMode); err != nil {
		return fmt.Errorf("make the directory of this server: %w", err)
	}
	// WRITTEN BEFORE ANYBODY IS ASKED, so a directory that takes no file is said now and not once somebody has let the machine in.
	key, err := joinKey(filepath.Join(j.dir, joinKeyFile))
	if err != nil {
		return err
	}
	port, err := freePort(ctx)
	if err != nil {
		return err
	}
	j.key, j.ask = key, nodejoin.Ask{Key: key.Public(), Machine: thisMachine(ctx), Wants: nodejoin.Wants{Address: j.address, Dir: j.dir, Port: port}}
	// WHERE AN ADDRESS SENDS ELSEWHERE, that one is for a person to name: it is what this server dials from now on.
	client := *j.client
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	j.client = &client
	answer, err := j.waits(ctx)
	if err != nil {
		return err
	}
	if err := j.keeps(answer); err != nil {
		return err
	}
	fmt.Fprintf(j.out, "This machine has joined, as %s. Its settings are in %s, with the company's keys in them: keep that file to yourself.\n",
		answer.Node, j.settings())
	if !j.installed {
		fmt.Fprintf(j.out, "Start it with: %s\n", j.start())
	}
	return nil
}

// start is the command that starts this server.
func (j *joiner) start() string { return "crewlet run " + shellword.Word(j.settings()) }

// joinKey is this machine's key, the one in the file at path where an earlier run left one.
func joinKey(path string) (nodejoin.Key, error) {
	raw, err := os.ReadFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return nodejoin.Key{}, fmt.Errorf("read this machine's key: %w", err)
	default:
		key, broken := nodejoin.ParseKey(raw)
		if broken != nil {
			return nodejoin.Key{}, fmt.Errorf("%w\n\nRemove %s, and run this line again", broken, path)
		}
		return key, nil
	}
	key, err := nodejoin.NewKey()
	if err != nil {
		return nodejoin.Key{}, err
	}
	if raw, err = key.Bytes(); err != nil {
		return nodejoin.Key{}, err
	}
	if err := hostbox.ReplaceFile(path, bytes.NewReader(raw)); err != nil {
		return nodejoin.Key{}, fmt.Errorf("keep this machine's key: %w", err)
	}
	return key, nil
}

// freePort is a port that nothing listens on here: the one that Crewlet serves on where it is told no other, else whichever the system gives.
func freePort(ctx context.Context) (int, error) {
	var last error
	for _, port := range []int{config.DefaultAPIPort, 0} {
		free, err := (&net.ListenConfig{}).Listen(ctx, "tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
		if err != nil {
			last = err
			continue
		}
		_ = free.Close()
		if at, is := free.Addr().(*net.TCPAddr); is {
			return at.Port, nil
		}
	}
	return 0, fmt.Errorf("find a port that is free on this machine: %w", last)
}

// thisMachine is what this one says of itself, for the person who decides. What it can't tell stays zero.
func thisMachine(ctx context.Context) nodejoin.Machine {
	name, _ := os.Hostname()
	out := nodejoin.Machine{Name: cmp.Or(nodejoin.Shown(name, nodejoin.MaxNameBytes), "unnamed"), System: runtime.GOOS, Arch: runtime.GOARCH,
		Version: nodejoin.Shown(version.String(), nodejoin.MaxWordBytes)}
	now, _, _ := machine.NewMeter(func() []machine.Dir { return nil },
		func(context.Context) (machine.Counted, error) { return machine.Counted{}, nil }).Read(ctx)
	if now.CPU != nil {
		out.Cores = int(math.Ceil(now.CPU.Cores))
	}
	if now.Memory != nil {
		out.Memory = uint64(max(now.Memory.Total, 0))
	}
	return out
}

// waits asks until somebody has decided, and gives the answer that the settings are in.
func (j *joiner) waits(ctx context.Context) (nodejoin.Answer, error) {
	again := time.NewTicker(j.every)
	defer again.Stop()
	heard, unknown := time.Now(), 0
	waiting, last := false, ""
	for {
		answer, signed, err := j.asks(ctx)
		refusal, refused := errors.AsType[*nodeRefusal](err)
		if signed {
			heard = time.Now()
		}
		if unknown++; signed || !refused {
			unknown = 0 // Only a code that no node knows is refused unsigned ([joiner.asks]).
		}
		switch {
		case ctx.Err() != nil:
			return nodejoin.Answer{}, errors.New("stopped before anybody let this machine in: run the same line again to go on from here")
		case unknown == joinAsksAnew, signed && refused && refusal.Status < http.StatusInternalServerError:
			return nodejoin.Answer{}, refusal
		case unknown > 0:
		case err != nil && time.Since(heard) > joinPatience:
			return nodejoin.Answer{}, fmt.Errorf("the company hasn't answered this machine for a day: %w", err)
		case err != nil:
			if why := joinTrouble(err); why != last {
				fmt.Fprintf(j.out, "No answer yet, so it asks again every %s: %v\n", j.every, err)
				last = why
			}
		case answer.Step == nodejoin.Given:
			return answer, nil
		case answer.Step == nodejoin.Refused:
			return nodejoin.Answer{}, errors.New("this machine was turned away. Another code under Settings › Nodes lets it ask again")
		default:
			if !waiting {
				fmt.Fprintf(j.out, "This machine asked to join the company at %s.\nLet it in there, under Settings › Nodes: it is the one that shows %s.\n",
					j.address, nodejoin.Characters(j.ask.Key))
			}
			waiting, last = true, ""
		}
		select {
		case <-ctx.Done():
		case <-again.C:
		}
	}
}

// joinTrouble tells one reason for no answer from another. Of a broken connection it leaves out the addresses, which are others each time.
func joinTrouble(err error) string {
	if broke, is := errors.AsType[*net.OpError](err); is {
		return broke.Op + " " + broke.Err.Error()
	}
	return err.Error()
}

// asks asks once, and says whether the company signed what came back. WHAT NOBODY SIGNED IS NO WORD OF THE COMPANY'S: it may be a proxy's, or
// that of a node that is starting, and it neither lets this machine in nor turns it away.
func (j *joiner) asks(ctx context.Context) (nodejoin.Answer, bool, error) {
	j.ask.Nonce = nodejoin.NewNonce()
	body, err := json.Marshal(j.ask)
	if err != nil {
		return nodejoin.Answer{}, false, fmt.Errorf("encode the request: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, joinTerm)
	defer cancel()
	path := nodejoin.AskPath + j.code.ID()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, j.address+path, bytes.NewReader(body))
	if err != nil {
		return nodejoin.Answer{}, false, err
	}
	asked := j.code.Asks(req.Method, path, body)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(nodejoin.Header, asked)
	resp, err := callNode(j.client, j.address, req, "")
	if err != nil {
		return nodejoin.Answer{}, false, err
	}
	defer func() { _ = resp.Body.Close() }()
	said, err := io.ReadAll(io.LimitReader(resp.Body, nodejoin.MaxAnswerBytes))
	if err != nil {
		return nodejoin.Answer{}, false, fmt.Errorf("read what %s answered: %w", j.address, err)
	}
	signed := nodejoin.Signed(resp.Header.Get(nodejoin.Header), j.code.Answers(asked, resp.StatusCode, said))
	switch {
	case signed && resp.StatusCode == http.StatusOK:
		var answer nodejoin.Answer
		if err := json.Unmarshal(said, &answer); err != nil {
			return nodejoin.Answer{}, true, fmt.Errorf("read what the company answered: %w", err)
		}
		return answer, true, nil
	case signed:
		return nodejoin.Answer{}, true, nodeError(resp.StatusCode, said, false)
	case resp.StatusCode == http.StatusOK && httpjson.Marked(resp.Header):
		// WITHOUT WHAT CAME BACK, which may be somebody's settings.
		return nodejoin.Answer{}, false, fmt.Errorf("what came back isn't as the company signed it, so something between this machine and %s "+
			"changes it", j.address)
	case resp.StatusCode == http.StatusNotFound && engineCode(resp.Header, said) == string(httpjson.CodeJoinUnknown):
		return nodejoin.Answer{}, false, &nodeRefusal{Status: resp.StatusCode, Code: string(httpjson.CodeJoinUnknown),
			msg: "no server of the company at " + j.address + " made that code: paste the whole line again, as it is shown under Settings › Nodes"}
	}
	return nodejoin.Answer{}, false, fleetlink.Refusal(resp, said, path, nodejoin.AskPath)
}

// keeps writes what answer holds, THE SETTINGS FILE LAST: where that one is the machine has joined, and whatever it names is there.
func (j *joiner) keeps(answer nodejoin.Answer) error {
	plain, err := j.key.Open(j.code.ID(), answer.Sealed)
	if err != nil {
		return err
	}
	var given nodejoin.Settings
	if err := json.Unmarshal(plain, &given); err != nil {
		return fmt.Errorf("read the settings that this machine was given: %w", err)
	}
	if _, err := config.ParseBootstrap([]byte(given.File), config.EnvOnly()); err != nil {
		return fmt.Errorf("this is Crewlet %s, which can't go by the settings that the company gave it: run this line again with the release that "+
			"the company's servers run: %w", version.String(), err)
	}
	for _, name := range slices.Sorted(maps.Keys(given.Beside)) {
		if name != filepath.Base(name) || !filepath.IsLocal(name) || name == defaultBootstrapPath {
			return fmt.Errorf("the settings that this machine was given come with a file named %q, which none beside them may be", name)
		}
		if err := hostbox.ReplaceFile(filepath.Join(j.dir, name), bytes.NewReader(given.Beside[name])); err != nil {
			return fmt.Errorf("write a file that this machine's settings name: %w", err)
		}
	}
	if err := hostbox.ReplaceFile(j.settings(), strings.NewReader(given.File)); err != nil {
		return fmt.Errorf("write this machine's settings: %w", err)
	}
	if err := hostbox.SyncDir(j.dir); err != nil {
		return fmt.Errorf("keep this machine's settings: %w", err)
	}
	if err := os.Remove(filepath.Join(j.dir, joinKeyFile)); err != nil {
		return fmt.Errorf("remove this machine's key, which has no use any more: %w", err)
	}
	return nil
}
