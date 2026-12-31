// Package authtest is somebody signed in at a surface's own tests, let in by the real guard
// until the test signs them out or nobody can tell any more. What a surface still does for them
// after that is its own to get right ([auth.StillIn]), so it is seen there and nowhere else.
package authtest

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iam/session"
	"github.com/crewlet/crewlet/internal/runtoken"
)

// Person is an administrator in a browser of theirs.
type Person struct {
	guard  *auth.Guard
	cookie string
	proved fleettime.Proved

	out, unread atomic.Bool
}

// address is the API's, which a browser sends its changes from.
const address = "http://127.0.0.1:8000"

// SignIn signs somebody in who has just proved who they are.
func SignIn(t *testing.T) *Person {
	t.Helper()
	clock := fleettime.New(nil, nil)
	signer, err := session.New(session.Options{Clock: clock, Material: runtoken.Material{ActiveID: "k1",
		Keys: []runtoken.KeyMaterial{{ID: "k1", Material: "the key material of a surface's own tests"}}}})
	if err != nil {
		t.Fatalf("build a signer: %v", err)
	}
	cookie, err := signer.Mint(session.Mint{Lineage: uuid.Must(uuid.NewV7()), Person: uuid.NewString(), Epoch: 1, Generation: 1,
		StartPosition: 1, SignedInAt: clock.Started(), AbsoluteExpiresAt: clock.DeadlineIn(time.Hour)})
	if err != nil {
		t.Fatalf("sign a session: %v", err)
	}
	p := &Person{cookie: cookie, proved: clock.Proved()}
	boot := config.DefaultBootstrap()
	boot.API.Auth.Admin, boot.API.ExternalURL = iam.AdminServe, address
	arm, err := auth.NewSessions(auth.SessionsDeps{Signer: signer, Directory: rows{p}, Applier: rows{p}, Chart: rows{p},
		External: boot.API.ExternalBase()})
	if err != nil {
		t.Fatalf("build the session arm: %v", err)
	}
	p.guard = auth.New(&boot, clock).WithSessions(arm)
	return p
}

// SignOut ends their session, as the record of a sign-out does.
func (p *Person) SignOut() { p.out.Store(true) }

// LoseSight has nobody able to tell from here on whether they are signed in.
func (p *Person) LoseSight() { p.unread.Store(true) }

// Through is next behind the guard, where every request comes from their browser.
func (p *Person) Through(next http.Handler) http.Handler {
	guarded := p.guard.Middleware(next)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r = r.Clone(r.Context())
		r.AddCookie(&http.Cookie{Name: session.CookieBaseName, Value: p.cookie})
		r.Header.Set("Origin", address)
		guarded.ServeHTTP(w, r)
	})
}

// rows is the identity rows, and the company, as they are of its one person.
type rows struct{ of *Person }

func (r rows) Resolve(ctx context.Context, _, _ string) (session.Identity, error) {
	switch {
	case ctx.Err() != nil:
		return session.Identity{}, ctx.Err()
	case r.of.unread.Load():
		return session.Identity{}, errors.New("the rows can't be read")
	}
	return session.Identity{Applied: 1, Generation: 1,
		Session: session.LineageRow{Found: true, Epoch: 1, Ended: r.of.out.Load(), ProvedAt: r.of.proved},
		Person: session.PersonRow{Found: true, Epoch: 1, Stage: iam.StageActive, Login: "dana.founder",
			Grants: []iam.Grant{iam.GrantAdmin}}}, nil
}

func (rows) AwaitApplied(context.Context, uint64) error { return nil }

func (rows) Seat(context.Context, string) (session.Seat, bool, error) {
	return session.Seat{}, false, nil
}
