package mailread

import (
	"cmp"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"
)

// wordLevels is how many levels a list of a letter has (ECMA-376, part 1, section 17.9.6).
const wordLevels = 9

// wordKind is a kind of list. All lists of one kind are counted together: the items of the
// second one go on with the numbers of the first.
type wordKind struct {
	levels [wordLevels]*wordLevel
	counts [wordLevels]int  // the number of the last item on each
	begun  [wordLevels]bool // whether there was one since the last item on a level before it
	style  string           // the style whose kind it is instead, or nothing
}

// wordList is a list, and what it has instead of its kind.
type wordList struct {
	kind   *wordKind
	levels [wordLevels]*wordLevel
	starts [wordLevels]*int
	begun  [wordLevels]bool // whether it had an item there itself
}

// wordLevel is how the items on one level are labeled.
type wordLevel struct {
	start  int
	format string // how its numbers are written
	text   string // in which %1 is the number on the first level
	after  int    // on how many of the levels before it an item begins it anew
	digits bool   // whether the numbers of all levels are written as 1, 2, 3
	close  bool   // whether nothing stands between the label and the text
	look   officeLook
	isOff  bool // whether it puts the whole paragraph off the page
}

// readLists reads how the items of the lists are labeled.
func (w *officeText) readLists(part string) {
	kinds, ofStyles, lists := map[string]*wordKind{}, map[string]*wordKind{}, []*wordList(nil)
	w.o.read(part, func(x *officeXML) {
		w.x = x
		x.each(func(*officeTag) {
			x.each(func(e *officeTag) {
				x.r.spend(2 * workKept)
				switch e.name {
				case "w:abstractNum":
					kind := &wordKind{}
					kinds[e.attr("abstractNumId")] = kind
					x.each(func(e *officeTag) {
						switch e.name {
						case "w:lvl":
							at := levelOf(e, "ilvl")
							kind.levels[at] = w.levelAt(at)
						case "w:numStyleLink":
							kind.style = e.attr("val")
						case "w:styleLink": // of two for one style the first is its kind
							style := e.attr("val")
							ofStyles[style] = cmp.Or(ofStyles[style], kind)
						}
					})
				case "w:num":
					id, list := e.attr("numId"), &wordList{kind: &wordKind{}}
					x.each(func(e *officeTag) {
						at := levelOf(e, "ilvl")
						if e.name == "w:abstractNumId" {
							list.kind = cmp.Or(kinds[e.attr("val")], list.kind)
							return
						}
						x.each(func(e *officeTag) {
							switch e.name {
							case "w:startOverride":
								list.starts[at] = new(int(e.number("val", 0)))
							case "w:lvl":
								list.levels[at] = w.levelAt(at)
							}
						})
					})
					w.lists[id], lists = list, append(lists, list)
				}
			})
		})
	})
	for _, list := range lists { // which can go by one behind it
		list.kind = w.kindOf(list.kind, ofStyles)
	}
}

// kindOf is the kind of a list that says it is k. One can go by a style instead: it is the kind of the list
// that the style names, or else the one that says it is the style's (sections 17.9.21 and 17.9.27 of the
// format, and GetAbstractList in LibreOffice's NumberingManager.cxx).
func (w *officeText) kindOf(k *wordKind, ofStyles map[string]*wordKind) *wordKind {
	for range maxOfficeStyles {
		if k.style == "" || !w.r.seek(k.style) {
			break
		}
		next := ofStyles[k.style]
		name := w.style("numbering", k.style).list
		if named := w.lists[name]; w.r.seek(name) && named != nil && named.kind != k {
			next = named.kind
		}
		k = cmp.Or(next, k)
	}
	return k
}

// levelOf is the level that an attribute names, counted from 0.
func levelOf(e *officeTag, attr string) int {
	return int(min(max(0, e.number(attr, 0)), wordLevels-1))
}

// levelAt reads how the items on a level are labeled.
func (w *officeText) levelAt(at int) *wordLevel {
	w.r.spend(2 * workKept)
	v := &wordLevel{after: at}
	w.x.each(func(e *officeTag) {
		switch e.name {
		case "w:start":
			v.start = int(e.number("val", 0))
		case "w:numFmt":
			v.format = e.attr("val")
		case "w:lvlText":
			v.text = e.attr("val")
		case "w:lvlRestart":
			v.after = min(at, int(e.number("val", 0)))
		case "w:isLgl":
			v.digits = isOn(e.attr("val"))
		case "w:suff":
			v.close = e.attr("val") == "nothing"
		case "w:rPr":
			w.wordLook(e, &v.look, notInLabels)
		case "w:pPr":
			around := officeLook{}
			w.wordLook(e, &around, notInLists)
			v.isOff = around.says.way() == SignOffPage
		}
	})
	return v
}

// label counts a paragraph that is an item of a list, and writes what stands before it. That
// is a number, or whatever words the file has for it (section 17.9).
func (w *officeText) label(l *officeLook) {
	if l.list == "" || l.list == "0" || !w.r.seek(l.list) {
		return
	}
	list := w.lists[l.list]
	if list == nil || !w.r.spend(workKept) {
		w.item = "- "
		return
	}
	at, kind := *cmp.Or(l.level, new(int)), list.kind
	level := func(at int) *wordLevel { return cmp.Or(list.levels[at], kind.levels[at], &wordLevel{}) }
	start := func(at int) int { return *cmp.Or(list.starts[at], &level(at).start) }
	if anew := list.starts[at] != nil && !list.begun[at]; anew || !kind.begun[at] {
		kind.counts[at] = start(at)
	} else {
		kind.counts[at]++
	}
	list.begun[at], kind.begun[at] = true, true
	for i := at + 1; i < wordLevels; i++ {
		kind.begun[i] = kind.begun[i] && at >= level(i).after
	}

	how := level(at)
	var label strings.Builder
	for text := how.text; text != ""; {
		before, behind, found := strings.Cut(text, "%")
		label.WriteString(before)
		if text = behind; text == "" || text[0] < '1' || text[0] > '9' {
			if found {
				label.WriteByte('%')
			}
			continue
		}
		up := int(text[0] - '1')
		number, format := kind.counts[up], level(up).format
		if !kind.begun[up] {
			number = start(up)
		}
		if how.digits {
			format = ""
		}
		label.WriteString(numbered(number, format))
		text = text[1:]
	}
	if how.isOff {
		l.says.say(leftSide, true)
	}
	// It looks as the end of its paragraph does where the list says nothing else.
	ends := w.style("character", w.ending.style)
	ends.shade, ends.says = nil, ends.says.without(vanished) // as notOfEnds has it
	text, look := label.String(), w.inStyle(*l, ends).with(w.ending.own).with(how.look)
	if how.format == "bullet" && utf8.RuneCountInString(text) == 1 {
		w.item = "- "
		return
	}
	w.r.spend(6 * len(text)) // as for a text that is read
	w.say(text, look.hides())
	w.blank = !how.close
}

// numbered is a number as a list writes it. Of a format that is not known it has the digits.
func numbered(n int, format string) string {
	kind, upper := strings.CutPrefix(format, "upper")
	if !upper {
		kind = strings.TrimPrefix(format, "lower")
	}
	text := strconv.Itoa(n)
	switch {
	case kind == "none":
		return ""
	case kind == "decimalZero":
		return fmt.Sprintf("%02d", n)
	case n < 1 || n > 780: // which is as far as Word writes numbers in letters, z being 26 and zz 52
	case kind == "Letter":
		text = strings.Repeat(string(rune('a'+(n-1)%26)), (n-1)/26+1)
	case kind == "Roman":
		text = ""
		for _, sign := range romans {
			for ; n >= sign.value; n -= sign.value {
				text += sign.text
			}
		}
	}
	if upper {
		return strings.ToUpper(text)
	}
	return text
}

var romans = []struct {
	value int
	text  string
}{
	{500, "d"}, {400, "cd"}, {100, "c"}, {90, "xc"}, {50, "l"}, {40, "xl"}, {10, "x"}, {9, "ix"}, {5, "v"}, {4, "iv"}, {1, "i"},
}
