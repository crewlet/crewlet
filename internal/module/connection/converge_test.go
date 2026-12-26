package connection_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/module/call"
	"github.com/crewlet/crewlet/internal/module/connection"
	"github.com/crewlet/crewlet/internal/module/moduletest"
)

// kept is a company's sealed values, and what was written to them.
type kept struct {
	mu      sync.Mutex
	values  variables
	wrote   []string
	flushed int
	fails   error
}

func (k *kept) read(name string) (string, bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.values.read(name)
}

func (k *kept) Value(_ context.Context, name string) (string, bool, error) {
	v, ok := k.read(name)
	return v, ok, k.fails
}

func (k *kept) Create(_ context.Context, name, value string) (bool, error) {
	if _, held := k.read(name); held {
		return false, nil
	}
	return true, k.Record(context.Background(), name, value)
}

func (k *kept) Record(_ context.Context, name, value string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.values[name] = value
	k.wrote = append(k.wrote, name)
	return nil
}

func (k *kept) Flush(context.Context) error {
	k.flushed++
	return nil
}

// look is a connection to the desk, its vendor and what is sealed for it.
type look struct {
	*connection.Connection
	kept  *kept
	pass  connection.Pass
	asked int
}

func newLook(t *testing.T, settings string, sealed variables, h http.HandlerFunc) *look {
	t.Helper()
	l := &look{kept: &kept{values: variables{}}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		l.asked++
		h(w, r)
	}))
	t.Cleanup(srv.Close)
	maps.Copy(l.kept.values, sealed)
	l.kept.values["DESK"] = srv.URL
	l.Connection = connected(t, moduletest.Desk, "integrations:\n  desk: {settings: {"+settings+"}}\nroles:\n  - {name: Ada}\n")
	sender, err := call.New(call.Options{Definition: l.Module, Connection: l.Name, Stored: l.Stored(l.kept.read)})
	if err != nil {
		t.Fatal(err)
	}
	l.pass = connection.Pass{
		Read: l.kept.read, Sender: sender, Seal: l.kept,
		PublicURL: "https://crewlet.example.com", PublicURLKey: "server.public_url", Now: time.Now().UTC(),
	}
	return l
}

// found is each finding as its kind and what it is about.
func (l *look) found(t *testing.T) []string {
	t.Helper()
	findings, err := l.Converge(t.Context(), l.pass)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, f := range findings {
		out = append(out, string(f.Kind)+" "+f.Subject)
		if f.Title == "" || f.Detail == "" || f.Remedy == "" || strings.HasSuffix(f.Remedy, ".") {
			t.Errorf("a finding says %+v", f)
		}
	}
	return out
}

const (
	ready  = `url: "${DESK}", key: "${KEY}"`
	signer = "MODULE_DESK__SIGNING_SECRET"
	team   = "MODULE_DESK__TEAM"
)

var fine = answers(http.StatusOK, `{"team": {"name": "Acme"}}`)

// A CONNECTION THAT WORKS SAYS NOTHING, and keeps what the engine made for it
// and what the vendor's answer brought.
func TestALookKeepsWhatItMakesAndFinds(t *testing.T) {
	t.Parallel()
	l := newLook(t, ready, variables{"KEY": "k"}, fine)
	if got := l.found(t); got != nil {
		t.Errorf("a connection that works says %q", got)
	}
	secret := l.kept.values[signer]
	if len(secret) < 40 || l.kept.values[team] != "Acme" || !slices.Equal(l.kept.wrote, []string{signer, team}) {
		t.Errorf("it kept %q, %d characters and %q", l.kept.wrote, len(secret), l.kept.values[team])
	}
	if l.kept.flushed == 0 {
		t.Error("the engine was not told to read what was kept")
	}

	// THE SECRET A PERSON PASTED AT THE VENDOR IS NEVER ANOTHER ONE, and
	// nothing is written where nothing changed.
	l.kept.wrote, l.kept.flushed = nil, 0
	if got := l.found(t); got != nil || len(l.kept.wrote) != 0 || l.kept.flushed != 0 || l.kept.values[signer] != secret {
		t.Errorf("a second look says %q and wrote %q", got, l.kept.wrote)
	}
}

// THE SIGNING SECRET IS THERE BEFORE THE KEY IS: the vendor's page may want it
// before it shows the key the form asks for.
func TestTheEnginesSecretIsMadeForAnUnfinishedSetup(t *testing.T) {
	t.Parallel()
	l := newLook(t, "", nil, fine)
	if got, want := l.found(t), []string{"credential_missing integrations.desk"}; !slices.Equal(got, want) {
		t.Errorf("it says %q, want %q", got, want)
	}
	if !slices.Equal(l.kept.wrote, []string{signer}) || l.asked != 0 {
		t.Errorf("it kept %q and asked the vendor %d times", l.kept.wrote, l.asked)
	}
	findings, _ := l.Converge(t.Context(), l.pass)
	if len(findings) != 1 || findings[0].Detail != `Acme Desk does not work until it has its "Address" and "API key"` {
		t.Errorf("what is missing is said as %+v", findings)
	}
}

// A LOOK THAT ONLY LOOKS WRITES NOTHING.
func TestCheckNowWritesNothing(t *testing.T) {
	t.Parallel()
	l := newLook(t, ready, variables{"KEY": "k"}, fine)
	l.pass.Seal = nil
	if got := l.found(t); got != nil || l.asked != 1 || len(l.kept.wrote) != 0 {
		t.Errorf("it says %q, asked %d times and wrote %q", got, l.asked, l.kept.wrote)
	}
}

// WHAT A VARIABLE HOLDS IS FIRST SEEN HERE, where the document only named it,
// and no request is made with a wrong one.
func TestAWrongAnswerIsNotSent(t *testing.T) {
	t.Parallel()
	l := newLook(t, ready+`, country: "${COUNTRY}", audit_key: "${GONE}", plan: pro`, variables{"KEY": "k", "COUNTRY": "Germany"}, fine)
	want := []string{"credential_missing integrations.desk", "credential_missing integrations.desk.settings.country"}
	if got := l.found(t); !slices.Equal(got, want) || l.asked != 0 {
		t.Errorf("it says %q and asked %d times, want %q", got, l.asked, want)
	}
}

// NO EVENT ARRIVES WITHOUT AN ADDRESS, and the rest works all the same.
func TestAConnectionWithoutAnAddressSaysSo(t *testing.T) {
	t.Parallel()
	l := newLook(t, ready, variables{"KEY": "k"}, fine)
	l.pass.PublicURL = ""
	if got, want := l.found(t), []string{"ingress_blocked server.public_url"}; !slices.Equal(got, want) || l.asked != 1 {
		t.Errorf("it says %q and asked %d times, want %q", got, l.asked, want)
	}
}

// WHAT THE VENDOR ANSWERS IS A PERSON'S TO REPAIR ONLY WHERE IT SAID NO: one
// that is down or asks to wait is asked again.
func TestWhatALookFinds(t *testing.T) {
	t.Parallel()
	soon := time.Now().UTC().AddDate(0, 0, 2)
	for name, tc := range map[string]struct {
		h    http.HandlerFunc
		want []string
		fail bool
	}{
		"refused":   {answers(http.StatusUnauthorized, `{"error": "No such key."}`), []string{"credential_rejected integrations.desk"}, false},
		"forbidden": {answers(http.StatusForbidden, `{}`), []string{"credential_rejected integrations.desk"}, false},
		"unknown":   {answers(http.StatusNotFound, `{}`), []string{"credential_rejected integrations.desk"}, false},
		"ends soon": {
			answers(http.StatusOK, fmt.Sprintf(`{"team": {"name": "Acme"}, "key": {"ends_at": %d}}`, soon.Unix())),
			[]string{"credential_expiring integrations.desk"}, false,
		},
		"down": {answers(http.StatusBadGateway, ``), nil, true},
		"busy": {func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Retry-After", "3600")
			w.WriteHeader(http.StatusTooManyRequests)
		}, nil, true},
		// An answer without what the module keeps is no answer to its check.
		"another answer": {answers(http.StatusOK, `{}`), nil, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l := newLook(t, ready, variables{"KEY": "sk-secret"}, tc.h)
			if !tc.fail {
				if got := l.found(t); !slices.Equal(got, tc.want) {
					t.Errorf("it says %q, want %q", got, tc.want)
				}
			}
			findings, err := l.Converge(t.Context(), l.pass)
			if (err != nil) != tc.fail {
				t.Errorf("it failed with %v", err)
			}
			if said := fmt.Sprintf("%+v %v", findings, err); strings.Contains(said, "sk-secret") {
				t.Errorf("it says the key: %s", said)
			}
		})
	}
}

// A STORE THAT DOES NOT ANSWER IS NOT AN EMPTY ONE: a second secret made then
// would break what the first one signs.
func TestNoSecretIsMadeWhileTheStoreIsSilent(t *testing.T) {
	t.Parallel()
	l := newLook(t, ready, variables{"KEY": "k"}, fine)
	l.kept.fails = errors.New("the store does not answer")
	if _, err := l.Converge(t.Context(), l.pass); !errors.Is(err, l.kept.fails) {
		t.Errorf("it answered %v", err)
	}
	if len(l.kept.wrote) != 0 {
		t.Errorf("it wrote %q", l.kept.wrote)
	}
}

// AN INSTALLED MODULE NOBODY CONNECTED has nothing to look at.
func TestNothingIsMadeForAModuleNobodyConnected(t *testing.T) {
	t.Parallel()
	c := connected(t, moduletest.Desk, "")
	k := &kept{values: variables{}}
	if _, err := c.Converge(t.Context(), connection.Pass{Read: k.read, Seal: k}); !errors.Is(err, integration.ErrNotConfigured) {
		t.Errorf("it answered %v", err)
	}
	if len(k.wrote) != 0 {
		t.Errorf("it wrote %q", k.wrote)
	}
}
