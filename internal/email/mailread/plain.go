package mailread

import (
	"iter"
	"slices"
	"strings"
)

// maxQuote is how deep a text may be quoted: a line of nothing but quote signs is one that
// is quoted a million times.
const maxQuote = 20

// showText writes the plain text of a file, line for line as it stands.
func (s *sheet) showText(text string) {
	for line := range linesOf(text) {
		s.plain(line)
		s.lineEnd()
	}
	s.end()
}

// showLetter writes the plain text of a message, in which a line that begins with > is
// quoted. Where it is flowed, one that ends with a space goes on with the next, and a space
// at its beginning only keeps it from being read as something else (RFC 3676, section 4).
// Where delsp is said too, the space that a line ends with is none of the text.
func (s *sheet) showLetter(text string, flowed, delsp bool) {
	open := false // whether the line goes on
	for whole := range linesOf(text) {
		depth, line := quoted(whole)
		if open && depth != s.quote {
			s.lineEnd()
		}
		if min(depth, maxQuote) != s.quote { // what is hidden stands on the side of the quote that it was on
			s.showHidden()
		}
		s.quote, s.old, open = min(depth, maxQuote), depth > 0, false
		if flowed {
			if depth == 0 {
				line = strings.TrimPrefix(line, " ")
			}
			if open = strings.HasSuffix(line, " ") && line != "-- "; open && delsp {
				line = line[:len(line)-1]
			}
		}
		s.plain(line)
		if !open {
			s.lineEnd()
		}
	}
	s.end()
	s.quote, s.old = 0, false
}

// linesOf are the lines of a text, however they end.
func linesOf(text string) iter.Seq[string] {
	text = strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
	return strings.SplitSeq(strings.TrimSuffix(text, "\n"), "\n")
}

// quoted takes the quote signs from the beginning of a line, and says how many they were.
func quoted(line string) (depth int, rest string) {
	for {
		inner, ok := strings.CutPrefix(line, ">")
		if !ok && depth > 0 {
			inner, ok = strings.CutPrefix(line, " >")
		}
		if !ok {
			break
		}
		depth, line = depth+1, inner
	}
	if depth > 0 {
		line = strings.TrimPrefix(line, " ")
	}
	return depth, line
}

// plain writes a line, or a part of one, whose blanks stay as they are.
func (s *sheet) plain(text string) {
	seen, tagged := s.r.clean(strings.ReplaceAll(text, "\t", "    "))
	s.keep(seen)
	s.hide(SignTagLetters, tagged)
}

// findHistory marks the lines of an earlier message that neither a quote sign nor an element
// tells: what stands behind header lines such as Outlook writes, and the line before a
// quote that says who wrote it.
func findHistory(lines []line) {
	for i := range lines {
		if !lines[i].old && isLetterhead(lines[i:]) {
			if i > 0 && isRule(lines[i-1].text) {
				lines[i-1].old = true
			}
			for j := i; j < len(lines); j++ {
				lines[j].old = true
			}
			break
		}
	}
	for i := 1; i < len(lines); i++ {
		if !lines[i].old || lines[i].quote == 0 || lines[i-1].old || !strings.HasSuffix(lines[i-1].text, ":") {
			continue
		}
		// It may have been wrapped, but is a paragraph of its own.
		from := i - 1
		for from > 0 && !lines[from].gap && !lines[from-1].old {
			from--
		}
		if i-from > 3 {
			from = i - 1
		}
		for j := from; j < i; j++ {
			lines[j].old = true
		}
	}
}

// isRule is whether a line is one that is drawn, such as -----Original Message-----.
func isRule(text string) bool {
	return len(text)-len(strings.Trim(text, "-_ ")) >= 8
}

// The words that Outlook, Gmail and Apple Mail put before the lines of an earlier message,
// in the languages they are most used in.
const (
	fromWords    = " from von de da van från fra lähettäjä od от kimden gönderen 发件人 寄件者 差出人 "
	dateWords    = " sent date gesendet datum envoyé enviado enviada fecha data inviato verzonden skickat sendt dato lähetetty päivämäärä wysłano odesláno отправлено дата gönderildi tarih 发送时间 日期 寄件日期 送信日時 日付 "
	toWords      = " to an à para a aan till til vastaanottaja do komu кому kime 收件人 收件者 宛先 "
	subjectWords = " subject betreff objet asunto assunto oggetto onderwerp ämne emne aihe temat předmět тема konu 主题 主旨 件名 "
)

// isLetterhead is whether lines begin with the header lines of an earlier message: who
// wrote it, and two of when, to whom and about what.
func isLetterhead(lines []line) bool {
	has := func(l line, words string) bool {
		label, _, ok := strings.Cut(strings.ReplaceAll(l.text, "\uff1a", ":"), ":")
		label, _, _ = strings.Cut(strings.Trim(label, "* "), " ")
		return ok && len(label) < maxName && label != "" && strings.Contains(words, " "+strings.ToLower(label)+" ")
	}
	if !has(lines[0], fromWords) {
		return false
	}
	found := 0
	for _, words := range []string{dateWords, toWords, subjectWords} {
		// Outlook adds lines such as Cc between them.
		if slices.ContainsFunc(lines[1:min(len(lines), 8)], func(l line) bool { return has(l, words) }) {
			found++
		}
	}
	return found >= 2
}
