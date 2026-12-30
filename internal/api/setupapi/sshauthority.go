package setupapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/envref"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/secrets"
	"github.com/crewlet/crewlet/internal/setup"
)

// SealedResolver reads what one sealed name holds now, which [setup.Secrets]
// leaves out: the fleet store's Resolve. Nothing it answers leaves the engine.
type SealedResolver interface {
	Resolve(ctx context.Context, name string) (string, error)
}

// keepAuthority holds a submission to the SSH authority already sealed under the
// name it would be written to (internal/ssh, "One authority"). One asked to be
// made is turned into the reference to the sealed one, so nothing is sealed;
// whatever else would write over it is refused. It answers the fields still to
// be made, and false once it has refused.
func (s *Service) keepAuthority(w http.ResponseWriter, r *http.Request, kind integration.Kind,
	against []setup.Requirement, values map[string]string, generate []string,
) ([]string, bool) {
	for _, req := range against {
		if req.Kind != setup.KindSecret || req.Shape != setup.ShapeSSHCertificateAuthority {
			continue
		}
		sent, supplied := values[req.Field]
		sent = strings.TrimSpace(sent)
		asked := slices.Index(generate, req.Field)
		// A REFERENCE SENT IS A POINTER, which writes over no value.
		if _, isRef := envref.Whole(sent); (!supplied && asked < 0) || (supplied && (isRef || sent == "")) {
			continue
		}
		name, _, err := setup.PointerFor(kind, req, req.Stored)
		if err != nil {
			// The writer refuses the same submission with the same error.
			continue
		}
		held, err := s.sealed(r.Context(), name)
		switch {
		case errors.Is(err, secrets.ErrNotFound):
			continue
		case errors.Is(err, coord.ErrUnavailable):
			log.WarnContext(r.Context(), "setup_ssh_authority_unavailable", "secret", name, "error", err.Error())
			httpjson.UnavailableWith(w, httpjson.CodeUnavailable, authz.RetryUndecidedSeconds,
				httpjson.Detail{"reason": "whether an authority is sealed as " + name +
					" could not be read from the coordination store, so nothing was saved"})
			return nil, false
		case err == nil:
			_, err = setup.ParseSSHCertificateAuthority(held)
		}
		if err != nil {
			refuseAuthority(w, fmt.Sprintf("%s is sealed but Crewlet can't use it as a certificate authority (%v), "+
				"so it was not written over", name, err),
				"remove it under Secrets and connect again for a new one, which every server's setup then has to add")
			return nil, false
		}
		if supplied {
			if sent != strings.TrimSpace(held) {
				refuseAuthority(w, "another certificate authority is sealed as "+name+", which servers may trust",
					"start a rotation to change to a new one")
				return nil, false
			}
			continue
		}
		values[req.Field] = "${" + name + "}"
		generate = slices.Delete(slices.Clone(generate), asked, asked+1)
	}
	return generate, true
}

func (s *Service) sealed(ctx context.Context, name string) (string, error) {
	store, ok := s.secrets.(SealedResolver)
	if !ok {
		return "", errors.New("this node's secret store can't be read")
	}
	return store.Resolve(ctx, name)
}

func refuseAuthority(w http.ResponseWriter, detail, hint string) {
	httpjson.FailWith(w, http.StatusConflict, httpjson.CodeConflict, map[string]string{
		"detail": detail, "hint": hint,
	})
}
