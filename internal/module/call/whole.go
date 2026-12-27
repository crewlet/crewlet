package call

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/sigv4"
)

// wire holds u to what a signs of an address, and writes it as it goes out: the vendor
// computes the signature of a whole request over the characters it was sent.
func wire(a *module.Auth, u *url.URL) error {
	if !a.Bound() {
		return nil
	}
	query, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return unsent("the address can't be signed with its query: %s", err)
	}
	if a.SigV4 == nil {
		return nil
	}
	// Whoever passes a request on may drop the port that its scheme has anyway.
	u.Host = strings.TrimSuffix(u.Host, map[string]string{"https": ":443", "http": ":80"}[u.Scheme])
	u.RawPath, u.RawQuery = sigv4.WirePath(u, a.SigV4.S3()), sigv4.CanonicalQuery(query)
	return nil
}

// signWhole signs all of p, whose address is as it goes out ([wire]).
func (c *Caller) signWhole(s *module.SigV4, p *prepared, values module.Values) error {
	var region string
	var by sigv4.Credentials
	for _, part := range []struct {
		from module.Template
		into *string
	}{{s.Region, &region}, {s.KeyID, &by.AccessKeyID}, {s.Secret, &by.SecretAccessKey}} {
		var err error
		if *part.into, err = needed(part.from, values); err != nil {
			return err
		}
	}
	token, ok, err := s.Token.Text(values)
	if err == nil && !ok {
		err = c.absent(s.Token, values)
	}
	if err != nil {
		return err
	}
	if token != "" {
		p.header.Set("X-Amz-Security-Token", token)
	}
	at, body := c.now().UTC(), sigv4.PayloadHash(p.body)
	p.header.Set("X-Amz-Date", at.Format(sigv4.DateFormat))
	if s.S3() {
		p.header.Set("X-Amz-Content-Sha256", body)
	}
	signed := http.Header{}
	for name, all := range p.header {
		// Whatever carries a request may change the rest on its way.
		if module.HeaderFault(name) == "" && name != "Authorization" && name != "X-Amzn-Trace-Id" {
			signed[name] = all
		}
	}
	written := sigv4.Sign(sigv4.Request{
		Method: p.method, Host: p.to.Host, RawPath: p.to.EscapedPath(), Query: p.to.Query(), Header: signed,
		PayloadHash: body, S3: s.S3(),
	}, by, region, s.Service, at)
	_, signature, _ := strings.Cut(written, "Signature=")
	p.secret(signature)
	p.header.Set("Authorization", written)
	return nil
}
