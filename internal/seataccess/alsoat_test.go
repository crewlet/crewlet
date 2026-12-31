package seataccess_test

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/seataccess"
)

// AN ACCOUNT THAT AN AGENT ALSO HAS AT A SIBLING CONNECTION IS SAID TO BE THERE, by its ID and
// never by the agent's being on at both. What rests on another of the company's accounts is no
// sibling, and a ledger nobody can read leaves it open for every account.
//
// Mutations: compare no ID; count a record without its account; read every connection; or leave
// out the one that can't be read.
func TestWhereElseAnAccountIsUsed(t *testing.T) {
	t.Parallel()
	c, err := config.ParseCompanyDocument([]byte("name: Acme\n" + moduletest.InstalledSuite + `integrations:
  suite: {settings: {account: acme, key: k}}
  suite_mail: {base: suite}
  ads_eu: {base: suite, product: suite_ads}
  suite_us: {module: suite, settings: {account: acme-us, key: k}}
  ads_us: {base: suite_us, product: suite_ads}
`))
	if err != nil {
		t.Fatal(err)
	}
	if err := c.AttachModules(t.Context(), moduletest.Packages{moduletest.Digest: moduletest.Suite()}); err != nil {
		t.Fatal(err)
	}
	has := func(id string) seataccess.Record { return seataccess.Record{Account: &seataccess.Account{ID: id}} }
	gone := seataccess.Record{Account: &seataccess.Account{ID: "acc-5", State: seataccess.AccountClosed}}
	ledger := map[integration.Kind]map[string]seataccess.Record{
		"suite_mail": {"shared": has("acc-1"), "two": has("acc-2"), "alone": has("acc-3"), "tried": has("acc-4"), "gone": gone, "left": has("acc-6"),
			"base": has("acc-8"), "ended": has("acc-5")},
		"suite":  {"base": has("acc-8")},
		"ads_eu": {"shared": has("acc-1"), "two": has("acc-22"), "tried": {Tried: time.Now()}, "gone": gone, "left": has("acc-6"), "new": has("acc-7"), "ended": gone},
		"ads_us": {"alone": has("acc-3")},
	}
	var away error
	read := func(_ context.Context, kind integration.Kind) (map[string]seataccess.Record, error) {
		if kind == "ads_eu" && away != nil {
			return nil, away
		}
		return ledger[kind], nil
	}
	ads := seataccess.OtherUse{Kind: "ads_eu", Name: "Acme Ads (ads_eu)"}
	suite := seataccess.OtherUse{Kind: "suite", Name: "Acme Suite"}
	mail := seataccess.OtherUse{Kind: "suite_mail", Name: "Acme Mail"}
	for kind, want := range map[integration.Kind]map[string][]seataccess.OtherUse{
		"suite_mail": {"shared": {ads}, "left": {ads}, "base": {suite}},
		"suite":      {"base": {mail}},
		"ads_eu":     {"shared": {mail}, "left": {mail}},
		"ads_us":     {},
	} {
		if got, err := seataccess.AlsoAt(t.Context(), c, kind, ledger[kind], read); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("the accounts at %s are also at %+v (%v), want %+v", kind, got, err, want)
		}
	}

	away, ads.Unread = errors.New("the store is away"), true
	open := []seataccess.OtherUse{ads}
	want := map[string][]seataccess.OtherUse{"shared": open, "two": open, "alone": open, "tried": open, "left": open, "base": {suite, ads}, "ended": open}
	if got, err := seataccess.AlsoAt(t.Context(), c, "suite_mail", ledger["suite_mail"], read); !errors.Is(err, away) || !reflect.DeepEqual(got, want) {
		t.Errorf("with a ledger nobody can read they are also at %+v (%v), want %+v", got, err, want)
	}
}
