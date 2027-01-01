package engine

import (
	"context"
	"crypto"
	"crypto/rsa"
	"errors"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/email/mailout"
	"github.com/crewlet/crewlet/internal/emaildomain"
	"github.com/crewlet/crewlet/internal/fleetsecrets"
	"github.com/crewlet/crewlet/internal/secrets"
)

// signingNode is a node over a fleet's store ([keyNode]) that runs a company with that mail
// domain, whose email is off.
func signingNode(t *testing.T, id string, fleet coord.Fleet, backend coord.Backend, domain string) *Engine {
	t.Helper()
	e := keyNode(t, id, fleet, backend)
	e.epoch.current.Store(withMailDomain(domain))
	return e
}

func withMailDomain(domain string) *Company {
	return &Company{Config: &config.Company{Name: "Acme", Email: config.Email{Domain: config.DomainName(domain)}}}
}

// storedEmailKey is the key in the fleet's store, nil where there is none.
func storedEmailKey(t *testing.T, e *Engine) crypto.Signer {
	t.Helper()
	text, err := fleetsecrets.New(e.backends.Fleet, e.cipher).Estate().Get(t.Context(), emailKeyName)
	if errors.Is(err, secrets.ErrNotFound) {
		return nil
	}
	if err != nil {
		t.Fatalf("read the stored key: %v", err)
	}
	key, err := mailout.ParseKey(text)
	if err != nil {
		t.Fatalf("what is stored is no key: %v", err)
	}
	return key
}

// same is whether two keys are one, none included.
func same(a, b crypto.Signer) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.(*rsa.PrivateKey).Equal(b)
}

// TWO SERVERS THAT START TOGETHER SIGN WITH ONE KEY, since the domain's DNS names one: a
// server that kept the one it had made itself would have every email of its own refused.
// So it is too where nothing keeps the two apart while they make it.
//
// Mutation: keep the key this node made, or store it with a put.
func TestTwoServersMakeOneKey(t *testing.T) {
	t.Parallel()
	for name, backend := range map[string]coord.Backend{"one after the other": coordmem.New(), "both at once": nil} {
		fleet := newRacingFleet()
		fleet.raced = emailKeyName
		nodes := []*Engine{
			signingNode(t, "node-a", fleet, backend, "agents.example.com"),
			signingNode(t, "node-b", fleet, backend, "agents.example.com"),
		}
		var both sync.WaitGroup
		for _, node := range nodes {
			both.Go(func() {
				if err := node.keepEmailKey(t.Context()); err != nil {
					t.Errorf("%s, %s: %v", name, node.id, err)
				}
			})
		}
		both.Wait()
		stored := storedEmailKey(t, nodes[0])
		for _, node := range nodes {
			if key := node.emailKey(); key == nil || !same(key, stored) {
				t.Errorf("%s, %s signs with another key than the company's", name, node.id)
			}
		}
	}
}

// THE KEY IS THERE BEFORE EMAIL IS TURNED ON, since the domain has to publish it first: a
// revision that names a mail domain has it made at once, and one key serves the company
// from then on, whatever domain it names later. A company that names none has none.
//
// Mutation: ask for the switch, make a key for every company, or read it anew each time.
func TestTheSigningKeyIsMadeWithTheMailDomain(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := signingNode(t, "node-a", coordmem.NewFleet(), coordmem.New(), "")
		e.startEmail(t.Context())
		defer e.stopEmail()
		time.Sleep(10 * time.Minute)
		synctest.Wait()
		if e.emailKey() != nil || storedEmailKey(t, e) != nil {
			t.Error("a company without a mail domain has a key to sign emails with")
		}
		apply := func(domain string) crypto.Signer {
			e.epoch.current.Store(withMailDomain(domain))
			e.kickEmail()
			synctest.Wait()
			return e.emailKey()
		}
		made := apply("agents.example.com")
		if made == nil || !same(made, storedEmailKey(t, e)) {
			t.Fatal("a mail domain was named, email is off, and there is no key to publish")
		}
		time.Sleep(10 * time.Minute)
		synctest.Wait()
		if e.emailKey() != made { // the signer itself, since a second read makes another one
			t.Error("the node reads the key again while it holds it")
		}
		for _, domain := range []string{"", "agents.example.net"} {
			if !same(apply(domain), made) || !same(storedEmailKey(t, e), made) {
				t.Errorf("with the mail domain %q the company has another key", domain)
			}
		}
		again := signingNode(t, "node-a", e.backends.Fleet, e.backends.Coord, "agents.example.com")
		if err := again.keepEmailKey(t.Context()); err != nil || !same(again.emailKey(), made) {
			t.Errorf("after a restart the node signs with another key, %v", err)
		}
	})
}

// awayFleet is a fleet store whose secrets nobody can read.
type awayFleet struct{ sharedFleet }

func (awayFleet) Secret(context.Context, string) (coord.SecretRecord, bool, error) {
	return coord.SecretRecord{}, false, errors.New("the store is away")
}

// WHAT CAN'T BE READ IS NOT REPLACED: neither a store that doesn't answer nor something in
// it that is no key has a new one made over it, and the error shows nothing of what is there.
//
// Mutation: make a key where the read failed, or where what was read is none.
func TestAKeyThatCantBeReadIsNotReplaced(t *testing.T) {
	t.Parallel()
	fleet := coordmem.NewFleet()
	away := signingNode(t, "node-a", awayFleet{fleet}, coordmem.New(), "agents.example.com")
	if err := away.keepEmailKey(t.Context()); err == nil || away.emailKey() != nil {
		t.Errorf("with the store away the node has a key, %v", err)
	}
	e := signingNode(t, "node-a", fleet, coordmem.New(), "agents.example.com")
	if storedEmailKey(t, e) != nil {
		t.Error("a key was made while nobody could say whether there is one")
	}
	const broken = "hunter2-hunter2"
	estate := fleetsecrets.New(fleet, e.cipher).Estate()
	if _, err := estate.Create(t.Context(), emailKeyName, broken, secrets.Author{Name: "node-a", Kind: "system"},
		secrets.SourceIAM, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	err := e.keepEmailKey(t.Context())
	if err == nil || e.emailKey() != nil || !strings.Contains(err.Error(), emailKeyName) || strings.Contains(err.Error(), broken) {
		t.Errorf("with something there that is no key the node says %v", err)
	}
	if got, err := estate.Get(t.Context(), emailKeyName); err != nil || got != broken {
		t.Errorf("what was there is replaced by %d bytes, %v", len(got), err)
	}
}

// A STORE THAT DOESN'T ANSWER IS NOT ONE WITHOUT THE KEYS OF THE COMPANY'S EMAILS: its book takes a
// company without them for one that never had an email, and an agent that asks for its address at a site
// is told to come back.
//
// Mutation: have Engine.emailKeys say ErrNoKeys of every key that it didn't get.
func TestAStoreThatIsAwayIsNoCompanyWithoutKeys(t *testing.T) {
	t.Parallel()
	fleet := coordmem.NewFleet()
	for name, c := range map[string]struct {
		fleet coord.Fleet
		none  bool
	}{"a store that is away": {awayFleet{fleet}, false}, "a store without them": {fleet, true}} {
		e := keyNode(t, "node-a", c.fleet, coordmem.New())
		keys, err := e.emailKeys(t.Context())
		if keys != nil || err == nil || errors.Is(err, emaildomain.ErrNoKeys) != c.none {
			t.Errorf("%s: the node has keys: %t, and says %v; want that there are none: %t", name, keys != nil, err, c.none)
		}
		e.epoch.current.Store(seatedEmailCompany(t, listedDoc))
		address, _, err := e.signUpAddress(t.Context(), "maya", "tool.example.com")
		if address != "" || err == nil || errors.Is(err, emaildomain.ErrNoKeys) != c.none {
			t.Errorf("%s: an agent's address is %q, and the node says %v; want that there are no keys: %t", name, address, err, c.none)
		}
	}
}
