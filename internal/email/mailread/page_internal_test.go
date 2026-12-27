package mailread

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"golang.org/x/net/html"
)

// somePage is a page of tags and texts put together at random, most of them ended wrongly.
func somePage(random *rand.Rand, tags int) string {
	names := []string{
		"a", "b", "blockquote", "button", "center", "div", "em", "font", "form", "h1", "h2", "i", "li", "marquee", "nobr",
		"object", "ol", "option", "p", "pre", "select", "small", "span", "table", "tbody", "td", "td", "th", "tr", "tr", "u", "ul", "x-y",
	}
	var b strings.Builder
	for i := range tags {
		name := names[random.IntN(len(names))]
		switch random.IntN(8) {
		case 0, 1, 2:
			fmt.Fprintf(&b, "<%s id=n%d>", name, i)
		case 3:
			fmt.Fprintf(&b, "<%s>", name)
		case 4, 5:
			fmt.Fprintf(&b, "</%s>", name)
		case 6:
			b.WriteString([]string{"<br>", "<hr>", "<img id=x>", "<input id=y>", "</br>"}[random.IntN(5)])
		default:
			fmt.Fprintf(&b, "t%d ", i)
		}
	}
	return b.String()
}

// pageOf is source as it is read, and the tree of it: nil where the parser refuses one so
// deep.
func pageOf(t testing.TB, source string) (*page, *html.Node) {
	t.Helper()
	p := newPage(newReader())
	p.read(source)
	tree, err := p.tree()
	if err != nil {
		return p, nil
	}
	return p, tree
}

// texts lists every text of a tree with the elements around it.
func texts(n *html.Node, around string, name func(*html.Node) string) (all []string) {
	for c := range n.ChildNodes() {
		switch c.Type {
		case html.TextNode:
			all = append(all, around+" "+c.Data)
		case html.ElementNode:
			all = append(all, texts(c, around+"/"+name(c), name)...)
		}
	}
	return all
}

// TestAPageIsReadAsTheParserReadsIt holds that what is written for the parser gives the
// tree that the page itself does: every text in the same elements, in the same order.
func TestAPageIsReadAsTheParserReadsIt(t *testing.T) {
	t.Parallel()
	random := rand.New(rand.NewPCG(1, 2))
	for range 1_000 {
		source := somePage(random, 5+random.IntN(60))
		tree, err := html.Parse(strings.NewReader(source))
		if err != nil {
			t.Fatal(err)
		}
		want := texts(tree, "", func(n *html.Node) string {
			for _, a := range n.Attr {
				if a.Key == "id" {
					return n.Data + "#" + a.Val
				}
			}
			return n.Data + "#"
		})
		p, tree := pageOf(t, source)
		if tree == nil {
			t.Fatalf("%s\nis written too deep for the parser, which reads the page itself", source)
		}
		got := texts(tree, "", func(n *html.Node) string {
			s := p.startOf(n)
			return s.tag + "#" + s.id
		})
		if !slices.Equal(got, want) {
			t.Fatalf("%s\nis read as\n%s\nand not as\n%s", source, strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
		if p.broken != "" {
			t.Fatalf("%s\nis said to be %s", source, p.broken)
		}
	}
}

// TestADoctypeIsReadAsBrowsersDo holds which pages are read by the rules of old, as Chromium
// 160 has it.
func TestADoctypeIsReadAsBrowsersDo(t *testing.T) {
	t.Parallel()
	for doctype, old := range map[string]bool{
		`<!doctype html>`: false, `<!DOCTYPE HTML>`: false, "<!DOCTYPE\r\nhtml" + strings.Repeat(" ", 3_000) + ">": false,
		`<!DOCTYPE html SYSTEM "about:legacy-compat">`: false,
		`<!DOCTYPE html PUBLIC "-//W3C//DTD XHTML 1.0 Transitional//EN" "http://www.w3.org/TR/xhtml1/DTD/xhtml1-transitional.dtd">`: false,
		`<!DOCTYPE HTML PUBLIC "-//W3C//DTD HTML 4.01//EN" "http://www.w3.org/TR/html4/strict.dtd">`:                                false,
		`<!DOCTYPE HTML PUBLIC '-//W3C//DTD HTML 4.01 Transitional//EN' "http://www.w3.org/TR/html4/loose.dtd" x>`:                  false,
		`<!DOCTYPE html PUBLIC "x">`: false,

		`<!DOCTYPE HTML PUBLIC "-//W3C//DTD HTML 4.01 Transitional//EN">`: true, `<!DOCTYPE HTML PUBLIC "-//IETF//DTD HTML//EN" "x">`: true,
		`<!DOCTYPE HTML PUBLIC "-//W3C//DTD HTML 3.2 Final//EN">`: true, `<!DOCTYPE foo>`: true, `<!DOCTYPE>`: true, `<!DOCTYPE html foo>`: true,
		`<!DOCTYPE html PUBLIC>`: true, `<!DOCTYPE html PUBLIC "x>`: true, `<!DOCTYPE html PUBLIC "x" y>`: true, `<!DOCTYPE html SYSTEM x>`: true,
		`<!DOCTYPE html SYSTEM "http://www.ibm.com/data/dtd/v11/ibmxhtml1-transitional.dtd">`: true,
	} {
		if got := isOld(doctype); got != old {
			t.Errorf("%.80s is read by the rules of old: %t", doctype, got)
		}
	}
}

func nodes(n *html.Node) (count, depth int) {
	for c := range n.ChildNodes() {
		k, d := nodes(c)
		count, depth = count+k, max(depth, d)
	}
	return count + 1, depth + 1
}

// TestATreeStaysSmall holds that no page makes a tree larger than its share, whatever the
// parser opens anew in it.
func TestATreeStaysSmall(t *testing.T) {
	t.Parallel()
	random := rand.New(rand.NewPCG(3, 4))
	grown := 0
	for range 300 {
		// A piece that may leave elements for the parser to open anew, many times, and
		// then as many paragraphs in which it would.
		piece := somePage(random, 2+random.IntN(12))
		var b strings.Builder
		for i := range 300 {
			b.WriteString(strings.ReplaceAll(piece, "id=n", fmt.Sprintf("id=n%d-", i)))
		}
		b.WriteString(strings.Repeat("<p>x", 2_000))
		p, tree := pageOf(t, b.String())
		if tree == nil {
			continue // the parser makes none of one so deep
		}
		grown++
		if count, depth := nodes(tree); count > 2*maxNodes || depth > 2_000 {
			t.Fatalf("300 times %s\nand 2,000 paragraphs make %d nodes, %d deep, with room for %d", piece, count, depth, p.room)
		}
	}
	if grown < 150 {
		t.Errorf("only %d of 300 pages had a tree to look at", grown)
	}
}
