package harness

import (
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
	"github.com/crewlet/crewlet/internal/redact"
)

// broughtDir is where a call keeps the files that its box is brought, under its own
// directory.
const broughtDir = ".crewlet-brought"

// maxBrought bounds one such file: every certificate that a system trusts is a quarter
// of a megabyte, and a cloud's key a few kilobytes.
const maxBrought = 4 << 20

// certificateFiles are the variables that name the certificates a program trusts. The
// engine's own are a box's too: a company's own proxy signs for every address with its.
var certificateFiles = []string{"SSL_CERT_FILE", "REQUESTS_CA_BUNDLE", "CURL_CA_BUNDLE", "NODE_EXTRA_CA_CERTS"}

// bring lays a copy of each file of this machine's that env names among what the box is
// given, and has env name the copy: a cloud's key file signs a harness in, and a box has
// none of this machine's disk.
func (b *boxedRun) bring(env map[string]string) error {
	for _, name := range certificateFiles {
		if at := os.Getenv(name); env[name] == "" && namesFile(at) {
			env[name] = at
		}
	}
	dir := filepath.Join(b.checkout.Work, broughtDir)
	for _, name := range slices.Sorted(maps.Keys(env)) {
		at := env[name]
		if !namesFile(at) || within(b.checkout.dir(), at) {
			continue
		}
		content, err := os.ReadFile(at) //nolint:gosec // a file that the entry's own environment names
		if err == nil {
			err = os.MkdirAll(dir, 0o700)
		}
		if err == nil {
			err = os.WriteFile(filepath.Join(dir, name), content, 0o600)
		}
		if err != nil {
			return fmt.Errorf("bringing the box the file that %s names: %w", name, err)
		}
		env[name] = filepath.Join(dir, name)
		if !slices.Contains(certificateFiles, name) {
			b.handed.add(string(content))
		}
	}
	return nil
}

// namesFile reports whether value is the path of a file of this machine's that a box can
// be brought: no program, which is this machine's alone.
func namesFile(value string) bool {
	if !filepath.IsAbs(value) {
		return false
	}
	info, err := os.Stat(value)
	return err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 == 0 && info.Size() <= maxBrought
}

// namesAnyFile reports whether a variable of env names one.
func namesAnyFile(env map[string]string) bool {
	return slices.ContainsFunc(slices.Collect(maps.Values(env)), namesFile)
}

// credentialsOf is what env signs the harness in with, or anything else by: the values of
// the variables that say so, and the passwords of its addresses.
func credentialsOf(p *harnessprofile.Profile, env map[string]string) []string {
	var out []string
	for name, value := range env {
		out = append(out, redact.URLSecrets(value)...)
		out = append(out, harnessprofile.GitValueSecrets(env, name)...)
		if !p.IsSignIn(name) && !harnessprofile.CarriesCredential(env, name) {
			continue
		}
		out = append(out, value)
		for line := range strings.Lines(value) {
			// Headers, one a line, whose names are no secret.
			if _, said, found := strings.Cut(line, ": "); found {
				out = append(out, redact.HeaderSecrets(strings.TrimSpace(said))...)
			}
		}
	}
	return out
}

// withheld stands where a box's words held something that it was given.
const withheld = "[withheld]"

// minHanded is the shortest value looked for: a credential that anybody issues is far
// longer, and a shorter one (a switch's "1") would garble the words around it.
const minHanded = 8

// handed is what a box was given to sign in with, taken out of the words that come back.
// Its model can print them, as any command of its can, and what it says is read by whoever
// asked. A VALUE THAT IT WRITES IN ANOTHER FORM PASSES: what holds the credentials in is
// the box, and this only keeps them off the page.
type handed struct {
	mu     sync.Mutex
	values []string
	known  *redact.Known
}

// add takes values, each whole, by the strings of the document it may be and by its lines.
func (h *handed) add(values ...string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, value := range values {
		h.values = append(h.values, redact.HandedValue(value)...)
	}
	h.values = append(h.values, redact.Lines(h.values)...)
	slices.Sort(h.values)
	h.values = slices.DeleteFunc(slices.Compact(h.values), func(v string) bool { return len(strings.TrimSpace(v)) < minHanded })
	h.known = redact.NewKnown(h.values, math.MaxInt)
}

func (h *handed) finder() *redact.Known {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.known == nil {
		h.known = redact.NewKnown(nil, 0)
	}
	return h.known
}

// withheld is text without them.
func (h *handed) withheld(text string) string { return h.finder().Replace(text, withheld) }

// lines is read, told each line without them. Nil stays nil.
func (h *handed) lines(read func(string)) func(string) {
	if read == nil {
		return nil
	}
	return func(line string) { read(h.withheld(line)) }
}

// liveProse is a run's prose on its way to whoever watches it being written: the end of
// it that may be the beginning of a credential waits for what follows.
type liveProse struct {
	handed *handed
	send   func(llm.Delta)

	mu   sync.Mutex
	held llm.Delta
}

func (l *liveProse) delta(d llm.Delta) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if d.Request != l.held.Request {
		l.flushLocked()
	}
	text := l.handed.withheld(l.held.Content + d.Content)
	settled := len(text) - l.handed.finder().Begun(text)
	l.held = llm.Delta{Request: d.Request, Content: text[settled:]}
	if d.Content = text[:settled]; d.Content != "" {
		l.send(d)
	}
}

// flush sends what still waits, once nothing follows.
func (l *liveProse) flush() {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.flushLocked()
}

func (l *liveProse) flushLocked() {
	if l.held.Content != "" {
		l.send(l.held)
	}
	l.held = llm.Delta{}
}
