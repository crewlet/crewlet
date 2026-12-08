package main

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/authapi"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/httpx/httpxtest"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iamdomain"
)

// A FOUNDER-SEEDED NODE HOLDS NO ADMIN TOKEN, END TO END: a real node whose Tier
// A carries no api.auth.tokens entry, only the founder seed and the operate
// grant. The first person redeems the link whatever runs the engine minted and
// signs in as admin on their seat; the directory then holds them alone, this
// node lists no Tier A token, and no bearer reaches an administrative route.
//
// Mutation: drop the seed step from the publish, and the link never opens.
func TestAFounderSeededNodeHoldsNoAdminToken(t *testing.T) {
	// NOT PARALLEL, for the first person's case's reason.
	port := reservePort(t)
	boot := bootstrapFor(t, port)
	boot.API.Auth.Tokens = nil
	raw := make([]byte, 32)
	_, _ = rand.Read(raw)
	secret := base64.RawURLEncoding.EncodeToString(raw)
	digest := sha256.Sum256([]byte(secret))
	link := uuid.Must(uuid.NewV7()).String()
	boot.API.Auth.Founder = config.FounderSeed{Email: "jane@example.com", Seat: "founder",
		InvitationID: link, InvitationSHA256: hex.EncodeToString(digest[:])}
	operate := sha256.Sum256([]byte("an-operate-credential-of-forty-characters"))
	boot.Operate = config.Operate{CredentialSHA256: hex.EncodeToString(operate[:]),
		AllowedSources: []string{"127.0.0.0/8"}, BackupDir: t.TempDir()}
	if err := boot.Validate(); err != nil {
		t.Fatalf("a Tier A with a founder seed and no token is refused: %v", err)
	}
	e := startFreshNode(t, boot)
	base := "http://127.0.0.1:" + strconv.Itoa(port)
	client := httpxtest.Pool(t)

	// THE SEEDED LINK OPENS, issued by the node's own publish of the company.
	opens := func() bool {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet,
			base+"/auth/invite/"+link, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set(authapi.InviteSecretHeader, secret)
		res, err := client.Do(req)
		if err != nil {
			return false
		}
		res.Body.Close()
		return res.StatusCode == http.StatusOK
	}
	eventually(t, "the seeded invitation to open", func() bool { return true }, opens)

	const password = "a-perfectly-fine-passphrase"
	redemption, _ := json.Marshal(map[string]string{
		"secret": secret, "login": "jane.founder", "name": "Jane Founder", "password": password,
	})
	if status, body := post(t, client, base+"/auth/invite/"+link, redemption); status != http.StatusOK {
		t.Fatalf("the redemption answered %d: %s", status, body)
	}
	who := signedIn(t, client, base, "jane.founder", password)
	if who.Seat != "founder" || !slices.Contains(who.Grants, iam.GrantAdmin) {
		t.Fatalf("the founder is %+v, want admin on the seat founder", who)
	}

	// NOTHING ELSE HOLDS A WAY IN: the directory holds the founder alone, no
	// service account and no token, and this node lists no Tier A token.
	page, err := e.IAM().People(t.Context(), iamdomain.PeopleQuery{})
	if err != nil {
		t.Fatalf("read the directory: %v", err)
	}
	if len(page.People) != 1 || page.People[0].Kind != iam.KindPerson ||
		page.People[0].ID != who.Person {
		t.Fatalf("the directory holds %+v, want the founder alone", page.People)
	}
	tokens, err := e.IAM().Credentials(t.Context(), who.Person)
	if err != nil {
		t.Fatalf("read the founder's credentials: %v", err)
	}
	for _, c := range tokens {
		if c.Method == iamdomain.MethodToken {
			t.Errorf("the founder holds a machine token nobody minted: %+v", c)
		}
	}
	if len(boot.API.Auth.Tokens) != 0 {
		t.Fatal("the fixture carries a Tier A token")
	}
	for _, bearer := range []string{cliFixtureToken, "an-operate-credential-of-forty-characters", secret} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, base+"/iam/people", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+bearer)
		res, err := client.Do(req)
		if err != nil {
			t.Fatalf("GET /iam/people: %v", err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusUnauthorized {
			t.Errorf("a bearer that is no person's session read the directory: %d", res.StatusCode)
		}
	}
}
