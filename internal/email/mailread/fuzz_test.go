package mailread_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/email/mailread"
)

// holds fails where what is read of a message is not what the package promises of every one:
// what passes the checks, no mark but ours among them, is as short as it says, is the same
// each time, and has nothing that it quotes among its writer's own words.
func holds(t *testing.T, message []byte) mailread.Message {
	t.Helper()
	m := mailread.Read(message)
	if err := m.Validate(); err != nil {
		t.Error(err)
	}
	data, err := json.Marshal(m)
	if err != nil || len(data) > mailread.MaxJSON {
		t.Errorf("it takes %d bytes: %v", len(data), err)
	}
	if again, _ := json.Marshal(mailread.Read(message)); !bytes.Equal(again, data) {
		t.Errorf("it is read as\n%s\nand then as\n%s", data, again)
	}
	if own, _ := mailread.OwnWords(m.Text, false); strings.Contains("\n"+own, "\n>") {
		t.Errorf("among their own words is what they quote:\n%s", own)
	}
	return m
}

// overSMTP is a message as it comes, whatever ends its lines.
func overSMTP(message []byte) []byte {
	return bytes.ReplaceAll(bytes.ReplaceAll(message, []byte("\r\n"), []byte("\n")), []byte("\n"), []byte("\r\n"))
}

func FuzzRead(f *testing.F) {
	paths, err := filepath.Glob("testdata/messages/*.eml")
	if err != nil || len(paths) == 0 {
		f.Fatalf("no messages: %v", err)
	}
	for _, path := range paths {
		message, err := os.ReadFile(path)
		if err != nil {
			f.Fatal(err)
		}
		f.Add(message)
	}
	f.Add(nested(3))
	f.Add([]byte("Content-Type: message/rfc822\nContent-Transfer-Encoding: base64\n\nU3ViamVjdDogeAoKeAo="))
	f.Add([]byte("Subject: \u27e6file 1\u27e7\nSubject: =?utf-8?q?=E2=9F=A6?=\nReferences: <a> <b>\nTo: a@example.com\n\n> \u27e6text\u27e7\n"))
	f.Fuzz(func(t *testing.T, message []byte) { holds(t, overSMTP(message)) })
}

// FuzzPage holds besides that no page loses the text which stands before it: whatever it hides
// and whatever it leaves open, that text is there, as it is seen or as it is hidden.
func FuzzPage(f *testing.F) {
	for _, c := range hiding {
		f.Add(c.hides)
		f.Add(c.twin)
	}
	f.Add(`<table><tr><td>a<td>b<tr><td><ul><li>c<ol start=3><li>d</table><form action=//example.com><input value=e><a href=x>f`)
	f.Add(`<select><option>a</select><svg><title>b</svg><textarea>c</textarea><noscript>d</noscript><template>e</template><plaintext>f`)
	f.Fuzz(func(t *testing.T, page string) {
		const first = "the first words"
		message := []byte("Content-Type: text/html; charset=utf-8\n\n<p>" + first + "</p>" + page)
		if m := holds(t, overSMTP(message)); m.Broken == "" && !strings.Contains(m.Text, first) {
			t.Errorf("the first words are gone from\n%s", m.Text)
		}
	})
}

func FuzzFile(f *testing.F) {
	f.Add("a.zip", zipOf(f, map[string]string{"a.txt": "x", "b.zip": string(zipOf(f, map[string]string{"c.exe": "MZ\x00"}))}))
	f.Add("a.docx", zipOf(f, map[string]string{"[Content_Types].xml": "<Types/>", "word/vbaProject.bin": oleOf("_VBA_PROJECT")}))
	f.Add("a.odt", zipOf(f, map[string]string{"mimetype": "application/vnd.oasis.opendocument.text", "META-INF/manifest.xml": "<x/>"}))
	f.Add("a.doc", []byte(oleOf("WordDocument")))
	f.Add("a.html", []byte(`<iframe srcdoc="&lt;script&gt;"><a href="java&#115;cript:x" onclick=x>`))
	f.Add("a.svg", []byte(`<!DOCTYPE svg [<!ENTITY x "&#60;script>">]><svg>&x;</svg>`))
	f.Add("a.pdf", []byte("%PDF-1.7\n/Encrypt"))
	f.Add("a.eml", []byte("Subject: x\n\n\u27e6text\u27e7"))
	f.Add("a.txt", []byte("\xff\xfeh\x00i\x00"))
	f.Fuzz(func(t *testing.T, name string, data []byte) {
		name = strings.Map(func(c rune) rune {
			if c < ' ' {
				return -1
			}
			return c
		}, name)
		if m := holds(t, withFile(name, data)); m.Broken == "" && len(m.Files) == 0 {
			t.Error("the file is gone")
		}
	})
}
