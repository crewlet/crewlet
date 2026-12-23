package iamdomain_test

import (
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
)

// A RECORD THE LOG'S CLOCK JUDGES NAMES THE FIELD THAT SAYS SO (ADR-0210): a
// build that did not read it would copy a revocation's authored instant, or
// collect what the log stamped against Expired, and its estate would differ
// from every other node's. A credential change revoking a token names it, as do
// a password change revoking a link and every sweep. A credential change
// revoking nothing is the control, which names nothing.
//
// Mutation: drop any of the three rows from the versioned-field table, and
// this is red.
func TestARecordTheLogsClockJudgesNamesTheFieldThatSaysSo(t *testing.T) {
	t.Parallel()
	rig := newWriteRig(t)
	person := enrolPipeline(t, rig)
	wall := time.Now().UTC()

	setCredentials(t, rig, person, "live", iamdomain.Credential{
		V: iamdomain.DocumentVersion, ID: "token", Method: iamdomain.MethodToken,
		Verifier: "h1",
	})
	if needs := rig.lastNeeds(); len(needs) != 0 {
		t.Fatalf("a credential change revoking nothing names %q — the control is not "+
			"a control", needs)
	}
	setCredentials(t, rig, person, "revoke", iamdomain.Credential{
		V: iamdomain.DocumentVersion, ID: "token", Method: iamdomain.MethodToken,
		Verifier: "h1", RevokedAt: wall,
	})
	if needs := rig.lastNeeds(); !slices.Equal(needs, []string{"Credential.RevokedAt"}) {
		t.Errorf("a revocation names %q, so a build that does not read it would "+
			"store its writer's instant", needs)
	}

	if err := rig.during(func() error {
		_, err := rig.sweeper(wall.Add(iamdomain.SessionRowGrace+2*iamdomain.SweepSlack)).
			Sweep(t.Context(), logAt(wall.Add(iamdomain.SessionRowGrace+2*iamdomain.SweepSlack)),
				defaultHorizons)
		return err
	}); err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	if env := rig.lastEnvelope(); env.Op != iamdomain.OpSweep {
		t.Fatalf("the newest record is op %s, want the sweep the revocation made due", env.Op)
	}
	if needs := rig.lastNeeds(); !slices.Equal(needs, []string{"Sweep.Closed"}) {
		t.Errorf("a sweep names %q, so a build that does not read it would collect "+
			"what the log stamped against Expired", needs)
	}

	// HER FIRST PASSWORD LINK is a reset link the password change revokes.
	other := enrolPerson(t, rig, "lee.wong", "lee-wong", "lee.wong@example.com")
	if err := setPassword(t, rig, other, "argon", nil); err != nil {
		t.Fatalf("set a password: %v", err)
	}
	if env := rig.lastEnvelope(); env.Op != iamdomain.OpPassword {
		t.Fatalf("the newest record is op %s, want the password change", env.Op)
	}
	if needs := rig.lastNeeds(); !slices.Equal(needs,
		[]string{"Credential.RevokedAt under person"}) {
		t.Errorf("a password change revoking a link names %q", needs)
	}
}

// TWO NEW NODES STORE THE BROKER'S REVOCATION AND DELETE IDENTICAL ROWS: the
// applier stamps a revocation with the record's broker instant, whatever its
// writer's clock said, keeps it through every later record restating the
// credential, and the sweep collects it on the log's clock. Two nodes a year
// apart on their batch clocks end byte-for-byte alike.
//
// Mutation: copy the document's authored instant to the row, or restamp it on
// every record, and this is red.
func TestTwoNodesStoreTheBrokersRevocationAndDeleteIdenticalRows(t *testing.T) {
	t.Parallel()
	rig := newWriteRig(t)
	peer := newFollower(t, "node-b", brokerAt.Add(365*24*time.Hour))
	person := enrolPipeline(t, rig)
	wall := time.Now().UTC()
	// AUTHORED A MONTH AHEAD, as a writer whose clock runs that far would.
	authored := wall.Add(30 * 24 * time.Hour)
	setCredentials(t, rig, person, "revoke",
		iamdomain.Credential{V: iamdomain.DocumentVersion, ID: "revoked",
			Method: iamdomain.MethodToken, Verifier: "h1", RevokedAt: authored},
		iamdomain.Credential{V: iamdomain.DocumentVersion, ID: "live",
			Method: iamdomain.MethodToken, Verifier: "h2"})
	broker := rig.lastStoredAt()
	peer.follow(rig)

	revokedAt := func(name string, db store.ReplicatedHandle) string {
		t.Helper()
		got := columnOf(t, db, `SELECT revoked_at FROM iam_credentials WHERE id = 'revoked'`)
		if len(got) != 1 {
			t.Fatalf("%s holds %d rows for the revoked token", name, len(got))
		}
		return got[0]
	}
	stamped := revokedAt("node-a", rig.db)
	if b := revokedAt("node-b", peer.db); b != stamped {
		t.Fatalf("the two nodes stored the revocation at %s and %s", stamped, b)
	}
	ms, err := strconv.ParseInt(stamped, 10, 64)
	if err != nil {
		t.Fatalf("revoked_at %q: %v", stamped, err)
	}
	revoked := time.UnixMilli(ms).UTC()
	if !revoked.Equal(broker.Truncate(time.Millisecond)) {
		t.Fatalf("the row says the token was revoked at %s, want the broker's "+
			"instant for its record, %s, not its writer's %s", revoked, broker, authored)
	}

	// A LATER RECORD RESTATING THE CREDENTIAL keeps the instant.
	setCredentials(t, rig, person, "one-more",
		iamdomain.Credential{V: iamdomain.DocumentVersion, ID: "revoked",
			Method: iamdomain.MethodToken, Verifier: "h1", RevokedAt: authored},
		iamdomain.Credential{V: iamdomain.DocumentVersion, ID: "live",
			Method: iamdomain.MethodToken, Verifier: "h2"},
		iamdomain.Credential{V: iamdomain.DocumentVersion, ID: "another",
			Method: iamdomain.MethodToken, Verifier: "h3"})
	peer.follow(rig)
	if again := revokedAt("node-a", rig.db); again != stamped {
		t.Errorf("a later record moved the revocation from %s to %s", stamped, again)
	}

	// AND THE SWEEP collects it on the log's clock, the publisher an hour off.
	log := revoked.Add(iamdomain.SessionRowGrace + iamdomain.SweepSlack + time.Second)
	if err := rig.during(func() error {
		_, err := rig.sweeper(log.Add(-time.Hour)).Sweep(t.Context(), logAt(log), defaultHorizons)
		return err
	}); err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	peer.follow(rig)
	for _, node := range []struct {
		name string
		db   store.ReplicatedHandle
	}{{"node-a", rig.db}, {"node-b", peer.db}} {
		if n := countRows(t, node.db, `SELECT COUNT(*) FROM iam_credentials
			WHERE id = 'revoked'`); n != 0 {
			t.Errorf("%s kept the token revoked a week and a day ago on the log's clock",
				node.name)
		}
		if n := countRows(t, node.db, `SELECT COUNT(*) FROM iam_credentials
			WHERE id IN ('live', 'another')`); n != 2 {
			t.Errorf("%s holds %d of the two live tokens", node.name, n)
		}
	}
	if a, b := estateOf(t, rig.db), estateOf(t, peer.db); a != b {
		t.Fatalf("two nodes a year apart on their batch clocks hold different "+
			"estates:\n node-a: %s\n node-b: %s", a, b)
	}
}

// enrolPipeline enrols a service account and returns its id.
func enrolPipeline(t *testing.T, rig *writeRig) string {
	t.Helper()
	person := uuid.Must(uuid.NewV7()).String()
	if err := rig.enrol(iamdomain.Creation{
		PersonID: person, Kind: iam.KindMachine, Stage: iam.StageActive,
		Name: "Release pipeline", Login: "release:pipeline",
		OpID: "enrol-pipeline", Reason: "a pipeline",
	}); err != nil {
		t.Fatalf("enrol: %v", err)
	}
	return person
}

// enrolPerson enrols a person whose first password link is open past every
// sweep here, and returns their id.
func enrolPerson(t *testing.T, rig *writeRig, login, seat, email string) string {
	t.Helper()
	person := uuid.Must(uuid.NewV7()).String()
	if err := rig.enrol(iamdomain.Creation{
		PersonID: person, Kind: iam.KindPerson, Stage: iam.StageActive,
		Name: login, Email: email, Login: login, Seat: rig.vacantSeat(seat),
		LinkExpiresAt: fleettime.StoredDeadline(time.Now().Add(365 * 24 * time.Hour)),
		OpID:          "enrol-" + login, Reason: "the joiner",
	}); err != nil {
		t.Fatalf("enrol %s: %v", login, err)
	}
	return person
}

// lastStoredAt is the broker's instant for the newest record on the rig's log,
// as the framework hands it to the applier.
func (r *writeRig) lastStoredAt() time.Time {
	r.t.Helper()
	last, err := r.log.End(r.t.Context())
	if err != nil {
		r.t.Fatalf("read the log's end: %v", err)
	}
	_, _, storedAt, ok, err := r.log.At(r.t.Context(), last)
	if err != nil || !ok {
		r.t.Fatalf("read record %d: %v (present %v)", last, err, ok)
	}
	return statelog.AppliedInstant(storedAt).UTC()
}

// setCredentials replaces a person's credentials with these and applies it.
func setCredentials(t *testing.T, rig *writeRig, person, opID string,
	credentials ...iamdomain.Credential) {

	t.Helper()
	if err := rig.during(func() error {
		_, err := rig.writer.SetCredentials(t.Context(), iamdomain.CredentialSet{
			PersonID: person, OpID: opID,
			Apply: func([]iamdomain.Credential) ([]iamdomain.Credential, error) {
				return credentials, nil
			},
		})
		return err
	}); err != nil {
		t.Fatalf("SetCredentials %s: %v", opID, err)
	}
}
