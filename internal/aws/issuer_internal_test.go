package aws

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	awssdk "github.com/aws/aws-sdk-go-v2/aws"
)

// AN AGENT'S SESSION IS ISSUED ONCE AND KEPT WHILE IT LASTS what a caller asks:
// the lives the engine asks of AWS (10 minutes at a launch, 5 at a tool) are
// served from one issue, and a session that would run short is issued again.
func TestTheIssuerKeepsASessionWhileItLasts(t *testing.T) {
	t.Parallel()
	var issued atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		exp := time.Now().Add(15 * time.Minute).UTC().Format(time.RFC3339)
		body, _ := io.ReadAll(r.Body)
		if r.URL.Path == "/sessions" {
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"credentialSet": []any{map[string]any{
				"credentials": map[string]any{"accessKeyId": "ASIABROKER", "secretAccessKey": "s",
					"sessionToken": "broker", "expiration": exp}}}})
			return
		}
		form, _ := url.ParseQuery(string(body))
		if form.Get("RoleArn") != "arn:aws:iam::123456789012:role/crewlet/acme/seat/crewlet-acme-"+SeatSlug("sre") {
			t.Errorf("assumed %q", form.Get("RoleArn"))
		}
		n := issued.Add(1)
		_, _ = fmt.Fprintf(w, `<AssumeRoleResponse><AssumeRoleResult><Credentials><AccessKeyId>ASIASEAT%d</AccessKeyId>`+
			`<SecretAccessKey>x</SecretAccessKey><SessionToken>t</SessionToken><Expiration>%s</Expiration>`+
			`</Credentials></AssumeRoleResult></AssumeRoleResponse>`, n, exp)
	}))
	defer srv.Close()
	client := newClient(mustConnection(t), srv.Client(), srv.URL)
	clock := time.Now()
	i := &Issuer{now: func() time.Time { return clock }}
	ctx := context.Background()
	first, err := i.session(ctx, client, "sre", 10*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if again, _ := i.session(ctx, client, "sre", 5*time.Minute); again.AccessKeyID != first.AccessKeyID || issued.Load() != 1 {
		t.Errorf("a held session was issued again: %d issues", issued.Load())
	}
	clock = clock.Add(11 * time.Minute)
	if renewed, _ := i.session(ctx, client, "sre", 5*time.Minute); renewed.AccessKeyID == first.AccessKeyID || issued.Load() != 2 {
		t.Errorf("a session running short was kept: %d issues", issued.Load())
	}
	if _, err := i.session(ctx, client, "sre", 50*time.Minute); err == nil {
		t.Error("a life longer than a session was promised")
	}
	clock = clock.Add(time.Hour) // past the end AWS names, which counts from its own clock
	if late, err := i.session(ctx, client, "sre", 5*time.Minute); late.AccessKeyID != "" || !errors.Is(err, ErrUnread) || !Passes(err) {
		t.Errorf("a session already over was taken: %v, %v", late.AccessKeyID != "", err)
	}
}

// A SESSION LACKING ANY OF ITS FOUR PARTS IS AN ANSWER NOT READ, whichever it lacks:
// held, it would be handed out for as long as it seems good.
//
// Mutation: leave any one part unasked.
func TestASessionIsTakenWholeOrNotAtAll(t *testing.T) {
	t.Parallel()
	whole := awssdk.Credentials{AccessKeyID: "ASIASEAT", SecretAccessKey: "x", SessionToken: "t", Expires: time.Now()}
	if err := wholeSession(whole); err != nil {
		t.Errorf("a whole session = %v, want it taken", err)
	}
	for name, without := range map[string]func(*awssdk.Credentials){
		"access key ID":     func(c *awssdk.Credentials) { c.AccessKeyID = "" },
		"secret access key": func(c *awssdk.Credentials) { c.SecretAccessKey = "" },
		"session token":     func(c *awssdk.Credentials) { c.SessionToken = "" },
		"expiration":        func(c *awssdk.Credentials) { c.Expires = time.Time{} },
	} {
		part := whole
		without(&part)
		if err := wholeSession(part); !errors.Is(err, ErrUnread) || !strings.Contains(err.Error(), name) || !Passes(err) {
			t.Errorf("a session without its %s = %v, want it not read, naming the part", name, err)
		}
	}
}
