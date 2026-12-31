package config

import (
	"errors"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/coord"
)

// AN ADDRESS AN INTEGRATION'S STATUS RECORDS EXACTLY IS BOUNDED, by each
// field's validator and in the artifact alike: every external address at
// MaxExternalURLLength characters as written. The status keeps the vendors'
// address whole, so these bounds give that record a widest form (internal/integration's TestTheWidestStatusFitsItsBound).
// Characters, not bytes, as the schema counts them.
//
// Mutation: drop a field's check, or
// set a tag's maxlen to a figure the constant does not carry, and it fails.
func TestAnAddressAStatusKeepsExactIsBoundedWhereTheSchemaSaysSo(t *testing.T) {
	t.Parallel()
	at := func(prefix string, n int) string { return prefix + strings.Repeat("é", n-len(prefix)) }
	bound := "at most 2048"
	for name, validate := range map[string]func(raw string) error{
		"api.external_url": func(raw string) error {
			return (&API{ExternalURL: raw}).validateExternalURL(field("api"), true)
		},
		"api.public.external_url": func(raw string) error {
			return (&APIPublic{Port: 8443, ExternalURL: raw}).validate(field("public"), true)
		},
		"api.artifacts.external_url": func(raw string) error {
			return (&APIArtifacts{Port: 8001, ExternalURL: raw}).validate(field("artifacts"),
				&API{ExternalURL: "https://crewlet.example.com"}, true)
		},
	} {
		if err := validate(at("https://e.example/", MaxExternalURLLength)); err != nil &&
			strings.Contains(err.Error(), bound) {
			t.Errorf("%s of %d characters = %v, want it within its bound", name, MaxExternalURLLength, err)
		}
		if err := validate(at("https://e.example/", MaxExternalURLLength+1)); err == nil ||
			!strings.Contains(err.Error(), bound) {
			t.Errorf("%s of %d characters = %v, want it refused at its bound", name, MaxExternalURLLength+1, err)
		}
	}
	for _, c := range []struct {
		tier       Tier
		def, field string
		bound      int
	}{
		{TierBootstrap, "API", "external_url", MaxExternalURLLength},
		{TierBootstrap, "APIPublic", "external_url", MaxExternalURLLength},
		{TierBootstrap, "APIArtifacts", "external_url", MaxExternalURLLength},
	} {
		defs, _ := schemaDoc(t, c.tier)["$defs"].(map[string]any)
		def, _ := defs[c.def].(map[string]any)
		props, _ := def["properties"].(map[string]any)
		prop, _ := props[c.field].(map[string]any)
		bound := prop["maxLength"]
		for _, branch := range anyOf(prop) {
			if own, _ := branch.(map[string]any); own["maxLength"] != nil {
				bound = own["maxLength"]
			}
		}
		if got, _ := bound.(float64); int(got) != c.bound {
			t.Errorf("%s.%s: the schema bounds it at %v, the validator at %d", c.def, c.field, bound, c.bound)
		}
	}
}

// AN OBJECT STORE FITS THE FLEET'S RECORD OF IT: the endpoint, the bucket and
// the prefix are each refused past their bound, naming the field, where the
// schema bounds them too, and one that JSON writes at length is refused once
// it takes more than the record holds of a store. One mistake is told once.
//
// Mutation: drop the prefix from checkObjectIdentity, raise MaxS3PrefixLength
// to 4096, count the store's characters in place of its bytes as recorded, or
// judge the record too where a field is past its bound, and it fails.
func TestAnObjectStoreFitsTheFleetsRecordOfIt(t *testing.T) {
	t.Parallel()
	if MaxRecordedStoreBytes != coord.MaxObjectBackendBytes {
		t.Fatalf("a store is refused past %d bytes, and the fleet's record holds %d of one", MaxRecordedStoreBytes,
			coord.MaxObjectBackendBytes)
	}
	wide := func(prefix string, n int) string { return prefix + strings.Repeat("a", n-len(prefix)) }
	widest := S3Bucket{Endpoint: wide("http://", MaxExternalURLLength), Region: "us-east-1",
		Bucket: wide("", MaxS3BucketLength), Prefix: wide("", MaxS3PrefixLength)}
	if err := errors.Join(checkObjectIdentity(field("s3"), widest),
		checkS3Endpoint(field("endpoint"), widest.Endpoint)); err != nil {
		t.Errorf("an S3 store at every bound = %v, want it within them", err)
	}
	for name, past := range map[string]S3Bucket{
		"endpoint": {Endpoint: widest.Endpoint + "a"},
		"bucket":   {Bucket: widest.Bucket + "a"},
		"prefix":   {Prefix: widest.Prefix + "a"},
	} {
		if err := checkObjectIdentity(field("s3"), past); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("an S3 %s past its bound = %v, want it refused naming the field", name, err)
		}
	}
	if err := checkObjectIdentity(field("s3"), S3Bucket{Prefix: wide("", 3*MaxRecordedStoreBytes)}); err == nil ||
		strings.Contains(err.Error(), "record") {
		t.Errorf("a prefix far past its bound = %v, want it refused for that alone, not for the record's too", err)
	}
	// JSON writes each of these as six bytes.
	spelled := func(n int) S3Bucket {
		return S3Bucket{Region: "us-east-1", Bucket: "files", Prefix: strings.Repeat("&", n)}
	}
	recorded, err := StoreObjects{Backend: ObjectBackendS3, S3: spelled(0)}.Recorded()
	if err != nil {
		t.Fatal(err)
	}
	fits := (MaxRecordedStoreBytes - len(recorded) - len(`,"prefix":""`)) / len(`\u0026`)
	if err := checkObjectIdentity(field("s3"), spelled(fits)); err != nil {
		t.Errorf("a store that takes what the record holds = %v, want it taken", err)
	}
	if err := checkObjectIdentity(field("s3"), spelled(fits+1)); err == nil || !strings.Contains(err.Error(), "record") {
		t.Errorf("a store past what the record holds = %v, want it refused saying so", err)
	}
	for f, bound := range map[string]int{"endpoint": MaxExternalURLLength, "bucket": MaxS3BucketLength,
		"prefix": MaxS3PrefixLength} {
		defs, _ := schemaDoc(t, TierBootstrap)["$defs"].(map[string]any)
		def, _ := defs["S3Bucket"].(map[string]any)
		props, _ := def["properties"].(map[string]any)
		prop, _ := props[f].(map[string]any)
		schema := prop["maxLength"]
		for _, branch := range anyOf(prop) {
			if own, _ := branch.(map[string]any); own["maxLength"] != nil {
				schema = own["maxLength"]
			}
		}
		if got, _ := schema.(float64); int(got) != bound {
			t.Errorf("S3Bucket.%s: the schema bounds it at %v, the validator at %d", f, schema, bound)
		}
	}
}
