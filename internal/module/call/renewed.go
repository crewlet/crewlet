package call

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/module"
)

const (
	// Renewing is the longest a [Keeper]'s turn is needed for: a request, with the wait its
	// vendor may ask for, and the keeping of what it brought.
	Renewing = renewAsks + renewKeeps

	renewAsks = time.Minute

	// renewKeeps is how long it is tried to keep that, a try every renewPause: a store whose
	// leader moved answers again within it.
	renewKeeps = 15 * time.Second
	renewPause = 500 * time.Millisecond

	// fresh is how young a credential goes out again though its vendor refused it: so young,
	// it was refused for a reason that another does not change. So a vendor that refuses
	// every request costs two renewals a minute, and not one for each request.
	fresh = 30 * time.Second
)

// Keeper keeps, for every node, what is fetched with a value that works once
// ([module.Issued.Next]), each under the name the definition gives it. Two nodes that asked
// with one such value would take each other's answer away.
type Keeper interface {
	// Turn waits until nobody else fetches the value of that name, no longer than ctx lasts,
	// and done ends it. From then on [Options.Stored] answers what the store has now.
	Turn(ctx context.Context, name string) (done func(), err error)

	// Held is what was last put under name and which version of it that is, "" and 0 where
	// nothing is.
	Held(ctx context.Context, name string) (text string, version uint64, err error)

	// Put keeps text under name in place of that version, and is false where another is
	// there by now.
	Put(ctx context.Context, name, text string, version uint64) (bool, error)
}

// kept is a credential with what the next one is asked for with, sealed as one text: either
// without the other is of no use.
type kept struct {
	Text string    `json:"text"`
	From time.Time `json:"from"`
	Ends time.Time `json:"ends"`
	Next string    `json:"next"`

	// Asked tells apart what the request was filled with ([fetchKey]), and Began what a
	// person had pasted when the first one was asked for: another there now is a new beginning.
	Asked []byte `json:"asked"`
	Began []byte `json:"began"`
}

func (k kept) credential() Credential { return Credential{Text: k.Text, From: k.From, Ends: k.Ends} }

// serves reports whether k is what key's requests go out with now, refused being one that
// the vendor did not take.
func (k kept) serves(key fetchKey, refused string, now time.Time, needs Needs) bool {
	return bytes.Equal(k.Asked, key.from[:]) && k.credential().serves(now, needs) &&
		(k.Text != refused || now.Sub(k.From) < fresh)
}

// stood is what was under a name, and which version of it.
type stood struct {
	text    string
	version uint64
}

// unkept is what came and could not be kept, in place of what.
type unkept struct {
	kept kept
	over string
}

// renewed is the credential i brings by using up what it asks with, and the key it is for.
//
// ONE NODE ASKS AND KEEPS THE ANSWER BEFORE ANYTHING GOES OUT WITH IT, and every other reads
// it there.
func (c *Caller) renewed(
	ctx context.Context, to For, place string, i *module.Issued, key fetchKey, by use,
) (Credential, fetchKey, error) {
	if c.keeper == nil {
		return Credential{}, key, unsent("{%s} is fetched with a value that works once, and nothing is fetched with "+
			"that before the setup is saved", place)
	}
	name, refused := strings.TrimPrefix(place, "company."), c.fetches.notTaken(key)
	if last, _, err := c.lastKept(ctx, name); err != nil || last.serves(key, refused, c.now(), by.needs) {
		return last.credential(), key, err
	}
	done, err := c.keeper.Turn(ctx, name)
	if err != nil {
		return Credential{}, key, err
	}
	defer done()
	return c.renew(context.WithoutCancel(ctx), to, place, i, refused, by)
}

// renew is [Caller.renewed] for whoever's turn it is, within [Renewing]. AN ANSWER THAT IS
// LOST IS ONE NOBODY CAN ASK FOR AGAIN, so it goes on when whoever wanted it has left.
func (c *Caller) renew(
	ctx context.Context, to For, place string, i *module.Issued, refused string, by use,
) (Credential, fetchKey, error) {
	asking, stop := context.WithTimeout(ctx, renewAsks)
	defer stop()
	// AGAIN, NOW THAT NOBODY ELSE IS AT IT: whoever was has kept another by now, and the
	// store may have another value to begin with than this node knew of.
	key, err := c.basis(asking, to, place, &i.Request)
	if err != nil {
		return Credential{}, key, err
	}
	name := strings.TrimPrefix(place, "company.")
	last, over, err := c.lastKept(asking, name)
	if err != nil {
		return Credential{}, key, err
	}
	left := c.leftOver(name, over.text)
	if left != nil {
		last = *left
	}
	switch {
	case !last.serves(key, refused, c.now(), by.needs):
		if last, err = c.spend(asking, to, i, key, last); err != nil {
			return Credential{}, key, err
		}
	case left == nil:
		return last.credential(), key, nil
	}
	keeping, stop := context.WithTimeout(ctx, renewKeeps)
	defer stop()
	there, err := c.keep(keeping, name, last, over)
	if err == nil && there.Text != last.Text && !there.serves(key, refused, c.now(), by.needs) {
		err = errOvertaken
	}
	return there.credential(), key, err
}

// lastKept is what is kept under name, and what stands there for it. A text this build cannot
// read is as good as none: what a person pastes then begins anew, in its place.
func (c *Caller) lastKept(ctx context.Context, name string) (kept, stood, error) {
	text, version, err := c.keeper.Held(ctx, name)
	if err != nil {
		return kept{}, stood{}, fmt.Errorf("reading what is kept: %w", err)
	}
	var last kept
	if json.Unmarshal([]byte(text), &last) != nil {
		last = kept{}
	}
	return last, stood{text: text, version: version}, nil
}

// spend asks for the next credential after last, or for the first with what a person pasted
// since, and answers it with what to ask with after that.
func (c *Caller) spend(ctx context.Context, to For, i *module.Issued, key fetchKey, last kept) (kept, error) {
	place := "company." + i.Next.Name
	v, _, err := c.value(ctx, nil, to, place)
	if err != nil {
		return kept{}, err
	}
	with, _ := v.(string)
	if with == "" {
		return kept{}, &module.Missing{Place: place}
	}
	began := sha256.Sum256([]byte(with))
	if last.Next != "" && bytes.Equal(last.Began, began[:]) {
		with = last.Next
	}
	to = to.Signing(map[string]string{place: with})
	to.spends = i.Next.Name
	answer, err := c.asked(ctx, to, i)
	if err != nil {
		return kept{}, err
	}
	got, err := c.issuedIn(i, answer)
	if err != nil {
		return kept{}, err
	}
	next, _ := i.Next.From.First(answer.Doc)
	switch next {
	case "":
		// NO YES, whatever else it brought: nobody could ask for the one after it.
		return kept{}, fmt.Errorf("%w %s", errNothing, i.Next.From)
	case Withheld:
		next = with // the same again, which no answer shows
	}
	return kept{Text: got.Text, From: got.From, Ends: got.Ends, Next: next, Asked: key.from[:], Began: began[:]}, nil
}

// errOvertaken is that another node kept one while this one was at it, which is for
// something else than this one needs.
var errOvertaken = errors.New("another one was kept meanwhile")

// errMoved is that what a credential is kept in place of was sealed anew at every try.
var errMoved = errors.New("what it takes the place of was sealed anew each time")

// keep keeps k under name in place of over, and answers what is kept there then. A REKEY SEALS
// ANEW what stands there, and that is still what was used up for k. ONE THAT CANNOT BE KEPT IS
// LEFT OVER for whoever asks next here, and nothing goes out with it before it is.
func (c *Caller) keep(ctx context.Context, name string, k kept, over stood) (kept, error) {
	text, bad := json.Marshal(k)
	if bad != nil {
		return kept{}, bad
	}
	c.leave(name, nil)
	for {
		put, err := c.keeper.Put(ctx, name, string(text), over.version)
		if put && err == nil {
			return k, nil
		}
		if err == nil {
			there, now, unread := c.lastKept(ctx, name)
			if unread == nil && now.text != over.text {
				// Another node's, or this one's own, of a try whose answer was lost.
				return there, nil
			}
			if err = unread; err == nil {
				over, err = now, errMoved
			}
		}
		if c.pause(ctx, renewPause) != nil {
			c.leave(name, &unkept{kept: k, over: over.text})
			return kept{}, fmt.Errorf("keeping what came: %w", err)
		}
	}
}

// leave has u left over under name, and nothing where it is nil.
func (c *Caller) leave(name string, u *unkept) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.unkept == nil {
		c.unkept = map[string]*unkept{}
	}
	c.unkept[name] = u
}

// leftOver is what could not be kept under name in place of over, nil for nothing.
func (c *Caller) leftOver(name, over string) *kept {
	c.mu.Lock()
	defer c.mu.Unlock()
	if u := c.unkept[name]; u != nil && u.over == over {
		return &u.kept
	}
	return nil
}

// Ready fetches the company's credential of that name where none that serves is there. It is
// how what a person pasted is tried, where trying it uses it up: with what is saved, by the
// one request that goes on from it.
func (c *Caller) Ready(ctx context.Context, name string) error {
	i, place, _ := c.def.Issued("company." + name)
	if i == nil {
		return fmt.Errorf("%s: {%s} is no credential that is fetched", c.connection, place)
	}
	if _, _, err := c.fetch(ctx, For{}, place, i, use{needs: aRequest}); err != nil {
		return fmt.Errorf("%s: %w", c.connection, err)
	}
	return nil
}
