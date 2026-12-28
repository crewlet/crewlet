package mailout

import (
	"bytes"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/email/mailtext"
)

// keyBits is the size of the signing key: what RFC 8301 (section 3.2) asks a signer for,
// and what every server that checks a signature has to know. A longer one makes a DNS
// entry that some providers of DNS don't take.
const keyBits = 2048

// signedFor is how long a signature holds. A server that takes the email checks it at
// once, and one that keeps it for a while on the way has two days.
const signedFor = 48 * time.Hour

// signedLines are the header lines a signature is over: those a reader is shown, those a
// program answers by, and those that say how the text is to be read. RFC 6376 section 5.4
// leaves out what a server on the way adds, such as Received.
var signedLines = []string{
	"From", "Sender", "Reply-To", "To", "Cc", "Subject", "Date", "Message-ID", "In-Reply-To", "References",
	"Auto-Submitted", "MIME-Version", "Content-Type", "Content-Transfer-Encoding", "Content-Disposition",
}

// NewKey makes a signing key, as the text to keep.
func NewKey() (string, error) {
	key, err := rsa.GenerateKey(rand.Reader, keyBits)
	if err != nil {
		return "", fmt.Errorf("mailout: make a signing key: %w", err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return "", fmt.Errorf("mailout: write a signing key: %w", err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})), nil
}

// ParseKey reads what [NewKey] made. An error repeats nothing of it.
func ParseKey(text string) (crypto.Signer, error) {
	block, rest := pem.Decode([]byte(text))
	if block == nil || block.Type != "PRIVATE KEY" || len(bytes.TrimSpace(rest)) > 0 {
		return nil, errors.New("mailout: the signing key is not one private key in PEM")
	}
	key, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, errors.New("mailout: the signing key can't be read")
	}
	signer, ok := key.(*rsa.PrivateKey)
	if !ok {
		return nil, errors.New("mailout: the signing key is not one of RSA")
	}
	return signer, nil
}

// Selector is the name a key goes by among the keys of one domain. It is made of the key,
// so another key has another entry in the DNS and the two never stand in each other's way.
func Selector(key crypto.PublicKey) (string, error) {
	der, err := publicKey(key)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(der)
	return "crewlet-" + hex.EncodeToString(sum[:4]), nil
}

// KeyRecord is the TXT entry that publishes a key at `<selector>._domainkey.<domain>`. A
// string of a TXT entry holds 255 bytes, and this has more: it is split where it is entered.
func KeyRecord(key crypto.PublicKey) (string, error) {
	der, err := publicKey(key)
	if err != nil {
		return "", err
	}
	return "v=DKIM1; k=rsa; p=" + base64.StdEncoding.EncodeToString(der), nil
}

// publicKey is key as the DNS has it.
func publicKey(key crypto.PublicKey) ([]byte, error) {
	public, ok := key.(*rsa.PublicKey)
	if !ok {
		return nil, fmt.Errorf("mailout: a signing key is one of RSA, and this is a %T", key)
	}
	der, err := x509.MarshalPKIXPublicKey(public)
	if err != nil {
		return nil, fmt.Errorf("mailout: write the public half of the signing key: %w", err)
	}
	return der, nil
}

// Sign puts a signature of the domain on top of a finished email (RFC 6376). It is of the
// moment at, and the same for the same email, key and moment.
func Sign(message []byte, domain string, key crypto.Signer, at time.Time) ([]byte, error) {
	lines, body, err := mailtext.SplitHeader(message)
	if err != nil {
		return nil, fmt.Errorf("mailout: sign: %w", err)
	}
	if domain, err = mailtext.ParseDomain(domain); err != nil {
		return nil, fmt.Errorf("mailout: sign: %w", err)
	}
	selector, err := Selector(key.Public())
	if err != nil {
		return nil, err
	}
	names, over := cover(lines)
	sum := sha256.Sum256(relaxedBody(message[body:]))
	signature := fold("DKIM-Signature: " + strings.Join([]string{
		"v=1", "a=rsa-sha256", "c=relaxed/relaxed", "d=" + domain, "s=" + selector,
		"t=" + strconv.FormatInt(at.Unix(), 10), "x=" + strconv.FormatInt(at.Add(signedFor).Unix(), 10),
		"h=" + strings.Join(names, ": "), "bh=" + base64.StdEncoding.EncodeToString(sum[:]), "b=",
	}, "; "))
	sum = sha256.Sum256([]byte(over + relaxedLine(signature)))
	sealed, err := key.Sign(rand.Reader, sum[:], crypto.SHA256)
	if err != nil {
		return nil, fmt.Errorf("mailout: sign: %w", err)
	}
	for rest := base64.StdEncoding.EncodeToString(sealed); rest != ""; {
		piece := rest[:min(len(rest), maxLine-len(" "))]
		signature, rest = signature+"\r\n "+piece, rest[len(piece):]
	}
	return append([]byte(signature+"\r\n"), message...), nil
}

// cover is what a signature over lines names, each of [signedLines] once more than it
// stands there, and what it is over: the lines of each name from the lowest up (section
// 5.4.2).
func cover(lines [][]byte) (names []string, over string) {
	for _, name := range signedLines {
		for i := len(lines) - 1; i >= 0; i-- {
			if called, _, _ := strings.Cut(string(lines[i]), ":"); strings.EqualFold(called, name) {
				names = append(names, name)
				over += relaxedLine(string(lines[i])) + "\r\n"
			}
		}
		names = append(names, name)
	}
	return names, over
}

// relaxedLine is a header line as a signature is over it (section 3.4.2), without its end.
func relaxedLine(line string) string {
	name, value, _ := strings.Cut(line, ":")
	return strings.ToLower(name) + ":" + strings.Join(strings.FieldsFunc(value, func(r rune) bool {
		return strings.ContainsRune(" \t\r\n", r)
	}), " ")
}

// relaxedBody is a body as a signature is over it (section 3.4.4): one blank for several in
// a line, and none at its end or behind the last line that says something.
func relaxedBody(body []byte) []byte {
	var out bytes.Buffer
	empty := 0
	for line := range bytes.SplitSeq(body, []byte("\r\n")) {
		line = bytes.TrimRight(line, " \t")
		if len(line) == 0 {
			empty++
			continue
		}
		for ; empty > 0; empty-- {
			out.WriteString("\r\n")
		}
		for i, c := range line {
			if c != ' ' && c != '\t' {
				out.WriteByte(c)
			} else if i == 0 || line[i-1] != ' ' && line[i-1] != '\t' {
				out.WriteByte(' ')
			}
		}
		out.WriteString("\r\n")
	}
	return out.Bytes()
}
