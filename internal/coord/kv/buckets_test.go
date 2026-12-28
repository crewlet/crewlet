package kv

import (
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

// THE TABLE, THE RATIONALE AND EVERY COUNT IN THE FILE ARE ONE ASSERTION.
//
// fleet.go says how many buckets there are three ways (the `open` table, the
// rationale that makes each bucket's retention a DECISION, and any comment
// stating a count) and they drift whenever a bucket is added and the prose is
// not. One test, because it is always that one failure, and it fails NAMING
// which of the three is behind.
func TestEveryBucketHasALifetimeClass(t *testing.T) {
	t.Parallel()
	src, err := os.ReadFile("fleet.go")
	if err != nil {
		t.Fatalf("read fleet.go: %v", err)
	}
	text := string(src)

	// (1) THE TABLE is the authority: it is what runs.
	rows := regexp.MustCompile(`\{&store\.\w+, \w+Suffix,`).FindAllString(text, -1)
	if len(rows) == 0 {
		t.Fatal("no bucket rows found in the open table: this test is measuring " +
			"its own regexp rather than the estate")
	}

	// AND THE ONE BUCKET OPENED APART, which a company may not have
	// ([pendingBucket]): OpenFleet names it and makes none.
	if !strings.Contains(text, "harnessPending: &pendingBucket{") {
		t.Fatal("OpenFleet no longer names the harness pending bucket apart from its table: count it where it went")
	}
	fields := []string{"harnessPending"}
	for _, row := range rows {
		fields = append(fields, regexp.MustCompile(`&store\.(\w+),`).FindStringSubmatch(row)[1])
	}

	// (2) THE RATIONALE names each bucket and why its retention is what it
	// is. An entry missing means a bucket whose lifetime nobody decided.
	rationale, ok := section(text, "// # Why ", "// Putting two of those in one bucket")
	if !ok {
		t.Fatal("the bucket rationale block is gone: it is what makes each " +
			"retention a decision rather than a default")
	}
	for _, field := range fields {
		if !strings.Contains(rationale, field) {
			t.Errorf("bucket %q is opened and has no entry in the "+
				"rationale: every bucket's retention is a decision, and one "+
				"with no entry is one nobody made", field)
		}
	}

	// (3) NO COMMENT IN THE FILE STATES A COUNT THAT DISAGREES, wherever it
	// sits: a sentence about the replica count can carry a bucket total too.
	words := map[string]int{
		"one": 1, "two": 2, "three": 3, "four": 4, "five": 5, "six": 6,
		"seven": 7, "eight": 8, "nine": 9, "ten": 10, "eleven": 11,
		"twelve": 12, "thirteen": 13, "fourteen": 14, "fifteen": 15,
		"sixteen": 16, "seventeen": 17, "eighteen": 18, "nineteen": 19,
		"twenty": 20, "twenty-one": 21, "twenty-two": 22, "twenty-three": 23,
		"twenty-four": 24, "twenty-five": 25, "twenty-six": 26, "twenty-seven": 27,
		"twenty-eight": 28, "twenty-nine": 29,
	}
	// ADJACENT AND PLURAL. "two of those in one bucket" is prose about a
	// pair, not a count of the estate, and a looser match measures the
	// English rather than the number.
	//
	// THE VOCABULARY RUNS PAST THE COUNT, so the number a comment states
	// today is itself one the gate reads: a list that stopped at the count
	// would pass the next comment written one bucket later unread.
	counts := regexp.MustCompile(`(?i)\b(one|two|three|four|five|six|seven|eight|nine|ten|eleven|twelve|thirteen|fourteen|fifteen|sixteen|seventeen|eighteen|nineteen|twenty(?:-(?:one|two|three|four|five|six|seven|eight|nine))?) buckets\b`)
	for _, m := range counts.FindAllString(text, -1) {
		word := strings.ToLower(regexp.MustCompile(`(?i)^[\w-]+`).FindString(m))
		n, known := words[word]
		if !known {
			continue
		}
		if n != len(fields) {
			t.Errorf("a comment says %q while the store opens %d buckets: "+
				"a reader learning this estate from the doc learns a number "+
				"the code disagrees with", strings.TrimSpace(m), len(fields))
		}
	}
	t.Logf("%d buckets, each with a rationale entry", len(fields))
}

// section returns the text between the first start and the following end.
func section(text, start, end string) (string, bool) {
	i := strings.Index(text, start)
	if i < 0 {
		return "", false
	}
	j := strings.Index(text[i:], end)
	if j < 0 {
		return "", false
	}
	return text[i : i+j], true
}

// A BUCKET THAT ALREADY EXISTS IS ADOPTED, AND THE READ-BACK SAYS SO.
//
// Every `bucket_retention_mismatch` line is computed from this fact:
// create-else-observe cannot apply a changed retention, so a node configured
// for one age against a bucket a peer made at another RUNS AT THE PEER'S,
// silently; a ledger bucket at a shorter age forgets a completion a
// redelivery can still reach.
//
// Two halves, two failures: an age read back as the one this node ASKED for
// hides every mismatch, and openBucket rewriting the bucket is a silent
// overwrite decided by boot order.
func TestAnAdoptedBucketKeepsItsOwnAgeAndReportsIt(t *testing.T) {
	t.Parallel()
	js := jsOf(embeddedNATS(t))
	name := fmt.Sprintf("adopt%d", bucketSeq.Add(1))
	const made, wanted = time.Minute, 5 * time.Minute

	if _, facts, err := openBucket(t.Context(), js, false, jetstream.KeyValueConfig{
		Bucket: name, TTL: made, Replicas: 1,
	}); err != nil {
		t.Fatalf("creating %s: %v", name, err)
	} else if facts.age != made {
		t.Fatalf("the bucket this node just created reports an age of %v, want %v: a "+
			"read-back that cannot see what it asked for cannot see a mismatch either",
			facts.age, made)
	}

	_, facts, err := openBucket(t.Context(), js, false, jetstream.KeyValueConfig{
		Bucket: name, TTL: wanted, Replicas: 1,
	})
	if err != nil {
		t.Fatalf("adopting %s: %v", name, err)
	}
	if facts.age != made {
		t.Errorf("the age in force on the adopted bucket reads as %v, want the %v it was "+
			"created with: this node asked for %v and a booting node does not rewrite "+
			"a bucket, so believing its own number is how a record's real horizon "+
			"stops being knowable", facts.age, made, wanted)
	}
}
