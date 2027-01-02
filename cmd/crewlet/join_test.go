package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/api"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/httpx/httpxtest"
	"github.com/crewlet/crewlet/internal/nodejoin"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
)

// joinedAt is the address of the company that the cases' machines join.
const joinedAt = "https://crewlet.example.com"

// joinedCompany is what a machine finds at a company's address. It answers each request with the next of its replies, and with the last of
// them from then on.
type joinedCompany struct {
	code    nodejoin.Code
	replies []joinReply

	mu      sync.Mutex
	began   time.Time
	heard   []nodejoin.Ask
	at      []time.Time
	refused error // the first request that no node would hear
}

// joinReply answers what a machine asked. signs is the company's signature on an answer to that.
type joinReply func(w http.ResponseWriter, is nodejoin.Ask, signs func(status int, body []byte) string)

func companyAt(t *testing.T, replies ...joinReply) *joinedCompany {
	t.Helper()
	return &joinedCompany{code: nodejoin.CodeOf(nodejoin.NewID(), []byte("the company's key")), replies: replies, began: time.Now()}
}

func (c *joinedCompany) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	signature := r.Header.Get(nodejoin.Header)
	var is nodejoin.Ask
	if err == nil {
		err = json.Unmarshal(body, &is)
	}
	if err == nil {
		err = is.Validate()
	}
	if err == nil && !nodejoin.Signed(signature, c.code.Asks(http.MethodPost, nodejoin.AskPath+c.code.ID(), body)) {
		err = errors.New("the code didn't sign it")
	}
	c.mu.Lock()
	if c.refused == nil {
		c.refused = err
	}
	answers := c.replies[min(len(c.heard), len(c.replies)-1)]
	c.heard, c.at = append(c.heard, is), append(c.at, time.Now())
	c.mu.Unlock()
	answers(w, is, func(status int, body []byte) string { return c.code.Answers(signature, status, body) })
}

// asked is every request so far, and when each came.
func (c *joinedCompany) asked(t *testing.T) ([]nodejoin.Ask, []time.Time) {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.refused != nil {
		t.Errorf("a node would hear no such request: %v", c.refused)
	}
	return slices.Clone(c.heard), slices.Clone(c.at)
}

// says is an answer as a node gives it: marked as the engine's, and signed.
func says(answer nodejoin.Answer) joinReply {
	return written(func(w http.ResponseWriter, _ nodejoin.Ask) {
		_ = json.NewEncoder(w).Encode(answer)
	})
}

// saysNo is the refusal for err, as a node gives it, signed.
func saysNo(err error) joinReply {
	return written(func(w http.ResponseWriter, _ nodejoin.Ask) { api.RenderJoinRefusal(err).Write(w) })
}

// gives is settings for the machine that asks, sealed for the join with id.
func gives(t *testing.T, id, node string, settings nodejoin.Settings) joinReply {
	t.Helper()
	plain, err := json.Marshal(settings)
	if err != nil {
		t.Fatal(err)
	}
	return written(func(w http.ResponseWriter, is nodejoin.Ask) {
		sealed, err := nodejoin.Seal(is.Key, id, plain)
		if err != nil {
			t.Errorf("seal what the machine is given: %v", err)
		}
		_ = json.NewEncoder(w).Encode(nodejoin.Answer{Step: nodejoin.Given, Node: node, Sealed: sealed})
	})
}

// written is a node's answer, which is signed once it is whole.
func written(write func(w http.ResponseWriter, is nodejoin.Ask)) joinReply {
	return func(w http.ResponseWriter, is nodejoin.Ask, signs func(int, []byte) string) {
		whole := httptest.NewRecorder()
		whole.Header().Set(httpjson.EngineHeader, httpjson.EngineHeaderValue)
		write(whole, is)
		for name, values := range whole.Header() {
			w.Header()[name] = values
		}
		if signature := signs(whole.Code, whole.Body.Bytes()); signature != "" {
			w.Header().Set(nodejoin.Header, signature)
		}
		w.WriteHeader(whole.Code)
		_, _ = w.Write(whole.Body.Bytes())
	}
}

// signedBy is the answer with another signature on it than the company's.
func signedBy(signature string, answers joinReply) joinReply {
	return func(w http.ResponseWriter, is nodejoin.Ask, _ func(int, []byte) string) {
		answers(w, is, func(int, []byte) string { return signature })
	}
}

// unsigned is the answer as it is where no code of the company's asked.
func unsigned(answers joinReply) joinReply { return signedBy("", answers) }

// inFront is the answer of something that stands before the company's servers.
func inFront(status int, location string) joinReply {
	return func(w http.ResponseWriter, _ nodejoin.Ask, _ func(int, []byte) string) {
		if location != "" {
			w.Header().Set("Location", location)
		}
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, "<html><title>Gateway</title></html>")
	}
}

// joinsCompany is a machine that joins c from dir, and what it says meanwhile.
func joinsCompany(t *testing.T, c *joinedCompany, dir string) (*joiner, *lockedBuffer) {
	t.Helper()
	said := &lockedBuffer{}
	return &joiner{address: joinedAt, code: c.code, dir: dir, client: httpxtest.InProcess(t, c), every: nodejoin.AskEvery, out: said}, said
}

// joinedFile is a settings file that a server which joins can go by, as far as its command looks.
func joinedFile(dir string) string {
	return "node: {id: agents-1, roles: [seats]}\nstore: {path: " + filepath.Join(dir, "node.db") + ", scratch: true}\n" +
		"stream: {leaf: {urls: [\"" + joinedAt + "\"]}}\n" + fixtureKeyring
}

// inDir is the files in dir, each with its mode.
func inDir(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	out := []string{}
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, entry.Name()+" "+info.Mode().String())
	}
	return out
}

// A MACHINE ASKS UNTIL SOMEBODY HAS DECIDED, and then it has its settings, in files that only whoever ran the command reads, and no key of its own
// any more. It asks every five seconds with one key and never with the same words, and says once how a person knows it.
//
// Mutations, each red: ask with a new key each time; with one nonce; say again that it waits; leave the key's file; write the files with the
// umask's mode.
func TestAMachineAsksUntilItIsLetIn(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "crewlet")
	synctest.Test(t, func(t *testing.T) {
		c := companyAt(t)
		c.replies = []joinReply{says(nodejoin.Answer{Step: nodejoin.Asked}), says(nodejoin.Answer{Step: nodejoin.Asked}),
			says(nodejoin.Answer{Step: "a step that a later release has"}),
			gives(t, c.code.ID(), "agents-1", nodejoin.Settings{File: joinedFile(dir), Beside: map[string][]byte{"nats.creds": []byte("a credential")}})}
		j, said := joinsCompany(t, c, dir)
		if err := j.join(t.Context()); err != nil {
			t.Fatalf("join: %v\n%s", err, said)
		}
		asks, at := c.asked(t)
		if len(asks) != 4 {
			t.Fatalf("it asked %d times, want once for each answer", len(asks))
		}
		for i, when := range at {
			if got, want := when.Sub(c.began), time.Duration(i)*5*time.Second; got != want {
				t.Errorf("request %d came after %v, want %v", i+1, got, want)
			}
		}
		nonces := map[string]bool{}
		for _, is := range asks {
			nonces[is.Nonce] = true
			if !bytes.Equal(is.Key, asks[0].Key) {
				t.Error("it asked with two keys, so a person lets in one machine and another comes for the settings")
			}
		}
		if len(nonces) != len(asks) {
			t.Errorf("%d requests have %d nonces, so an old answer passes for a new one", len(asks), len(nonces))
		}
		if wants := asks[0].Wants; wants.Address != joinedAt || wants.Dir != dir {
			t.Errorf("its settings are to be written for %+v, want %s and %s", wants, joinedAt, dir)
		}
		if knows := nodejoin.Characters(asks[0].Key); strings.Count(said.String(), knows) != 1 {
			t.Errorf("it is to say once that it shows %s, and said:\n%s", knows, said)
		}
	})
	if got, want := inDir(t, dir), []string{"crewlet.yaml -rw-------", "nats.creds -rw-------"}; !slices.Equal(got, want) {
		t.Errorf("the directory holds %q, want %q", got, want)
	}
	for name, want := range map[string]string{"crewlet.yaml": joinedFile(dir), "nats.creds": "a credential"} {
		if got, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(got) != want {
			t.Errorf("%s holds %q (%v), want %q", name, got, err, want)
		}
	}
}

// HOW TO START THE SERVER IS SAID TO WHOEVER HAS TO, which the line of the dashboard's does itself.
//
// Mutation: say it to both, or to neither.
func TestHowToStartAServerIsSaidToWhoeverHasTo(t *testing.T) {
	t.Parallel()
	for _, installed := range []bool{false, true} {
		dir := t.TempDir()
		synctest.Test(t, func(t *testing.T) {
			c := companyAt(t)
			c.replies = []joinReply{gives(t, c.code.ID(), "agents-1", nodejoin.Settings{File: joinedFile(dir)})}
			j, said := joinsCompany(t, c, dir)
			j.installed = installed
			if err := j.join(t.Context()); err != nil {
				t.Fatalf("join: %v\n%s", err, said)
			}
			if got := strings.Contains(said.String(), "Start it with: "); got == installed || !strings.Contains(said.String(), "has joined, as agents-1") {
				t.Errorf("with the line that starts it (%t) it said:\n%s", installed, said)
			}
		})
	}
}

// THE SAME LINE GOES ON WHERE IT WAS STOPPED: whoever let the machine in let its key in.
//
// Mutation: keep the key nowhere.
func TestTheSameLineGoesOnWhereItWasStopped(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	synctest.Test(t, func(t *testing.T) {
		c := companyAt(t, says(nodejoin.Answer{Step: nodejoin.Asked}))
		first, said := joinsCompany(t, c, dir)
		ctx, stop := context.WithTimeout(t.Context(), 12*time.Second)
		defer stop()
		if err := first.join(ctx); err == nil || !strings.Contains(err.Error(), "run the same line again") {
			t.Fatalf("stopped while it waited it ends with %v, want how to go on\n%s", err, said)
		}
		c.replies = []joinReply{gives(t, c.code.ID(), "agents-1", nodejoin.Settings{File: joinedFile(dir)})}
		second, said := joinsCompany(t, c, dir)
		if err := second.join(t.Context()); err != nil {
			t.Fatalf("join: %v\n%s", err, said)
		}
		if asks, _ := c.asked(t); !bytes.Equal(asks[0].Key, asks[len(asks)-1].Key) {
			t.Error("run again it is another machine than the one that was let in")
		}
	})
}

// ONLY THE COMPANY IS BELIEVED, whoever answers at its address. What it didn't sign, or signed for another request, neither lets the machine in
// nor turns it away.
//
// Mutations, each red: believe an answer whoever signed it; end at the first refusal of anybody's; repeat what came back unsigned.
func TestOnlyTheCompanyIsBelieved(t *testing.T) {
	t.Parallel()
	asked := says(nodejoin.Answer{Step: nodejoin.Asked})
	dir := t.TempDir()
	c := companyAt(t)
	settings := gives(t, c.code.ID(), "agents-1", nodejoin.Settings{File: joinedFile(dir)})
	for name, other := range map[string]joinReply{
		"settings that nobody signed":       unsigned(settings),
		"settings that another code signed": signedBy(nodejoin.CodeOf(c.code.ID(), []byte("another key")).Answers("", http.StatusOK, nil), settings),
		"that it is turned away":            unsigned(says(nodejoin.Answer{Step: nodejoin.Refused})),
		"that its code is another's":        unsigned(saysNo(engine.ErrJoinUsed)),
		"a proxy whose server is away":      inFront(http.StatusBadGateway, ""),
		"a proxy that wants a sign-in":      inFront(http.StatusForbidden, ""),
		"a proxy that sends it elsewhere":   inFront(http.StatusFound, "https://login.example.com/?to=crewlet"),
		"a server that isn't Crewlet's":     inFront(http.StatusNotFound, ""),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				c := &joinedCompany{code: c.code, began: time.Now(), replies: []joinReply{other, other, other, other, asked}}
				j, said := joinsCompany(t, c, t.TempDir())
				ctx, stop := context.WithTimeout(t.Context(), 22*time.Second)
				defer stop()
				if err := j.join(ctx); err == nil || !strings.Contains(err.Error(), "stopped before anybody let this machine in") {
					t.Errorf("it ended with %v, want it to go on asking", err)
				}
				if asks, _ := c.asked(t); len(asks) != 5 {
					t.Errorf("it asked %d times, want it to go on after each of four answers", len(asks))
				}
				if got := strings.Count(said.String(), "No answer yet"); got != 1 {
					t.Errorf("it said %d times why it has no answer, want once:\n%s", got, said)
				}
				if !strings.Contains(said.String(), "asked to join the company") {
					t.Errorf("it never said that it waits to be let in:\n%s", said)
				}
				if strings.Contains(said.String(), `"sealed"`) {
					t.Errorf("it repeats what nobody of the company's signed:\n%s", said)
				}
				if got := inDir(t, j.dir); len(got) != 1 {
					t.Errorf("it wrote %q, want its own key alone", got)
				}
			})
		})
	}
}

// WHAT THE COMPANY REFUSES IS OVER, and is said in its own words. What it can't answer just now is asked again.
//
// Mutations, each red: go on after a refusal; end where a node can't reach its store.
func TestARefusalOfTheCompanysEndsTheCommand(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		said joinReply
		want string
	}{
		"another machine has the code": {saysNo(engine.ErrJoinUsed), "Another machine asked with that code already"},
		"the code is over":             {saysNo(engine.ErrNoJoin), "Make another code under Settings › Nodes"},
		"somebody turned it away":      {says(nodejoin.Answer{Step: nodejoin.Refused}), "turned away"},
		"no settings can be made": {saysNo(&engine.NoJoinSettings{Why: errors.New("the broker is on a loopback address")}),
			"the broker is on a loopback address"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				c := companyAt(t, saysNo(engine.ErrJoinUnanswered), saysNo(errors.New("a fault")), tc.said)
				j, said := joinsCompany(t, c, t.TempDir())
				if err := j.join(t.Context()); err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Errorf("it ended with %v, want %q\n%s", err, tc.want, said)
				}
				if asks, _ := c.asked(t); len(asks) != 3 {
					t.Errorf("it asked %d times, want it to go on after what was no refusal and to end at the first", len(asks))
				}
			})
		})
	}
}

// A CODE THAT A NODE DOESN'T KNOW MAY BE ONE THAT IT HASN'T HEARD THE KEY OF, so that is believed the third time in a row.
//
// Mutations, each red: believe it at once; never; count those that an answer came between.
func TestAnUnknownCodeIsBelievedTheThirdTime(t *testing.T) {
	t.Parallel()
	unknown, asked := unsigned(saysNo(engine.ErrNoJoin)), says(nodejoin.Answer{Step: nodejoin.Asked})
	synctest.Test(t, func(t *testing.T) {
		c := companyAt(t, unknown, unknown, asked, unknown, unknown, inFront(http.StatusBadGateway, ""), unknown, unknown, unknown, asked)
		j, said := joinsCompany(t, c, t.TempDir())
		if err := j.join(t.Context()); err == nil || !strings.Contains(err.Error(), "paste the whole line again") {
			t.Errorf("it ended with %v, want that the code is none of the company's\n%s", err, said)
		}
		if asks, _ := c.asked(t); len(asks) != 9 {
			t.Errorf("it asked %d times, want nine: three in a row didn't know the code only then", len(asks))
		}
	})
}

// IT DOESN'T ASK FOR EVER: after a day without a word of the company's no join is open that this machine could have asked for.
//
// Mutations, each red: count from the start; never end.
func TestAMachineGivesUpAfterADayOfSilence(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		gone := inFront(http.StatusBadGateway, "")
		replies := slices.Repeat([]joinReply{gone}, int(time.Hour/nodejoin.AskEvery))
		c := companyAt(t, append(replies, says(nodejoin.Answer{Step: nodejoin.Asked}), gone)...)
		j, said := joinsCompany(t, c, t.TempDir())
		if err := j.join(t.Context()); err == nil || !strings.Contains(err.Error(), "hasn't answered this machine for a day") {
			t.Errorf("it ended with %v, want that nobody answered\n%s", err, said)
		}
		if ran, want := time.Since(c.began), 25*time.Hour; ran < want || ran > want+2*nodejoin.AskEvery {
			t.Errorf("it gave up after %v, want a day after the last answer, which came after an hour", ran)
		}
	})
}

// NOTHING IS WRITTEN THAT THIS MACHINE COULDN'T START WITH, nor anywhere but beside its settings, and its key stays for the same line to go on with.
//
// Mutations, each red: write what this release can't read; take a name as it comes; remove the key first.
func TestNoSettingsAreKeptThatThisMachineCannotGoBy(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		file   func(dir string) string
		beside string
		want   string
	}{
		"of a later release": {file: func(dir string) string { return joinedFile(dir) + "a_setting_of_a_later_release: 1\n" },
			want: "the release that the company's servers run"},
		"with a file above them":    {file: joinedFile, beside: "../elsewhere.pem", want: "../elsewhere.pem"},
		"with one of a whole path":  {file: joinedFile, beside: "/tmp/elsewhere.pem", want: "/tmp/elsewhere.pem"},
		"with one in their place":   {file: joinedFile, beside: "crewlet.yaml", want: "crewlet.yaml"},
		"with one that has no name": {file: joinedFile, beside: "..", want: `".."`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			above := t.TempDir()
			dir := filepath.Join(above, "crewlet")
			synctest.Test(t, func(t *testing.T) {
				c := companyAt(t)
				given := nodejoin.Settings{File: tc.file(dir)}
				if tc.beside != "" {
					given.Beside = map[string][]byte{tc.beside: []byte("words")}
				}
				c.replies = []joinReply{gives(t, c.code.ID(), "agents-1", given)}
				j, said := joinsCompany(t, c, dir)
				if err := j.join(t.Context()); err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Errorf("it ended with %v, want %q\n%s", err, tc.want, said)
				}
			})
			if got, want := inDir(t, dir), []string{joinKeyFile + " -rw-------"}; !slices.Equal(got, want) {
				t.Errorf("the directory holds %q, want %q", got, want)
			}
			if got := inDir(t, above); len(got) != 1 {
				t.Errorf("beside the directory is %q", got)
			}
		})
	}
}

// A MACHINE THAT HAS SETTINGS ASKS NOBODY, and they stay as they are.
//
// Mutation: don't look.
func TestAMachineWithSettingsAsksNobody(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeFile(t, dir, "crewlet.yaml", "node: {id: here-already}\n")
	c := companyAt(t, says(nodejoin.Answer{Step: nodejoin.Asked}))
	j, _ := joinsCompany(t, c, dir)
	err := j.join(t.Context())
	if err == nil || !strings.Contains(err.Error(), "crewlet run "+filepath.Join(dir, "crewlet.yaml")) {
		t.Errorf("it ended with %v, want how to start what is there", err)
	}
	if asks, _ := c.asked(t); len(asks) != 0 {
		t.Errorf("it asked %d times", len(asks))
	}
	if got := inDir(t, dir); len(got) != 1 {
		t.Errorf("the directory holds %q", got)
	}
}

// WHAT IS PASTED WRONG IS SAID BEFORE ANYTHING IS DONE, and never repeated: it may hold the code, or a password.
func TestALineThatIsPastedWrongIsRefusedAtOnce(t *testing.T) {
	t.Parallel()
	code := nodejoin.CodeOf(nodejoin.NewID(), []byte("the company's key")).Text()
	for name, tc := range map[string]struct {
		args []string
		want string
	}{
		"no code":                    {[]string{joinedAt}, "the code that it shows"},
		"a word too many":            {[]string{joinedAt, code, "twice"}, "the code that it shows"},
		"the two the wrong way":      {[]string{code, joinedAt}, "no address that a dashboard is opened at"},
		"an address without https":   {[]string{"crewlet.example.com", code}, "no address that a dashboard is opened at"},
		"an address with a password": {[]string{"https://jane:" + code + "@crewlet.example.com", code}, "no address that a dashboard is opened at"},
		"an address with a query":    {[]string{joinedAt + "/?code=" + code, code}, "no address that a dashboard is opened at"},
		"half a code":                {[]string{joinedAt, code[:len(code)-3]}, "Settings › Nodes"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			out, errs, err := cliIn(t, noEnviron, append([]string{"join", "-dir", dir}, tc.args...)...)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("it ended with %v, want %q", err, tc.want)
			}
			if all := fmt.Sprint(out, errs, err); strings.Contains(all, code) {
				t.Errorf("it repeats the code:\n%s", all)
			}
			if got := inDir(t, dir); len(got) != 0 {
				t.Errorf("it left %q", got)
			}
		})
	}
}

// ONE TROUBLE IS SAID ONCE, although each broken connection has an address of its own, and another one is said as it comes.
//
// Mutation: compare the whole sentence.
func TestOneTroubleOfAMachineThatJoinsIsSaidOnce(t *testing.T) {
	t.Parallel()
	broken := func(port int) error {
		return fmt.Errorf("reach the node at %s: %w", joinedAt, &net.OpError{Op: "read", Net: "tcp", Source: &net.TCPAddr{Port: port},
			Err: syscall.ECONNRESET})
	}
	if joinTrouble(broken(40001)) != joinTrouble(broken(40002)) {
		t.Errorf("%q and %q count as two", joinTrouble(broken(40001)), joinTrouble(broken(40002)))
	}
	if other := errors.New("it answers 502 Bad Gateway"); joinTrouble(other) == joinTrouble(broken(40001)) {
		t.Error("another trouble counts as the same")
	}
}

// A SERVER JOINS WITH ONE LINE. `crewlet join` with a code that a running node made waits until an administrator lets the machine in, and the file
// that it leaves is all that `crewlet run` needs to be one more server of the company.
func TestAServerJoinsWithOneLine(t *testing.T) {
	// Not parallel, for the drain case's reason.
	client := drainProbeClient(t)
	port, socket := reserveNodeSocket(t)
	base := "http://127.0.0.1:" + strconv.Itoa(port)
	home := brokertest.TempDir(t)
	boot := writeFile(t, home, "crewlet.yaml", fmt.Sprintf(`node: {id: core-1}
store: {path: %q}
stream: {store_dir: %q, store_max_bytes: %d}
secrets: {active_key_id: k1, keys: [{id: k1, material: %q}]}
api:
  host: 127.0.0.1
  port: %d
  external_url: %q
  auth: {admin: serve, tokens: [{id: founder, token: %s, grants: [admin]}]}
`, filepath.Join(home, "crewlet.db"), filepath.Join(home, "stream"), brokertest.StoreMaxBytes, testKeyMaterial(t), port, base, drainProbeToken))
	company := writeFile(t, home, "company.yaml", "name: Acme\nroles:\n  - {name: Founder, handle: founder, kind: human}\n")
	core := startNodeChild(t, "TestAServerJoinsWithOneLine", socket, []string{"-config", boot, "-company", company, "-log-format", "json"})
	eventually(t, "the company's first server to be ready", core.alive, func() bool {
		status, _, _ := askNode(t, client, http.MethodGet, base+"/ready", "")
		return status == http.StatusOK
	})

	status, _, made := askNode(t, client, http.MethodPost, base+"/fleet/joins", drainProbeToken)
	command, _ := made["command"].(string)
	line := strings.Fields(command)
	if status != http.StatusCreated || len(line) != 4 || line[0] != "crewlet" || line[2] != base {
		t.Fatalf("making a code answers %d %v", status, made)
	}
	dir, said, ended := filepath.Join(home, "new server"), &lockedBuffer{}, make(chan error, 1)
	go func() {
		ended <- runIn(invocation{environ: noEnviron}, append(line[1:], "-dir", dir), said, said)
	}()

	// WHO ASKS IS SHOWN WITH THE CHARACTERS THAT THE MACHINE SHOWS, and with an id that it can have.
	asks := func() map[string]any {
		_, _, fleet := askNode(t, client, http.MethodGet, base+"/fleet", drainProbeToken)
		joins, _ := fleet["joins"].([]any)
		if len(joins) != 1 {
			return nil
		}
		join, _ := joins[0].(map[string]any)
		return join
	}
	eventually(t, "the machine to have asked", core.alive, func() bool {
		select {
		case err := <-ended:
			t.Fatalf("the command ended before anybody decided: %v\n%s", err, said)
		default:
		}
		return asks()["step"] == string(nodejoin.Asked)
	})
	join := asks()
	id, _ := join["id"].(string)
	shows, _ := join["characters"].(string)
	eventually(t, "the machine to say how a person knows it", core.alive, func() bool { return shows != "" && strings.Contains(said.String(), shows) })

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, base+"/fleet/joins/"+id+"/approve", strings.NewReader(`{"node": "agents-1"}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+drainProbeToken)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	answer, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("letting the machine in answers %d: %s", resp.StatusCode, answer)
	}
	eventually(t, "the command to end", core.alive, func() bool {
		select {
		case err := <-ended:
			if err != nil {
				t.Fatalf("the command ended with %v\n%s", err, said)
			}
			return true
		default:
			return false
		}
	})

	// AND WITH THAT FILE ALONE IT IS A SERVER OF THE COMPANY'S, over the address that the dashboard is opened at.
	file := filepath.Join(dir, "crewlet.yaml")
	if got, err := config.LoadBootstrap(file, config.EnvOnly()); err != nil || got.Node.ID != "agents-1" ||
		!slices.Equal(got.Stream.Leaf.URLs, []string{base}) {
		t.Fatalf("the settings read %+v (%v), want those of agents-1, which joins at %s", got, err, base)
	}
	_, unused := reserveNodeSocket(t) // It binds the port that its own file names.
	node := startNodeChild(t, "TestAServerJoinsWithOneLine", unused, []string{file, "-log-format", "json"})
	eventually(t, "the new server to be one of the fleet's", node.alive, func() bool {
		_, _, fleet := askNode(t, client, http.MethodGet, base+"/fleet", drainProbeToken)
		nodes, _ := fleet["nodes"].([]any)
		joins, _ := fleet["joins"].([]any)
		there := slices.ContainsFunc(nodes, func(n any) bool { is, _ := n.(map[string]any); return is["id"] == "agents-1" })
		return there && len(joins) == 0
	})
}
