package mailread

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"golang.org/x/net/html"
)

// plain are elements of every kind that a page has, with some that hold nothing but text, and
// drawn are elements with drawings among them, in which those hold more.
var (
	plain = pieces{
		names: "a b blockquote button center div em font form h1 h2 i li marquee nobr object ol option p pre select small span " +
			"table tbody td td th tr tr u ul x-y details noscript template",
		whole: "<br>|<hr>|<img id=x>|<input id=y>|<embed id=z>|</br>|<g/>|<title>t</title>|<style>t</style>|<textarea><b>t</textarea>|<iframe><b>t</iframe>",
	}
	drawn = pieces{
		names: "a b blockquote div em font h1 li marquee nobr object p select small span table tbody td tr ul x-y " +
			"desc foreignObject g g math mi svg svg svg template",
		whole: "<br>|<hr>|<img id=x>|<embed id=z>|</br>|</p>|<svg/>|<g/>|<font color=red>|<![CDATA[t]]>",
	}
)

type pieces struct{ names, whole string }

// page is a page of tags and texts put together at random, most of them ended wrongly.
func (p pieces) page(random *rand.Rand, tags int) string {
	names, whole := strings.Fields(p.names), strings.Split(p.whole, "|")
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
			b.WriteString(whole[random.IntN(len(whole))])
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

// texts lists every text of a tree with the elements around it. of is the name of an
// element, and the text in it that does not stand in the tree.
func texts(n *html.Node, around string, of func(*html.Node) (name, text string)) (all []string) {
	goes := false // whether the last one is a text right in n, on which another goes that a comment parts from it
	for c := range n.ChildNodes() {
		switch c.Type {
		case html.TextNode:
			if goes {
				all[len(all)-1] += c.Data
				continue
			}
			all, goes = append(all, around+" "+c.Data), true
			continue
		case html.ElementNode:
			name, text := of(c)
			if text != "" {
				all = append(all, around+"/"+name+" "+text)
			}
			all = append(all, texts(c, around+"/"+name, of)...)
			goes = false
		}
	}
	return all
}

// TestAPageIsReadAsTheParserReadsIt holds that what is written for the parser gives the
// tree that the page itself does: every text in the same elements, in the same order.
func TestAPageIsReadAsTheParserReadsIt(t *testing.T) {
	t.Parallel()
	random := rand.New(rand.NewPCG(1, 2))
	for i := range 2_000 {
		source := []pieces{plain, drawn}[i%2].page(random, 5+random.IntN(60))
		tree, err := html.ParseWithOptions(strings.NewReader(source), html.ParseOptionEnableScripting(false))
		if err != nil {
			t.Fatal(err)
		}
		want := texts(tree, "", func(n *html.Node) (name, text string) {
			for _, a := range n.Attr {
				if a.Key == "id" {
					return strings.ToLower(n.Data) + "#" + a.Val, ""
				}
			}
			return strings.ToLower(n.Data) + "#", ""
		})
		p, tree := pageOf(t, source)
		if tree == nil {
			t.Fatalf("%s\nis written too deep for the parser, which reads the page itself", source)
		}
		got := texts(tree, "", func(n *html.Node) (name, text string) {
			s := p.startOf(n)
			return strings.ToLower(s.tag) + "#" + s.id, s.text
		})
		if !slices.Equal(got, want) {
			t.Fatalf("%s\nis read as\n%s\nand not as\n%s", source, strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
		if p.broken != "" {
			t.Fatalf("%s\nis said to be %s", source, p.broken)
		}
	}
}

// TestWhereTheParserIsNotABrowser holds the structures that this package mends, because the
// parser does not see every tag, or does not know what a browser does.
func TestWhereTheParserIsNotABrowser(t *testing.T) {
	t.Parallel()
	for source, want := range map[string]string{
		"<table><caption>a<th id=x>b":                    "/html/body/table/tbody/tr/th b",
		"<p>a<b><plaintext><i>b":                         "/html/body/plaintext/b <i>b",
		"<svg><head>b":                                   "/html/body b",
		"<svg><body hidden>b":                            "/html/body b",
		"<template><body hidden></template><p>b":         "/html/body/p b",
		"<math><annotation-xml encoding=x><p>b":          "/html/body/p b",
		`<svg><font face="a">b`:                          "/html/body/font b",
		"<svg><font>b":                                   "/html/body/svg/font b",
		"<svg><image>a</image></svg><image>b":            "/html/body b",
		"<iframe>&lt;<p></iframe>b":                      "/html/body b",
		"<math><annotation-xml encoding=TEXT/html>b<p>b": "/html/body/math/annotation-xml/p b",
	} {
		p, tree := pageOf(t, source)
		got := texts(tree, "", func(n *html.Node) (name, text string) { return p.startOf(n).tag, p.startOf(n).text })
		if len(got) == 0 || got[len(got)-1] != want {
			t.Errorf("%s is read as %q, and not as %s", source, got, want)
		}
		if len(p.whole["body"]) != 0 != (source == "<svg><body hidden>b") {
			t.Errorf("%s says of the whole page %+v", source, p.whole)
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
		`<!DOCTYPE HTML PUBLIC "-//W3C//DTD HTML 3.2 Final//EN">`: true, `<!DOCTYPE foo>`: true,
		`<!DOCTYPE html PUBLIC "-//W3C//DTD HTML 4.01 Frameset//EN" "">`: true, `<!DOCTYPE>`: true, `<!DOCTYPE html foo>`: true,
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
	// Nearly as many elements as may stand in one another, none of them ended.
	var open strings.Builder
	for i := range 450 {
		fmt.Fprintf(&open, "<b id=n%d>", i)
	}
	p, tree := pageOf(t, "<p>"+open.String()+strings.Repeat("<p>x", 8_000))
	if count, _ := nodes(tree); count > maxNodes || p.broken == "" {
		t.Errorf("450 open elements and 8,000 paragraphs make %d nodes, and are said to be %q", count, p.broken)
	}
	random := rand.New(rand.NewPCG(3, 4))
	grown := 0
	for i := range 300 {
		// A piece that may leave elements for the parser to open anew, many times, and
		// then as many paragraphs in which it would.
		piece := []pieces{plain, drawn}[i%2].page(random, 2+random.IntN(12))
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
	if grown < 100 {
		t.Errorf("only %d of 300 pages had a tree to look at", grown)
	}
}
