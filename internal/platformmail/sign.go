package platformmail

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"time"
)

// SignatureHeader carries a request's signature.
const SignatureHeader = "Crewlet-Signature"

// Sign is the signature header's value for body, signed at t with the key
// the hook knows as keyID: `t=<unix seconds>,k=<key id>,v1=<hex>`, where v1
// is HMAC-SHA256 over `<t>.<body>`. The hook refuses a t more than five
// minutes from its own clock, so every attempt is signed when it is sent.
func Sign(keyID string, key, body []byte, t time.Time) string {
	ts := strconv.FormatInt(t.Unix(), 10)
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(ts))
	mac.Write([]byte{'.'})
	mac.Write(body)
	return "t=" + ts + ",k=" + keyID + ",v1=" + hex.EncodeToString(mac.Sum(nil))
}
