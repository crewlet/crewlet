package search_test

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/search"
	"github.com/crewlet/crewlet/internal/textindex"
)

// analyzedAs is what the analyzer reads of analyzerSample, digested, at each derivation the keyword indexes were
// built at: what a page, an item and a message are ranked by, and the words alone a change is matched by.
var analyzedAs = map[int]struct{ ranked, matched string }{
	5: {
		ranked:  "75c28cda938304bc66d81c5703be9fd94f7305dbdfe0b370b202459e63bb4278",
		matched: "5a6872fc4832c8556081986f69c1ca4f16b1814ca398dee3ed98e06b647d8db2",
	},
}

// A CHANGED ANALYZER REBUILDS ITS INDEXES. A row an older analyzer wrote is under words no query asks for, and
// nothing else says so: the search answers as if nobody had written it. So what the analyzer reads of one sample is
// recorded beside [search.IndexDerivation], which has the knowledge base's index derive every row again; and the
// change that moves it owes chat's index, and where it moves a word the changes', a node migration that empties it.
//
// Mutation: change any rule of internal/textindex's analyzer, and this goes red naming what to do.
func TestAChangedAnalyzerRebuildsItsIndexes(t *testing.T) {
	t.Parallel()
	sample := analyzerSample()
	entries, length := textindex.Analyze(sample)
	if len(entries) < 1_500 {
		t.Fatalf("the sample holds %d terms, too few to try the rules", len(entries))
	}
	ranked, matched := sha256.New(), sha256.New()
	fmt.Fprintln(ranked, length)
	for _, e := range entries {
		fmt.Fprintf(ranked, "%q %d %q\n", e.Term, e.Freq, e.Forms)
	}
	fmt.Fprintf(matched, "%q", textindex.Terms(sample))
	built := analyzedAs[search.IndexDerivation]
	if got := hex.EncodeToString(ranked.Sum(nil)); got != built.ranked {
		t.Errorf("the analyzer reads the sample as %s, and the indexes of derivation %d hold what one that read it as "+
			"%q wrote. Raise search.IndexDerivation, add a node migration that empties the chat index (0096 is one), and "+
			"record the new digest under the new derivation", got, search.IndexDerivation, built.ranked)
	}
	if got := hex.EncodeToString(matched.Sum(nil)); got != built.matched {
		t.Errorf("the analyzer reads the words of the sample as %s, and the change index holds what one that read them "+
			"as %q wrote. Add a node migration that empties it too (0094 is one), and record the new digest", got,
			built.matched)
	}
}

// analyzerSample is a text some word of which reads otherwise under any one rule changed: every ending the stemmer
// takes on words of several shapes, its irregular words and the openings it keeps whole, and each script, accent,
// mark, width and break the tokenizer tells apart.
func analyzerSample() string {
	const (
		openings = "act al anim bat big bl can care cb commun deploy dis en fail fee fluff gener hop inter lat lie log " +
			"nat norm notif oper organ play proc pow rat re run say sen sk st sy tel tr univers vi we yell"
		endings = "- s es sses ies ied us ss eed eedly ed edly ing ingly ying ational fulness iveness ization ousness " +
			"bility lessly tional alism ality ation ently fully ivity ogist ously ably ally ancy ator ency izer bly logy " +
			"ogy ly tly alize ative icate icity ical ness ful ement able ance ence ible ment ant ate ent ion sion tion " +
			"ism ity ive ize ous al er ic e le ll bb dd y ey ification"
		words = "skis skies idly gently ugly early only singly sky news howe atlas cosmos bias andes this thus " +
			"inning outing canning herring earring evening innings proceed exceed succeed proceeds exceeded succeeding " +
			"paste pasted past dying lying tying cpus gpus vms prs clis creation creations failure failures failed " +
			"accountable accounts authority authors businesses busy containers contained conversion conversation " +
			"customers customs department departed engineering engines identical identity importance important imported " +
			"initiative initially integrity integration objective objects person personal position positive production " +
			"productive products responsible response several severity terminal terminated emergency arsenal later " +
			"lateral laterally informativeness operationally conditionally applicational added egging offing " +
			"stubbed budding tagged trimmed planning stopped stirred submitted fixed boxing timetabled generalized " +
			"roughly freshly weekly " +
			"k8s v2 2026 x1 a b deploy-pipeline work_items don't e.g. " +
			"https://docs.example.com/guides:8080/v1.27.0 a--b c...d e::f __g__ h@i j#k l+m Café-Bar 看config.yaml文件"
		scripts = "Café cafe\u0301 ÜBER naïve Søren Łukasz Straße Þór Æsir œuvre ħaż ŧ ıI İstanbul đ ð Ǿ ǽ " +
			"ΑΘΗΝΑ Αθήνα ΟΔΟΣ οδός ﬁnd ＡＷＳ １２３ ² ½ № Мой ёлка їжак " +
			"कि हिन्दी में বাংলা தமிழ் كَتَبَ كتب שָׁלוֹם שלום ქართული አማርኛ " +
			"集群管理 集群 请 看 集群。管理 Kubernetes集群v2用 2026年12月 " +
			"サーバーを ｻｰﾊﾞｰ ﾊﾟｽ ひらがな 서버를 " +
			"น้ำแข็ง ພາສາລາວ ភាសាខ្មែរ မြန်မာ \u0301ab \u094dcd"
	)
	var b strings.Builder
	for _, opening := range strings.Fields(openings) {
		for _, ending := range strings.Fields(endings) {
			b.WriteString(opening + strings.TrimPrefix(ending, "-") + " ")
		}
	}
	// A word past the longest kept, cut where it ends like an English one, one cut inside a character, and a
	// character under more marks than it keeps.
	b.WriteString(words + " " + scripts + " " + strings.Repeat("bad", 21) + "sly " + strings.Repeat("ж", 40) + " ก" +
		strings.Repeat("\u0e48", 12) + "ข")
	return b.String()
}
