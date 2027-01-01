package mcpbridge

import (
	"context"
	"crypto/hmac"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/httpjson"
)

// WHERE NO [BaseURLVar] SAYS WHERE A BOX REACHES THE BRIDGE, the fleet's own address is tried
// ([Options.FleetURL]). It may be right for every machine, as a proxy's name is, or for one alone, as the
// gateway of a container runtime is on the host that binds it, and something else may answer there. So a
// node asks first, and sends a box only where this fleet's bridge has answered ([Bridge.TryFleet]). It asks
// from its host: whether a container gets there too is the engine's to try. An address that the variable
// names is never asked: a box may know a name that its host doesn't, such as its runtime's for the host.

// ReachPattern is the mux pattern of the route that is asked, under the bridge's own prefix as [HoldPattern] is.
const ReachPattern = PathPrefix + "{token}/reach"

const (
	// reachSubject opens the subject of a token that asks. It names no run, so no other route takes one.
	reachSubject = "reach"

	// reachTTL is how long one lives: an ask takes seconds.
	reachTTL = time.Minute

	// reachLabel is what the answer's proof is derived for ([runtoken.Signer.DeriveFor]).
	reachLabel = "reach"

	// reachAnswerBody bounds what is read of an answer, which may be anybody's.
	reachAnswerBody = 4 << 10
)

// reachAnswer is the bridge's answer: a proof that whoever gave it holds the fleet's keys, which neither
// another company's engine has nor a page that says yes to everything.
type reachAnswer struct {
	Proof string `json:"proof"`
}

// ReachHandler serves the route ([ReachPattern]). Any node answers it, whatever seats it holds.
func (b *Bridge) ReachHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := r.PathValue("token")
		if subject, _, _ := strings.Cut(b.signer.Validate(token), subjectSep); subject != reachSubject {
			b.refuse(w, r, forged)
			return
		}
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			httpjson.Fail(w, http.StatusMethodNotAllowed, httpjson.CodeMethodNotAllowed)
			return
		}
		httpjson.Write(w, http.StatusOK,
			reachAnswer{Proof: hex.EncodeToString(b.signer.DeriveFor(token, reachLabel))})
	})
}

// fleetAsked is what asking for this fleet's bridge at its own address last gave: nil where it answered.
type fleetAsked struct{ err error }

// TryFleet asks for this fleet's bridge at the fleet's own address, and once it has answered there a box that
// no other address serves dials it ([Bridge.Reaches]). Nil where it has, and for a bridge that knows of no such
// address; any other is why not, as [Bridge.Unanswered] keeps it.
//
// WHAT ANSWERED ONCE STAYS THE ADDRESS and is asked no more: that it is this fleet's is settled, and one that
// is down later is down for every box alike, as one that the variable names may be.
func (b *Bridge) TryFleet(ctx context.Context, client *http.Client) error {
	if b == nil || b.own == "" || b.Fleet() != "" {
		return nil
	}
	err := b.ask(ctx, client, b.own)
	for said := (&fleetAsked{err: err}); ; {
		last := b.asked.Load()
		if last != nil && last.err == nil {
			return nil // Another ask was answered beside this one.
		}
		if b.asked.CompareAndSwap(last, said) {
			break
		}
	}
	if err == nil {
		log.InfoContext(ctx, "fleet_address_answered", "url", b.own,
			"detail", "this node's boxes dial the fleet's own address where "+BaseURLVar+" names none")
	}
	return err
}

// Fleet is the fleet's own address once this fleet's bridge has answered there, "" until then.
func (b *Bridge) Fleet() string {
	if b == nil {
		return ""
	}
	if last := b.asked.Load(); last == nil || last.err != nil {
		return ""
	}
	return b.own
}

// Unanswered is why [Bridge.Fleet] is empty where there is an address to ask, and nil otherwise.
func (b *Bridge) Unanswered() error {
	if b == nil || b.own == "" {
		return nil
	}
	if last := b.asked.Load(); last != nil {
		return last.err
	}
	return ErrNotAsked
}

// ErrNotAsked is that nobody has asked yet whether this fleet's bridge answers at the fleet's own address.
var ErrNotAsked = errors.New("this node has not asked yet whether the fleet's own address leads to its tool bridge")

// ask asks at base, as a box would dial it, and holds the answer to its proof.
func (b *Bridge) ask(ctx context.Context, client *http.Client, base string) error {
	token, err := b.signer.Mint(reachSubject+subjectSep+uuid.NewString(), reachTTL)
	if err != nil {
		return fmt.Errorf("mcpbridge: %w", err)
	}
	// BEFORE THE ASK: a token that lapsed on the way derives nothing, which an empty proof would match.
	want := b.signer.DeriveFor(token, reachLabel)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+PathPrefix+token+"/reach", nil)
	if err != nil {
		return fmt.Errorf("mcpbridge: %w", err)
	}
	// NO REDIRECT IS FOLLOWED: a harness's calls are POSTs, which many clients send on as a GET.
	direct := *client
	direct.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	res, err := direct.Do(req)
	if err != nil {
		// WITHOUT THE URL IT NAMES, which holds the token.
		if dialled, ok := errors.AsType[*url.Error](err); ok {
			err = dialled.Err
		}
		return fmt.Errorf("nothing answers at %s: %w", base, err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode >= 300 && res.StatusCode < 400 {
		return fmt.Errorf("%s redirects, which an agent's calls don't follow", base)
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, reachAnswerBody))
	if err != nil {
		return fmt.Errorf("the answer at %s broke off: %w", base, err)
	}
	var said reachAnswer
	if res.StatusCode == http.StatusOK && json.Unmarshal(body, &said) == nil {
		if proof, err := hex.DecodeString(said.Proof); err == nil && len(want) > 0 && hmac.Equal(proof, want) {
			return nil
		}
	}
	return fmt.Errorf("what answers at %s (status %d) isn't this fleet's tool bridge", base, res.StatusCode)
}
