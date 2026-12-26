package iamdomain_test

import (
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/statelog"
)

// testIssuer is the issuer every link here is made at.
const testIssuer = "https://id.example.com"

// issuerBlind is the blind a subject at testIssuer is linked by, under this
// rig's key, as the sign-in surface derives it.
func issuerBlind(t *testing.T, subject string) string {
	t.Helper()
	blinder, err := iamdomain.NewBlinder(testBlindKey)
	if err != nil {
		t.Fatalf("blinder: %v", err)
	}
	blind, err := blinder.IssuerSubject(testIssuer, subject)
	if err != nil {
		t.Fatalf("blind: %v", err)
	}
	return blind
}

// bySubject looks a sign-in up by an issuer link's blind, nobody proved at the
// log's end.
func bySubject(t *testing.T, rig *writeRig, blind string) (iamdomain.IssuerSignIn, error) {
	t.Helper()
	end, err := rig.end(t.Context())
	if err != nil {
		t.Fatalf("read the log's end: %v", err)
	}
	return rig.reader(t).SignInByIssuer(t.Context(), blind, end)
}

// A SUBJECT'S ANSWER CLAIMS NO ROW IT DIDN'T READ: a link made as the look-up begins is
// found, or the answer says its rows end before it, never "nobody" on rows said to
// hold it. Mutation: read Through after the rows.
func TestASubjectIsSaidOnRowsNoNewerThanWereRead(t *testing.T) {
	t.Parallel()
	rig := newWriteRig(t)
	person := enrolForSessions(t, rig)
	blind := issuerBlind(t, "subject-jane")
	end, err := rig.end(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var linked statelog.Position
	reader, err := iamdomain.NewReader(iamdomain.ReaderOptions{DB: rig.db.Reader(),
		Reached: func() statelog.Position {
			if linked == (statelog.Position{}) {
				rig.does(func() error {
					made, err := rig.writer.SetIssuerLink(t.Context(), iamdomain.IssuerLinkEdit{
						PersonID: person, Issuer: blind, OpID: "op-link", Reason: "linked"})
					linked = made.Position
					return err
				})
			}
			return linked
		}})
	if err != nil {
		t.Fatal(err)
	}
	found, err := reader.SignInByIssuer(t.Context(), blind, end)
	if err != nil {
		t.Fatal(err)
	}
	if found.Person.ID != person && found.Through.At.Packed() >= linked.Packed() {
		t.Errorf("answered %q on rows said to hold %s, where they were linked", found.Person.ID, linked)
	}
}

// SOMEBODY A RECORD NOBODY COULD READ IS ABOUT IS NOT VOUCHED FOR, so no node answers
// a sign-in for them on these rows. Mutation: leave Deferred at its zero.
func TestASubjectsHolderIsVouchedForOnlyWhereNothingRetainedCoversThem(t *testing.T) {
	t.Parallel()
	rig := newWriteRig(t)
	person := enrolForSessions(t, rig)
	blind := issuerBlind(t, "subject-jane")
	rig.does(func() error {
		_, err := rig.writer.SetIssuerLink(t.Context(), iamdomain.IssuerLinkEdit{
			PersonID: person, Issuer: blind, OpID: "op-link", Reason: "linked"})
		return err
	})
	for _, unread := range []bool{false, true} {
		if unread {
			if err := rig.db.Tx(t.Context(), func(tx *sql.Tx) error {
				return retainUnread(t.Context(), tx, person)
			}); err != nil {
				t.Fatal(err)
			}
		}
		found, err := bySubject(t, rig, blind)
		if err != nil || found.Person.ID != person || found.Vouch.Deferred != unread {
			t.Errorf("found %q, covered by a record unread = %v (%v), want %v", found.Person.ID,
				found.Vouch.Deferred, err, unread)
		}
	}
}

// redeemLinked redeems an invitation as a redemption through the issuer does:
// the subject's link and no password.
func redeemLinked(t *testing.T, rig *writeRig, issued iamdomain.InviteIssued,
	address, seat, blind string, password bool) (string, error) {

	t.Helper()
	person := uuid.Must(uuid.NewV7()).String()
	in := iamdomain.Redemption{
		PersonID: person, Stage: iam.StageActive,
		Name: "A joiner", Email: address, Login: iam.LoginFromAddress(address),
		Issuer: blind, Grants: []iam.Grant{iam.GrantWorklet},
		Invitation: issued.ID, InvitationSecret: issued.Secret, Seat: seat,
		OpID: "invite:" + issued.ID, Reason: "redeemed an invitation",
	}
	if password {
		in.Password = aPassword(person)
	}
	return person, rig.draining(func() error {
		_, err := nodeWriter(rig).Redeem(t.Context(), in)
		return err
	})
}

// AN INVITATION REDEEMED THROUGH THE ISSUER ENROLS ITS PERSON HOLDING THE LINK
// AND NO PASSWORD, AND A SUBJECT HAS ONE HOLDER (ADR-0185). The link is a
// directory value decided in the redemption's own snapshot, so a second
// invitation redeemed for the same subject is refused naming the first holder
// and enrols nobody; a redemption carrying both a password and a link is
// refused, since the surface vouched for exactly one.
//
// Mutation: drop the issuer from the enrolment's taken checks and the second
// redemption lands; write the column from anything but the record's holds and
// the sighting finds nobody.
func TestARedemptionThroughTheIssuerHoldsItsLink(t *testing.T) {
	t.Parallel()
	rig := newWriteRig(t)
	blind := issuerBlind(t, "subject-priya")
	first, err := inviteFor(t, rig, "priya@example.com", rig.vacantSeat("platform-lead"))
	if err != nil {
		t.Fatalf("invite: %v", err)
	}
	priya, err := redeemLinked(t, rig, first, "priya@example.com", "platform-lead", blind, false)
	if err != nil {
		t.Fatalf("redeem through the issuer: %v", err)
	}
	rig.drain()
	found, err := bySubject(t, rig, blind)
	held := found.Person
	if err != nil || held.ID != priya {
		t.Fatalf("the subject resolves to %+v (%v), want the redeemer", held, err)
	}
	if len(held.Credentials) != 0 {
		t.Errorf("the redeemer holds %v, want no credential: no password was chosen", held.Credentials)
	}
	if other, err := bySubject(t, rig, issuerBlind(t, "subject-other")); err != nil ||
		other.Person.ID != "" {
		t.Errorf("another subject resolves to %+v (%v), want nobody", other, err)
	}

	second, err := inviteFor(t, rig, "omar@example.com", rig.vacantSeat("data-lead"))
	if err != nil {
		t.Fatalf("invite: %v", err)
	}
	_, err = redeemLinked(t, rig, second, "omar@example.com", "data-lead", blind, false)
	var taken *iamdomain.ErrTaken
	if !errors.As(err, &taken) || taken.Field != iamdomain.UniqueIssuer || taken.Person != priya {
		t.Fatalf("a second redemption for the subject answered %v, want it taken by %s", err, priya)
	}
	rig.drain()
	if got := rig.column(`SELECT id FROM iam_people WHERE login = ?`, "omar"); len(got) != 0 {
		t.Errorf("the refused redemption enrolled %v", got)
	}

	third, err := inviteFor(t, rig, "lena@example.com", rig.vacantSeat("ops-lead"))
	if err != nil {
		t.Fatalf("invite: %v", err)
	}
	if _, err = redeemLinked(t, rig, third, "lena@example.com", "ops-lead",
		issuerBlind(t, "subject-lena"), true); !errors.Is(err, iamdomain.ErrInvalid) {
		t.Errorf("a redemption carrying a password and a link answered %v, want ErrInvalid", err)
	}
}

// A LINK IS A DIRECTORY VALUE WITH ONE HOLDER, set and cleared as post-state:
// a subject somebody holds is refused naming them, linking what is held writes
// no record, a service account holds none, clearing frees it at once, and a
// removal frees it with the row. The directory listing says who is linked and
// never the link.
//
// Mutation: publish the link on the person's own subject, or skip the taken
// check, and dana takes sarah's subject.
func TestALinkIsADirectoryValueWithOneHolder(t *testing.T) {
	t.Parallel()
	rig := newIdentityRig(t)
	blind := issuerBlind(t, "subject-sarah")
	set := func(person, blind, op string) (statelog.Result, error) {
		var result statelog.Result
		err := rig.during(func() error {
			var err error
			result, err = rig.writer.SetIssuerLink(t.Context(), iamdomain.IssuerLinkEdit{
				PersonID: person, Issuer: blind, OpID: op, Reason: "linked"})
			return err
		})
		return result, err
	}
	resolves := func(want string) {
		t.Helper()
		rig.drain()
		found, err := bySubject(t, rig.writeRig, blind)
		held := found.Person
		if err != nil || held.ID != want {
			t.Errorf("the subject resolves to %q (%v), want %q", held.ID, err, want)
		}
		if want != "" && held.IssuerLink != blind {
			t.Errorf("%s is read as linked to %q, want %q", want, held.IssuerLink, blind)
		}
	}

	if _, err := set(rig.sarah, blind, "op-link-sarah"); err != nil {
		t.Fatalf("link sarah: %v", err)
	}
	resolves(rig.sarah)

	_, err := set(rig.dana, blind, "op-link-dana")
	var taken *iamdomain.ErrTaken
	if !errors.As(err, &taken) || taken.Field != iamdomain.UniqueIssuer || taken.Person != rig.sarah {
		t.Errorf("linking dana to sarah's subject answered %v, want it taken by sarah", err)
	}
	resolves(rig.sarah)

	end, err := rig.log.End(t.Context())
	if err != nil {
		t.Fatalf("the log's end: %v", err)
	}
	if result, err := set(rig.sarah, blind, "op-link-again"); err != nil ||
		result.Outcome != statelog.OutcomeApplied || result.Position.Seq != 0 {
		t.Errorf("linking what is held answered %+v (%v), want applied at no position", result, err)
	}
	if after, err := rig.log.End(t.Context()); err != nil || after != end {
		t.Errorf("the log moved from %d to %d for a link that changes nothing", end, after)
	}

	if _, err := set(rig.machine, issuerBlind(t, "subject-ops"), "op-link-machine"); !errors.Is(err, iamdomain.ErrInvalid) {
		t.Errorf("linking a service account answered %v, want ErrInvalid", err)
	}
	if _, err := set("018f3a9c-0000-7000-8000-00000000dead", issuerBlind(t, "x"), "op-link-nobody"); !errors.Is(err, iamdomain.ErrNotFound) {
		t.Errorf("linking nobody answered %v, want ErrNotFound", err)
	}

	page, err := rig.reader(t).People(t.Context(), iamdomain.PeopleQuery{})
	if err != nil {
		t.Fatalf("the directory: %v", err)
	}
	for _, row := range page.People {
		if row.IssuerLinked != (row.ID == rig.sarah) {
			t.Errorf("%s reads linked %v", row.Login, row.IssuerLinked)
		}
	}

	if _, err := set(rig.sarah, "", "op-unlink-sarah"); err != nil {
		t.Fatalf("clear sarah's link: %v", err)
	}
	resolves("")
	if _, err := set(rig.sarah, "", "op-unlink-sarah-again"); !errors.Is(err, iamdomain.ErrNotLinked) {
		t.Errorf("removing a link sarah no longer holds answered %v, want ErrNotLinked", err)
	}
	if _, err := set(rig.dana, blind, "op-link-dana-after"); err != nil {
		t.Fatalf("link dana once sarah's is cleared: %v", err)
	}
	resolves(rig.dana)

	// A LINKED PERSON'S REMOVAL LANDS: its record is a gate, whose shape no
	// versioned field may grow, so it releases the link by deleting the row
	// and never names it.
	if err := rig.during(func() error {
		_, err := rig.writer.Remove(t.Context(), rig.dana, "op-remove-dana", "left")
		return err
	}); err != nil {
		t.Fatalf("remove dana: %v", err)
	}
	resolves("")
	if _, err := set(rig.sarah, blind, "op-link-sarah-after"); err != nil {
		t.Errorf("the removed person's subject is still held: %v", err)
	}
}

// AN ISSUER LINK'S BLIND IS THE PAIR, KEYED: one subject at two issuers, and
// two subjects at one, are four blinds, none of them the subject; a pair with
// either half missing is no link.
func TestAnIssuerLinksBlindIsThePairKeyed(t *testing.T) {
	t.Parallel()
	blinder, err := iamdomain.NewBlinder(testBlindKey)
	if err != nil {
		t.Fatalf("blinder: %v", err)
	}
	seen := map[string]bool{}
	for _, pair := range [][2]string{
		{"https://id.example.com", "s1"}, {"https://id.example.com", "s2"},
		{"https://other.example.com", "s1"}, {"https://other.example.com", "s2"},
	} {
		blind, err := blinder.IssuerSubject(pair[0], pair[1])
		if err != nil || seen[blind] || blind == pair[1] {
			t.Errorf("%v: %q (%v), want a blind of its own", pair, blind, err)
		}
		seen[blind] = true
	}
	for _, pair := range [][2]string{{"", "s1"}, {"https://id.example.com", ""},
		{"https://id.example.com", "s\x00"}} {
		if _, err := blinder.IssuerSubject(pair[0], pair[1]); !errors.Is(err, iamdomain.ErrInvalid) {
			t.Errorf("%q answered %v, want ErrInvalid", pair, err)
		}
	}
}

// THE FOUNDER'S INVITATION IS REFUSED THROUGH THE ISSUER ONCE ANY PERSON
// EXISTS (ADR-0185): it was asked for a company nobody had joined, and a
// redemption carrying the issuer's link is held to that as a password's is,
// in the record's own snapshot, so nobody is enrolled.
//
// Mutation: drop the first-person check from the redemption's decide and the
// founder's link enrols a second founder.
func TestTheFoundersInvitationIsRefusedThroughTheIssuerOnceSomebodyJoined(t *testing.T) {
	t.Parallel()
	rig := newWriteRig(t)
	founderSeat := rig.vacantSeat("founder")
	var founder iamdomain.InviteIssued
	if err := rig.draining(func() error {
		var err error
		founder, err = nodeWriter(rig).Invite(t.Context(), iamdomain.InviteMint{
			Email: "founder@example.com", Grants: []iam.Grant{iam.GrantWorklet}, Seat: founderSeat,
			ExpiresAt: fleettime.StoredDeadline(brokerAt.Add(168 * time.Hour)), OpID: operationKey(),
			Reason: "the founder's claim", Unclaimed: true,
		})
		return err
	}); err != nil {
		t.Fatalf("mint the founder's invitation: %v", err)
	}
	rig.drain()
	other, err := inviteFor(t, rig, "omar@example.com", rig.vacantSeat("data-lead"))
	if err != nil {
		t.Fatalf("invite: %v", err)
	}
	if _, err := redeemLinked(t, rig, other, "omar@example.com", "data-lead",
		issuerBlind(t, "subject-omar"), false); err != nil {
		t.Fatalf("somebody joins first: %v", err)
	}
	rig.drain()
	_, err = redeemLinked(t, rig, founder, "founder@example.com", founderSeat,
		issuerBlind(t, "subject-founder"), false)
	if !errors.Is(err, iamdomain.ErrRefused) {
		t.Fatalf("the founder's invitation through the issuer answered %v, want refused", err)
	}
	rig.drain()
	if held, err := bySubject(t, rig, issuerBlind(t, "subject-founder")); err != nil ||
		held.Person.ID != "" {
		t.Errorf("the refused founder's subject resolves to %+v (%v), want nobody", held, err)
	}
}

// AN ISSUER'S WORD IS READ WITH WHERE THE PERSON'S COUNTERS STOOD, by the
// lookup that finds them and by the redemption that creates them, and the
// session it opens is held to those. Mutation: read either counter as zero and
// a session opened now is refused as one that has ended.
func TestAnIssuersWordIsReadWithThePersonsCounters(t *testing.T) {
	t.Parallel()
	rig := newWriteRig(t)
	seat := rig.vacantSeat("platform-lead")
	issued, err := inviteFor(t, rig, "priya@example.com", seat)
	if err != nil {
		t.Fatalf("invite: %v", err)
	}
	rig.does(func() error {
		_, err := rig.writer.InvalidateAll(t.Context(), operationKey(), "a restore's last step")
		return err
	})
	blind := issuerBlind(t, "subject-priya")
	in := redemptionOf(issued, "priya@example.com", issued.Secret, seat)
	in.Password, in.Issuer = iamdomain.Credential{}, blind
	var redeemed iamdomain.Redeemed
	rig.does(func() (err error) {
		redeemed, err = nodeWriter(rig).Redeem(t.Context(), in)
		return err
	})
	if want := (iamdomain.Counters{Generation: 1}); redeemed.At != want {
		t.Errorf("the redemption was decided at %+v, want %+v", redeemed.At, want)
	}
	if err := rig.opens(in.PersonID, iamdomain.SessionProof{Issuer: blind, VouchedAt: &redeemed.At}); err != nil {
		t.Errorf("the redemption's session was refused: %v", err)
	}
	rig.does(func() error {
		_, err := rig.writer.Revoke(t.Context(), in.PersonID, operationKey(), "signed out everywhere")
		return err
	})
	// THE SESSION'S RECORD SAYS WHOSE ACCOUNT IT IS, from the snapshot it is judged in.
	var opened iamdomain.SessionOpened
	lineage := uuid.Must(uuid.NewV7()).String()
	rig.does(func() (err error) {
		opened, err = rig.writer.OpenSession(t.Context(), iamdomain.SessionStart{Lineage: lineage,
			Person: in.PersonID, OpID: statelog.StepOpID(lineage, "session"), AbsoluteExpiresAt: fleettime.StoredDeadline(brokerAt.Add(time.Hour)),
			Proof: iamdomain.SessionProof{Issuer: blind, VouchedAt: &iamdomain.Counters{Epoch: 1, Generation: 1}}})
		return err
	})
	if opened.IssuerLink != blind {
		t.Errorf("the session was recorded of the account %q, want %q", opened.IssuerLink, blind)
	}
	// AND WHO HOLDS IT IS VOUCHED FOR AT THE LOG'S END, nobody as somebody.
	end, err := rig.end(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		blind, want string
		end         uint64
	}{
		{blind, in.PersonID, end}, {blind, in.PersonID, end + 1},
		{issuerBlind(t, "subject-nobody"), "", end}, {issuerBlind(t, "subject-nobody"), "", end + 1},
	} {
		holder, vouched, err := rig.reader(t).IssuerHolder(t.Context(), c.blind, c.end)
		if err != nil || holder != c.want || vouched != (c.end == end) {
			t.Errorf("at %d of a log that ends at %d %q holds it, vouched %v (%v); want %q", c.end, end,
				holder, vouched, err, c.want)
		}
	}
	found, err := bySubject(t, rig, blind)
	held, at := found.Person, found.Counters
	if err != nil || held.ID != in.PersonID {
		t.Fatalf("the subject resolves to %+v (%v), want the redeemer", held, err)
	}
	if want := (iamdomain.Counters{Epoch: 1, Generation: 1}); at != want {
		t.Errorf("their counters stand at %+v, want %+v", at, want)
	}
	if err := rig.opens(in.PersonID, iamdomain.SessionProof{Issuer: blind, VouchedAt: &at}); err != nil {
		t.Errorf("a sign-in vouched for since was refused: %v", err)
	}
	// THE LINK IS READ BY LOGIN AND BESIDE A SESSION TOO: an issuer's notice names
	// whoever signs in with a password, or carries a session on, by it alone.
	byLogin, err := rig.reader(t).PersonByLogin(t.Context(), held.Login)
	if err != nil || byLogin.IssuerLink != blind {
		t.Errorf("read by login as linked to %q (%v), want %q", byLogin.IssuerLink, err, blind)
	}
	seen, err := rig.reader(t).Resolve(t.Context(), "", in.PersonID)
	if err != nil || seen.Person.IssuerLink != blind {
		t.Errorf("read beside a session as linked to %q (%v), want %q", seen.Person.IssuerLink, err, blind)
	}
}

// A SUBJECT IS NOBODY'S ONLY ON ROWS THAT HOLD THE WHOLE LOG. Somebody they hold is
// answered however far behind they are, with where the rows stood, whether they are
// an administrator, and what the rows can't vouch for; and what crosses to another
// node of them is their second factors alone.
//
// Mutations: answer nobody without the proof; read the checkpoint alone; leave Admin, Through or Vouch out of
// the answer; narrow to a sign-in's methods.
func TestASubjectNobodyHoldsIsSaidByRowsThatHoldTheLog(t *testing.T) {
	t.Parallel()
	rig := newWriteRig(t)
	person := enrolForSessions(t, rig)
	blind := issuerBlind(t, "subject-jane")
	rig.does(func() error {
		_, err := rig.writer.SetIssuerLink(t.Context(), iamdomain.IssuerLinkEdit{
			PersonID: person, Issuer: blind, OpID: "op-link", Reason: "linked"})
		return err
	})
	rig.does(func() error {
		_, err := rig.writer.EditPerson(t.Context(), iamdomain.PersonEdit{PersonID: person,
			Grants: iamdomain.GrantsEdit{Add: []iam.Grant{iam.GrantAdmin}}, OpID: operationKey(), Reason: "promoted"})
		return err
	})
	end, err := rig.end(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	at := statelog.Position{Stream: iamdomain.Domain{}.Stream().Name, Generation: 1, Seq: 41}
	reader, err := iamdomain.NewReader(iamdomain.ReaderOptions{DB: rig.db.Reader(),
		Reached: func() statelog.Position { return at },
		Lag:     func() time.Duration { return 7 * time.Second }})
	if err != nil {
		t.Fatal(err)
	}
	stranger := issuerBlind(t, "subject-nobody")
	if found, err := reader.SignInByIssuer(t.Context(), stranger, end); err != nil || found.Person.ID != "" {
		t.Errorf("a subject nobody holds, on the whole log = %+v, %v; want nobody", found, err)
	}
	if found, err := reader.SignInByIssuer(t.Context(), stranger, end+1); !errors.Is(err, statelog.ErrUnavailable) ||
		found.Person.ID != "" {
		t.Errorf("a subject these rows don't hold, a record short of the log = %+v, %v; want no answer", found, err)
	}
	if _, err := reader.SignInByIssuer(t.Context(), "", end); err == nil {
		t.Error("an empty blind was looked up")
	}
	// A BARRIER AT THE LOG'S END WRITES NO ROW, so rows current through it hold the
	// log before their checkpoint says so; on a log nobody can name they hold nothing.
	current, err := iamdomain.NewReader(iamdomain.ReaderOptions{DB: rig.db.Reader(),
		ReachedOn: func() (statelog.Position, time.Time) { return at, brokerAt }})
	if err != nil {
		t.Fatal(err)
	}
	if found, err := current.SignInByIssuer(t.Context(), stranger, at.Seq); err != nil || found.Person.ID != "" {
		t.Errorf("a subject nobody holds, a barrier at the end = %+v, %v; want nobody", found, err)
	}
	if found, err := current.SignInByIssuer(t.Context(), stranger, at.Seq+1); !errors.Is(err, iamdomain.ErrNotCurrent) {
		t.Errorf("a subject these rows don't hold, a record past the barrier = %+v, %v; want no answer", found, err)
	}
	found, err := reader.SignInByIssuer(t.Context(), blind, end+1)
	if err != nil || found.Person.ID != person || !found.Admin || found.Through.At != at ||
		found.Vouch != (iamdomain.Vouch{Lag: 7 * time.Second}) {
		t.Errorf("somebody these rows hold = %+v, %v; want %s, an administrator, at %v, 7s behind", found, err, person, at)
	}
	if as := found.SignIn(); as.Person.ID != person || as.At != at || as.Lag != 7*time.Second || as.Elsewhere {
		t.Errorf("as a sign-in it is %+v", as)
	}
	found.Person.Credentials = []iamdomain.Credential{{ID: "pw", Method: iamdomain.MethodPassword},
		{ID: "app", Method: iamdomain.MethodTOTP}, {ID: "codes", Method: iamdomain.MethodRecovery},
		{ID: "token", Method: iamdomain.MethodToken}, {ID: "old", Method: iamdomain.MethodTOTP, RevokedAt: brokerAt}}
	crossing := found.Narrowed()
	if got := crossing.Person.Credentials; len(got) != 2 || got[0].ID != "app" || got[1].ID != "codes" ||
		crossing.Person.Grants != nil || !crossing.Admin {
		t.Errorf("what crosses of them is %+v, admin %v; want the two live second factors and no grant",
			crossing.Person, crossing.Admin)
	}
}
