package nodejoin

import (
	"crypto/rand"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// AskPath is where a machine asks, followed by its code's id.
const AskPath = "/fleet/join/"

// AskEvery is how long a machine waits before it asks again, as the device sign-ins of RFC 8628 do.
const AskEvery = 5 * time.Second

// MaxAskBytes is the most that a request's body may take, and MaxAnswerBytes an answer's, which leaves room for
// [MaxBesideBytes] in base64, twice: in the settings, and around them once they are sealed.
const (
	MaxAskBytes    = 8 << 10
	MaxAnswerBytes = 2 << 20
)

// MaxBesideBytes is the most that [Settings.Beside] may hold together. All the public authorities that a system trusts
// take a quarter of it.
const MaxBesideBytes = 1 << 20

// Step is how far a join has come.
type Step string

const (
	// Open is that the code was made and no machine has asked with it.
	Open Step = "open"
	// Asked is that one did, and waits for somebody's decision.
	Asked Step = "asked"
	// Approved is that it may have its settings, and hasn't come for them yet.
	Approved Step = "approved"
	// Given is that it was sent them, THE COMPANY'S KEYS AMONG THEM, which nothing takes back.
	Given Step = "given"
	// Refused is that it may not.
	Refused Step = "refused"
)

// Steps is the closed set, in order.
var Steps = []Step{Open, Asked, Approved, Given, Refused}

// Valid reports whether s is one of [Steps].
func (s Step) Valid() bool { return slices.Contains(Steps, s) }

// Ask is what a machine says with its code, again and again until somebody has decided.
type Ask struct {
	// Key is the public half of its key, which makes it the same machine whenever it asks.
	Key []byte `json:"key"`

	// Nonce makes each request another one, so that no answer to an earlier one passes for this one's.
	Nonce string `json:"nonce"`

	Machine Machine `json:"machine"`
	Wants   Wants   `json:"wants"`
}

// Machine is what a machine says of itself, for the person who decides. NOTHING CHECKS IT.
type Machine struct {
	// Name is what it calls itself.
	Name string `json:"name" untrusted:"name"`

	// System and Arch are what it runs on, as Go names them ("linux", "arm64").
	System string `json:"system" untrusted:"name"`
	Arch   string `json:"arch" untrusted:"name"`

	// Cores is how many processors it may use and Memory how many bytes of memory, each zero where it couldn't tell.
	Cores  int    `json:"cores"`
	Memory uint64 `json:"memory"`

	// Version is that of Crewlet there.
	Version string `json:"version" untrusted:"name"`
}

// Wants is what its settings are written for.
type Wants struct {
	// Address is where it reached the company.
	Address string `json:"address"`

	// Dir is the directory it keeps its files in.
	Dir string `json:"dir"`

	// Port is one that is free on its own loopback.
	Port int `json:"port"`
}

// Answer is what a machine is told.
type Answer struct {
	Step Step `json:"step"`

	// Node is the id that it goes by from now on, and Sealed its [Settings] for its key alone ([Seal]). Both
	// come with [Given], and with nothing else.
	Node   string `json:"node,omitempty"`
	Sealed []byte `json:"sealed,omitempty"`
}

// SettingsMark is the first line of every [Settings.File], by which the file of a node that joined is told from any other.
const SettingsMark = "# What Crewlet goes by on this server, as the company gave it when the server joined."

// Settings is what makes a machine a node.
type Settings struct {
	// File is the text of its settings file.
	File string `json:"file"`

	// Beside is what the files hold that it names, by their name in the same directory.
	Beside map[string][]byte `json:"beside,omitempty"`
}

// NewNonce makes an [Ask.Nonce].
func NewNonce() string { return rand.Text() }

const (
	// MaxNameBytes is the longest name of a machine, which is the longest that DNS has.
	MaxNameBytes = 253
	// MaxWordBytes is the longest word for its system, its architecture or its version of Crewlet.
	MaxWordBytes = 64
	// MaxDirBytes is the longest [Wants.Dir].
	MaxDirBytes = 1 << 10
	// MaxAddressBytes is the longest [Wants.Address].
	MaxAddressBytes = 1 << 10
)

// ErrNoAsk refuses a request that [Ask.Validate] refuses.
var ErrNoAsk = errors.New("nodejoin: this is no request to join")

// Validate refuses a request that no machine's `crewlet join` sends.
func (a Ask) Validate() error {
	if err := ValidPublic(a.Key); err != nil {
		return fmt.Errorf("%w: %w", ErrNoAsk, err)
	}
	if a.Nonce == "" || !shown(a.Nonce, MaxWordBytes) {
		return fmt.Errorf("%w: its nonce is no word of at most %d bytes", ErrNoAsk, MaxWordBytes)
	}
	if err := a.Machine.Validate(); err != nil {
		return err
	}
	switch w := a.Wants; {
	case w.Address == "" || !shown(w.Address, MaxAddressBytes):
		return fmt.Errorf("%w: the address it joins at is no text of at most %d bytes", ErrNoAsk, MaxAddressBytes)
	case !path.IsAbs(w.Dir) || path.Clean(w.Dir) != w.Dir || !shown(w.Dir, MaxDirBytes):
		return fmt.Errorf("%w: the directory it keeps its files in is no whole path of at most %d bytes", ErrNoAsk, MaxDirBytes)
	case w.Port < 1 || w.Port > 65535:
		return fmt.Errorf("%w: %d is no port", ErrNoAsk, w.Port)
	}
	return nil
}

// Validate refuses what can't be shown to a person, or takes too much.
func (m Machine) Validate() error {
	for _, word := range []struct {
		what, said string
		most       int
	}{{"name", m.Name, MaxNameBytes}, {"system", m.System, MaxWordBytes}, {"architecture", m.Arch, MaxWordBytes},
		{"version", m.Version, MaxWordBytes}} {
		if word.said == "" || !shown(word.said, word.most) {
			return fmt.Errorf("%w: the machine's %s is no text of at most %d bytes", ErrNoAsk, word.what, word.most)
		}
	}
	if m.Cores < 0 {
		return fmt.Errorf("%w: a machine has no %d cores", ErrNoAsk, m.Cores)
	}
	return nil
}

// Shown is s as a [Machine] may say it: without what a terminal or a page would act on, and cut to most bytes.
func Shown(s string, most int) string {
	s = strings.Map(func(r rune) rune {
		if r == utf8.RuneError || !unicode.IsPrint(r) {
			return -1
		}
		return r
	}, s)
	for len(s) > most {
		_, size := utf8.DecodeLastRuneInString(s)
		s = s[:len(s)-size]
	}
	return s
}

func shown(s string, most int) bool { return Shown(s, most) == s }

// IDFor is a node's id made of a machine's name without its domain: its letters, digits, dashes and underscores,
// and "node" where it has none. What is taken is the caller's to know.
func IDFor(name string) string {
	name, _, _ = strings.Cut(name, ".") // the host's own name, without its domain
	id := strings.Trim(strings.Map(func(r rune) rune {
		switch {
		case r < utf8.RuneSelf && (unicode.IsLetter(r) || unicode.IsDigit(r)) || r == '_':
			return unicode.ToLower(r)
		default:
			return '-'
		}
	}, name), "-_")
	for strings.Contains(id, "--") {
		id = strings.ReplaceAll(id, "--", "-")
	}
	if len(id) > maxIDBytes {
		id = strings.TrimRight(id[:maxIDBytes], "-_")
	}
	if id == "" {
		return "node"
	}
	return id
}

// maxIDBytes leaves room for a number behind the name, in an id's 64 bytes.
const maxIDBytes = 56
