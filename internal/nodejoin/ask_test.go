package nodejoin_test

import (
	"errors"
	"math"
	"regexp"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/nodejoin"
)

func asks(t *testing.T) nodejoin.Ask {
	t.Helper()
	return nodejoin.Ask{Key: newKey(t).Public(), Nonce: nodejoin.NewNonce(),
		Machine: nodejoin.Machine{Name: "build-box.example.com", System: "linux", Arch: "arm64", Cores: 8,
			Memory: 32 << 30, Version: "v0.2.0"},
		Wants: nodejoin.Wants{Address: "https://crewlet.example.com", Dir: "/home/ada/.crewlet", Port: 8000}}
}

// NOTHING A MACHINE SAYS REACHES A PERSON, OR THE FLEET'S RECORD, AS MORE THAN A SHORT WORD: whoever holds a
// code says what they like, before anybody has said yes.
//
// Mutation: leave any one of the checks out.
func TestWhatNoMachineSaysIsRefused(t *testing.T) {
	t.Parallel()
	if err := asks(t).Validate(); err != nil {
		t.Fatalf("a machine's own request is refused: %v", err)
	}
	long := func(n int) string { return strings.Repeat("n", n+1) }
	for what, spoil := range map[string]func(a *nodejoin.Ask){
		"no key":                     func(a *nodejoin.Ask) { a.Key = nil },
		"no nonce":                   func(a *nodejoin.Ask) { a.Nonce = "" },
		"a nonce too long":           func(a *nodejoin.Ask) { a.Nonce = long(nodejoin.MaxWordBytes) },
		"no name":                    func(a *nodejoin.Ask) { a.Machine.Name = "" },
		"a name too long":            func(a *nodejoin.Ask) { a.Machine.Name = long(nodejoin.MaxNameBytes) },
		"a name that is a command":   func(a *nodejoin.Ask) { a.Machine.Name = "box\x1b[2J" },
		"a name of two lines":        func(a *nodejoin.Ask) { a.Machine.Name = "box\nApproved by Ada" },
		"a name that is no text":     func(a *nodejoin.Ask) { a.Machine.Name = "box\xff" },
		"a name read backwards":      func(a *nodejoin.Ask) { a.Machine.Name = "box\u202exob" },
		"no system":                  func(a *nodejoin.Ask) { a.Machine.System = "" },
		"no architecture":            func(a *nodejoin.Ask) { a.Machine.Arch = "" },
		"no version":                 func(a *nodejoin.Ask) { a.Machine.Version = "" },
		"fewer than no cores":        func(a *nodejoin.Ask) { a.Machine.Cores = -1 },
		"no address":                 func(a *nodejoin.Ask) { a.Wants.Address = "" },
		"an address too long":        func(a *nodejoin.Ask) { a.Wants.Address = long(nodejoin.MaxAddressBytes) },
		"a directory of who knows":   func(a *nodejoin.Ask) { a.Wants.Dir = "crewlet" },
		"a directory and back":       func(a *nodejoin.Ask) { a.Wants.Dir = "/home/ada/../../etc" },
		"a directory too long":       func(a *nodejoin.Ask) { a.Wants.Dir = "/" + long(nodejoin.MaxDirBytes) },
		"a directory of two lines":   func(a *nodejoin.Ask) { a.Wants.Dir = "/home/ada\napi: {}" },
		"no port":                    func(a *nodejoin.Ask) { a.Wants.Port = 0 },
		"a port that no machine has": func(a *nodejoin.Ask) { a.Wants.Port = math.MaxUint16 + 1 },
	} {
		bad := asks(t)
		spoil(&bad)
		if err := bad.Validate(); !errors.Is(err, nodejoin.ErrNoAsk) {
			t.Errorf("%s: %v, want it refused", what, err)
		}
	}
}

// A MACHINE'S OWN NAME IS SAID SO THAT IT IS TAKEN: whatever its owner called it, `crewlet join` cuts it to what
// [nodejoin.Machine.Validate] lets through, and never in the middle of a letter.
func TestAMachinesNameIsSaidAsItIsTaken(t *testing.T) {
	t.Parallel()
	for said, want := range map[string]string{
		"build-box":              "build-box",
		"Ada’s box":              "Ada’s box",
		"box\x1b[2J\r\n":         "box[2J",
		"b\xffox":                "box",
		strings.Repeat("ö", 200): strings.Repeat("ö", 126),
	} {
		if got := nodejoin.Shown(said, nodejoin.MaxNameBytes); got != want {
			t.Errorf("%q is said as %q, want %q", said, got, want)
		}
		a := asks(t)
		a.Machine.Name = nodejoin.Shown(said, nodejoin.MaxNameBytes)
		if err := a.Validate(); err != nil {
			t.Errorf("%q, said as it is to be, is refused: %v", said, err)
		}
	}
}

// THE ID THAT A MACHINE IS PROPOSED IS ONE A NODE MAY HAVE, with room behind it for the number that tells two
// of a name apart.
func TestANodesIDIsMadeOfItsMachinesName(t *testing.T) {
	t.Parallel()
	ids := regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	for name, want := range map[string]string{
		"build-box":                      "build-box",
		"Build-Box.example.com":          "build-box",
		"Ada’s box":                      "ada-s-box",
		"Ada's (old) box":                "ada-s-old-box",
		"_hidden_":                       "hidden",
		"箱":                              "node",
		"":                               "node",
		"-.-":                            "node",
		strings.Repeat("n", 300):         strings.Repeat("n", 56),
		strings.Repeat("n", 55) + "-box": strings.Repeat("n", 55),
	} {
		got := nodejoin.IDFor(name)
		if got != want || !ids.MatchString(got+"-1234567") {
			t.Errorf("%q gives %q, want %q", name, got, want)
		}
	}
}

// Mutation: take whatever is written as a step.
func TestAStepIsOneOfFive(t *testing.T) {
	t.Parallel()
	for _, s := range nodejoin.Steps {
		if !s.Valid() {
			t.Errorf("%q is no step", s)
		}
	}
	if s := nodejoin.Step("taken"); s.Valid() {
		t.Errorf("%q is a step", s)
	}
}
