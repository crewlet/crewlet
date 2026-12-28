package engine

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/sourcetree"
)

// THE PAGE'S VOLUME ARITHMETIC IS THE ENGINE'S. deployment.md states what the
// state logs get from a volume: their ask once every derived ask is clamped, and
// the free space above which none is scaled down. Each is a product of
// [StreamBudgetShare], [MinDomainCeiling], every domain's Tier A ask, the
// broker's grant ([embeddedShareNum] over [embeddedShareDen]) and the object
// bucket's reservation ([derivedObjectsReservation]), spent BEFORE the logs are
// sized. So each is COMPUTED here and looked for in the page, wrapped whitespace
// folded, and a change to any input fails naming the figure the page must now
// say. A fresh node's minimum is [BrokerFloor]'s, whose test holds the guide's
// table, so it is not stated again here.
func TestThePagesStateTheVolumeArithmeticTheEngineSizesBy(t *testing.T) {
	t.Parallel()
	domains := registeredDomains()
	count := numberWord(t, len(domains))

	// What the logs ask for together on a volume with `free` bytes free.
	asks := func(free int64) int64 {
		var total int64
		for _, domain := range domains {
			ceiling, err := tierACeiling(config.Stream{}, domain, free)
			if err != nil {
				t.Fatalf("tierACeiling(%s): %v", domain.Name(), err)
			}
			total += ceiling.Bytes
		}
		return total
	}

	// THE POOL A FIRST BOOT DIVIDES, nothing set: the broker's share of the
	// volume, less the nats object bucket's derived reservation (none with
	// the objects in S3), times [StreamBudgetShare].
	pool := func(free int64, bucket bool) int64 {
		limit := free / embeddedShareDen * embeddedShareNum
		if bucket {
			limit -= derivedObjectsReservation(limit, 0)
		}
		return int64(float64(limit) * StreamBudgetShare)
	}

	// THE FULL ASK: what the logs ask for together once every derived ask
	// has reached its clamp — which is a plateau, and the sum at twice the
	// free space is how this tells one from a sum still growing.
	const big = int64(1) << 40
	full := asks(big)
	if grown := asks(2 * big); grown != full {
		t.Fatalf("the logs ask for %d bytes at %d free and %d at twice that: a "+
			"derived ask is not clamped, so \"at their clamps\" names nothing "+
			"and the pages' threshold has no value", full, big, grown)
	}
	fullAsk := gibWords(t, full)

	// THE THRESHOLD: the least whole number of GiB free whose pool holds the
	// full ask — searched, because the bucket's reservation has regimes of
	// its own and an inverse written here would restate them.
	threshold := func(bucket bool) int64 {
		free := int64(1)
		for pool(free*gib, bucket) < full {
			free++
		}
		return free
	}
	withBucket, inS3 := threshold(true), threshold(false)
	shareWords := fractionWords(t, float64(pool(withBucket*gib, true))/float64(withBucket*gib))
	s3Words := fractionWords(t, float64(pool(inS3*gib, false))/float64(inS3*gib))

	const page = "docs/guides/deployment.md"
	text := foldedPage(t, page)
	for _, phrase := range []string{
		// THE COUNT WHERE THE PAGE FIRST SAYS IT: two branches each
		// adding a log can merge to the wrong word cleanly.
		fmt.Sprintf("The engine keeps %s ordered logs on the stream", count),
		shareWords + " of the free space",
		fmt.Sprintf("less than about %d GiB free", withBucket),
		// THE SUM, which the page gives in place of the threshold's
		// share; the threshold and the share are held above and below.
		fmt.Sprintf("the %s ask for %s:", count, fullAsk),
		fmt.Sprintf("%s of the free space, so from about %d GiB", s3Words, inS3),
	} {
		if !strings.Contains(text, phrase) {
			t.Errorf("%s does not say %q. The engine sizes the %s logs into %s of the "+
				"free space (%s with the objects in S3): they ask for %s at their "+
				"clamps, so nothing is scaled from about %d GiB free (%d in S3)",
				page, phrase, count, shareWords, s3Words, fullAsk, withBucket, inS3)
		}
	}
}

// THE ACCOUNT'S LIST OF THE LOGS IS THE REGISTER'S. An operator scopes an
// external broker's credential from that sentence, and a log is added or retired
// far from the page: both ways, so neither leaves the list behind.
func TestTheGuidesListOfAnAccountsLogsIsTheRegisters(t *testing.T) {
	t.Parallel()
	const page = "docs/guides/deployment.md"
	lead := fmt.Sprintf("the %s state-log domain streams (", numberWord(t, len(registeredDomains())))
	_, rest, found := strings.Cut(foldedPage(t, page), lead)
	list, _, closed := strings.Cut(rest, ")")
	if !found || !closed {
		t.Fatalf("%s does not list %q", page, lead)
	}
	listed := strings.Split(strings.ReplaceAll(list, "`", ""), ", ")
	slices.Sort(listed)
	if want := slices.Sorted(slices.Values(registeredLogs())); !slices.Equal(listed, want) {
		t.Errorf("%s lists the logs a node creates as\n%v\nand this build registers\n%v", page, listed, want)
	}
}

// foldedPage is a docs page with every run of whitespace folded to one space,
// so a phrase the page wraps across lines is still one phrase.
func foldedPage(t *testing.T, rel string) string {
	t.Helper()
	body, err := os.ReadFile(filepath.Join(sourcetree.Root(t), filepath.FromSlash(rel)))
	if err != nil {
		t.Fatalf("read %s: %v", rel, err)
	}
	return strings.Join(strings.Fields(string(body)), " ")
}

// gibWords renders a byte count in GiB as the pages write it: a whole number,
// one decimal for a whole number of half GiB (the identity log's 512 MiB), or
// the sixths and twenty-fourths below. A finer count fails rather than being
// rounded, because a page would have to round it too and none has decided how.
func gibWords(t *testing.T, bytes int64) string {
	t.Helper()
	switch {
	case bytes%gib == 0:
		return fmt.Sprintf("%d GiB", bytes/gib)
	case bytes%(gib/2) == 0:
		return fmt.Sprintf("%.1f GiB", float64(bytes)/float64(gib))
	case (6*bytes+6)%gib < 12:
		// A WHOLE NUMBER OF SIXTHS, to the byte a floored two-thirds ask
		// leaves: the code log asks two thirds of the mutation log's, and
		// the half-GiB logs add halves, so a sum ends in a sixth, which the
		// pages write as the vulgar fraction [gibText] spells (165⅔).
		return gibText(bytes) + " GiB"
	case (24*bytes+24)%gib < 48:
		// A WHOLE NUMBER OF TWENTY-FOURTHS: the access log's 128 MiB, an
		// eighth, beside a sum in sixths. No vulgar fraction spells it, so
		// the pages write it to one decimal, as [gibText] does (165.9).
		return gibText(bytes) + " GiB"
	}
	t.Fatalf("%d bytes is no whole or half GiB; teach gibWords and the pages "+
		"the figure the arithmetic now leaves", bytes)
	return ""
}

// fractionWords is the share of the free space the logs are sized into, as the
// pages say it.
func fractionWords(t *testing.T, share float64) string {
	t.Helper()
	// FIVE EIGHTHS OF WHAT THE BROKER LEAVES ([StreamBudgetShare]): of three
	// quarters less the bucket's quarter that is 45/128 of the free space,
	// and of three quarters 15/32, which the pages give as percentages.
	switch share {
	case 0.3515625:
		return "about 35 %"
	case 0.46875:
		return "about 47 %"
	}
	t.Fatalf("the logs are sized into %v of the free space, which the pages "+
		"have no words for; say it there and here", share)
	return ""
}

// numberWord is how the pages count the state logs.
func numberWord(t *testing.T, n int) string {
	t.Helper()
	words := []string{"zero", "one", "two", "three", "four", "five", "six",
		"seven", "eight", "nine", "ten", "eleven", "twelve", "thirteen", "fourteen", "fifteen"}
	if n < 0 || n >= len(words) {
		t.Fatalf("%d state logs: numberWord cannot say it", n)
	}
	return words[n]
}
