package connection

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/ask"
	"github.com/crewlet/crewlet/internal/module/call"
	"github.com/crewlet/crewlet/internal/setup"
	"github.com/crewlet/crewlet/internal/vendortext"
	"github.com/crewlet/crewlet/internal/words"
)

// SignIn is how a person signs in for the company as the setup has it now: where they are
// sent and with what, and what the engine keeps and renews the answer by ([module.SignIn]).
type SignIn struct {
	// Name is the value it fills, and Label what its button is called.
	Name, Label string

	// Authorize is where the person goes, with Query. Token and Revoke are where the engine
	// does, and Revoke is empty for a vendor without such a place.
	Authorize, Token, Revoke string
	Query                    url.Values

	// Given says that a person of the company gave Token's host, so that it may be one of
	// their own network's.
	Given bool

	// ClientID and ClientSecret are the company's app there, and InForm where the secret goes
	// ([module.SignInClient]).
	ClientID, ClientSecret string
	InForm                 bool

	// Scopes are what the module asks for and what its agents' levels need now.
	Scopes    []string
	Separator string
}

// SignIn is how a person signs in there for the company, nil for a module that has nobody
// do so. An error that wraps a [module.Missing] says what the setup lacks for it.
func (c *Connection) SignIn(read Lookup) (*SignIn, error) {
	k := c.Module.SignIn()
	if k == nil {
		return nil, nil
	}
	of, values := k.SignIn, c.values(read, "")
	out := &SignIn{
		Name: k.Name, Label: k.Label, Query: url.Values{}, InForm: of.Client.InForm,
		Scopes: c.scopes(), Separator: of.Separator,
	}
	for _, at := range []struct {
		address module.Template
		to      *string
	}{{of.Authorize, &out.Authorize}, {of.Token, &out.Token}, {of.Revoke, &out.Revoke}} {
		if at.address.IsZero() {
			continue
		}
		address, err := at.address.Address(values)
		if err != nil {
			return nil, fmt.Errorf("connection: %s: signing in at %s: %w", c.Name, at.address, err)
		}
		*at.to = address
	}
	token, err := url.Parse(out.Token)
	if err == nil {
		_, out.Given, err = c.Module.Reaches(token, values)
	}
	if err != nil {
		return nil, fmt.Errorf("connection: %s: signing in at %s: %w", c.Name, of.Token, err)
	}
	for _, f := range of.Query {
		if out.Query[f.Name], err = f.All(values); err != nil {
			return nil, fmt.Errorf("connection: %s: signing in with %s: %w", c.Name, f.Name, err)
		}
	}
	for _, part := range []struct {
		place string
		to    *string
	}{{of.Client.ID, &out.ClientID}, {of.Client.Secret, &out.ClientSecret}} {
		if part.place == "" {
			continue
		}
		text, there, err := c.Text(read, "", part.place)
		if err == nil && !there {
			err = &module.Missing{Place: part.place}
		}
		if err != nil {
			return nil, fmt.Errorf("connection: %s: signing in as the company's app: %w", c.Name, err)
		}
		*part.to = text
	}
	return out, nil
}

// BeforeSignIn is what a person does first where [Connection.SignIn] failed with err, as the
// start of a sentence: every part of the app that is not there yet, as the form calls it. It
// is empty for an err that no answer of theirs settles.
func (c *Connection) BeforeSignIn(read Lookup, err error) string {
	missing, ok := errors.AsType[*module.Missing](err)
	if !ok {
		return ""
	}
	// ALL OF THEM AT ONCE, or a person who gave the one that was named is sent back for the
	// next. Those of the other half wait: they are on another page.
	places := []string{missing.Place}
	if k := c.Module.SignIn(); k != nil {
		for _, place := range []string{k.SignIn.Client.ID, k.SignIn.Client.Secret} {
			if place == "" || strings.HasPrefix(place, "base.") != missing.OfBase() || slices.Contains(places, place) {
				continue
			}
			if _, there, err := c.Text(read, "", place); err == nil && !there {
				places = append(places, place)
			}
		}
	}
	of := c.Module
	if missing.OfBase() {
		of = c.Base.Module
	}
	var lacks []words.Said
	for _, place := range places {
		if setting, _ := of.Find("company." + place[strings.Index(place, ".")+1:]); setting != nil {
			lacks = append(lacks, words.Said(setting.Label))
		}
	}
	switch {
	case len(lacks) == 0:
		return "Finish the company's own setup of " + of.Title
	case missing.OfBase():
		for i := range lacks {
			lacks[i] = "the " + lacks[i]
		}
		return "Give " + words.And(lacks) + " on " + of.Title + "'s page"
	case len(lacks) == 1:
		return "Fill in " + words.And(lacks) + " and save it"
	}
	return "Fill in " + words.And(lacks) + " and save them"
}

// SignInSecret is what proves the app that somebody signs in as, as a sentence names it: its
// secret, or its ID where it has none. at is the connection on whose page it is given, which
// for a product is its base's. Both are empty where nobody signs in, or the module fixes it.
func (c *Connection) SignInSecret() (called string, at *Connection) {
	k := c.Module.SignIn()
	if k == nil {
		return "", nil
	}
	half, name, _ := strings.Cut(cmp.Or(k.SignIn.Client.Secret, k.SignIn.Client.ID), ".")
	if at = c; half == "base" {
		at = c.Base
	}
	if setting, _ := at.Module.Find("company." + name); setting != nil {
		return (setup.Requirement{Field: name, Label: setting.Label}).Noun(), at
	}
	return "", nil
}

// beforeSignIn is [Connection.BeforeSignIn] for the setup as it is, and whether that is done
// on the page of the connection c rests on. It is empty where a person can sign in.
func (c *Connection) beforeSignIn(read Lookup) (first string, ofBase bool) {
	_, err := c.SignIn(read)
	missing, _ := errors.AsType[*module.Missing](err)
	return c.BeforeSignIn(read, err), missing != nil && missing.OfBase()
}

// SignedOutByHand is how a person ends the company's sign-in at the vendor themselves, without
// its full stop, and empty where the module's file has nothing on that.
func (c *Connection) SignedOutByHand() string {
	k := c.Module.SignIn()
	if k == nil {
		return ""
	}
	var said strings.Builder
	for _, p := range k.SignIn.ByHand {
		said.WriteString(vendortext.Text{p}.String())
		if p.URL != "" {
			said.WriteString(" (" + p.URL + ")") // it is read where nothing can be clicked
		}
	}
	return unstopped(said.String())
}

// scopes are what a sign-in there asks for now: the module's own, and those of each level
// that an agent of the company's has.
func (c *Connection) scopes() []string {
	var levels []string
	for _, a := range c.agents() {
		if a.on {
			levels = append(levels, a.want.Level)
		}
	}
	return c.Module.Scopes(levels)
}

// asApp reports whether the company's setting of that name is the ID of the app that somebody
// signs in as, or its secret: for this connection, or for one of the module's products, which
// signs in as the app that its base has.
func (c *Connection) asApp(name string) (id, secret bool) {
	of := func(k *module.Keep, half string) {
		if k != nil {
			id = id || k.SignIn.Client.ID == half+name
			secret = secret || k.SignIn.Client.Secret == half+name
		}
	}
	of(c.Module.SignIn(), "company.")
	for _, p := range c.Module.Products {
		of(p.SignIn(), "base.")
	}
	return id, secret
}

// onlyAsks reports that the setting at place is a part of the app that somebody signs in as,
// and of nothing that signs a request: signing in is what proves it.
func (c *Connection) onlyAsks(place string) bool {
	name, companys := strings.CutPrefix(place, "company.")
	if id, secret := c.asApp(name); !companys || !id && !secret {
		return false
	}
	return !slices.ContainsFunc(c.Module.Auths, func(a module.Auth) bool { return slices.Contains(a.Places(), place) })
}

// needsSignIn is the value that a person signs in for where nothing works without, and nil
// where nobody does or some of it works all the same.
func (c *Connection) needsSignIn() *module.Keep {
	if k := c.Module.SignIn(); k != nil && !k.SignIn.Optional {
		return k
	}
	return nil
}

// unfinished reports that the company's setup of c lacks something of its own: an answer it
// needs, or that anybody signed in, or that the setup it rests on does. sender is c's.
//
// A SIGN-IN THAT IS OVER IS NOT ONE OF THEM. What rests on it is refused and says so, and a
// product with a sign-in of its own does without.
func (c *Connection) unfinished(ctx context.Context, read Lookup, sender ask.Sender) (bool, error) {
	if c.Base != nil {
		if lacks, err := c.Base.lacks(ctx, read, sender, "base."); err != nil || lacks {
			return lacks, err
		}
	}
	return c.lacks(ctx, read, sender, "company.")
}

// lacks is [Connection.unfinished] for c alone, whose own places are called half where sender
// stands: its own caller, or that of a connection which rests on it.
func (c *Connection) lacks(ctx context.Context, read Lookup, sender ask.Sender, half string) (bool, error) {
	if len(c.Module.Company.Unanswered(c.answered(read, ""))) > 0 {
		return true, nil
	}
	k := c.needsSignIn()
	if k == nil {
		return false, nil
	}
	in, err := sender.SignedIn(ctx, half+k.Name)
	if err != nil {
		return false, fmt.Errorf("connection: reading who signed in to %s: %w", c.Module.Title, err)
	}
	return in == nil, nil
}

// signedIn is what somebody has to do about the company's sign-in, and whether the rest of a
// look can find anything: where nothing works without one, it can't until it stands.
func (c *Connection) signedIn(ctx context.Context, p Pass) (found []integration.Finding, stands bool, err error) {
	k := c.Module.SignIn()
	if k == nil {
		return nil, true, nil
	}
	app := c.Module.Title
	in, err := p.Sender.SignedIn(ctx, "company."+k.Name)
	switch {
	case err != nil:
		return nil, false, fmt.Errorf("connection: reading who signed in to %s: %w", app, err)
	case in == nil && k.SignIn.Optional:
		return nil, true, nil
	case in == nil:
		f := c.signInFinding(integration.FindingCredentialMissing, "Nobody is signed in",
			app+" does not work until somebody signs in there for the company", "Sign in")
		// NOBODY CAN BEFORE THE APP IS THERE, and it is put right where it is asked for.
		if first, ofBase := c.beforeSignIn(p.Read); first != "" {
			f.Remedy = first + " first"
			if ofBase {
				f.Subject = c.Base.subject("")
			}
		}
		return []integration.Finding{f}, false, nil
	case in.Over != nil:
		//nolint:nilerr // A sign-in that is over is what the look found, not a look that failed.
		return []integration.Finding{c.over(in.Over, in.Ends)}, k.SignIn.Optional, nil
	}
	// THE VENDOR'S LAST WORD COMES WITH A TOKEN, so one is asked for before anything goes
	// out with it: the engine then says that it is over, and not a program whose every
	// request was refused. A vendor that gave no answer said nothing about it.
	_, err = in.Token(ctx)
	if why, over := errors.AsType[*call.Over](err); over {
		return []integration.Finding{c.over(why, in.Ends)}, k.SignIn.Optional, nil
	}
	if lacking := module.Lacking(c.scopes(), in.Scopes); len(lacking) > 0 {
		found = append(found, c.signInFinding(integration.FindingGrantShort, "Sign-in allows too little",
			"The company's sign-in at "+app+" lacks "+words.Count(len(lacking), "permission", "permissions")+
				" that the module or a level of its agents needs", "Sign in again and allow all that is asked for"))
		found[0].Subjects = lacking
	}
	if integration.ExpiresSoon(in.Ends, p.Now) {
		f := c.signInFinding(integration.FindingCredentialExpiring, "Sign-in ends soon",
			"The company's sign-in at "+app+" ends on "+in.Ends.Format(time.DateOnly)+", and what needs it stops working then",
			"Sign in again")
		f.ExpiresAt = in.Ends
		found = append(found, f)
	}
	return found, true, nil
}

// signInMayNot is that the vendor knows who signed in and lets them do less than is needed.
const signInMayNot = "Sign-in may not do this"

func (c *Connection) signInFinding(kind integration.FindingKind, title, detail, remedy string) integration.Finding {
	return integration.Finding{Kind: kind, Subject: c.signInSubject(), Title: title, Detail: detail, Remedy: remedy}
}

// signInSubject is what a finding about the company's sign-in is about: the row of the
// connection's form that has the button, so that a page leads there. A secret that somebody
// pastes is named by its setting, and a sign-in told as one would ask for a key.
func (c *Connection) signInSubject() string {
	if k := c.Module.SignIn(); k != nil {
		return c.path(k.Name)
	}
	return c.subject("")
}

// over is that nothing goes out any more with whoever signed in, which ended at ends where
// the vendor had said so.
func (c *Connection) over(why *call.Over, ends time.Time) integration.Finding {
	switch {
	case why.Changed:
		return c.signInFinding(integration.FindingCredentialRejected, "Sign-in out of date",
			"The setup names another app or address than the one somebody signed in with, so Crewlet does not use that sign-in",
			"Sign in again")
	case why.Says != "":
		return c.turnedDown(why.Says)
	}
	on := ""
	if !ends.IsZero() {
		on = " on " + ends.Format(time.DateOnly)
	}
	return c.signInFinding(integration.FindingCredentialRejected, "Sign-in ended",
		"The company's sign-in at "+c.Module.Title+" came to its end"+on, "Sign in again")
}

// turnedDown is that the vendor does not take it any more, with its own word for that and
// what the module's file says of why it may be.
func (c *Connection) turnedDown(said string) integration.Finding {
	remedy := "Sign in again"
	if k := c.Module.SignIn(); k != nil {
		if why := unstopped(k.SignIn.Refused.String()); why != "" {
			remedy += ". " + why
		}
	}
	return c.signInFinding(integration.FindingCredentialRejected, "Sign-in refused",
		quoting(c.Module.Title+" does not take the company's sign-in any more", said), remedy)
}
