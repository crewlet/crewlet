package googlecloud

import (
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/googleauth"
	"github.com/crewlet/crewlet/internal/seataccess"
)

// The cloud identity's tokens are issued by [googleauth.SeatIssuer] with
// [googleauth.ScopeCloudPlatform]; what follows reads its refusals in the
// Google Cloud connection's words.

// GrantSettled is when Google has surely applied Crewlet's grant on rec's
// account: [GrantSettle] past the write the lane's recorded settling marks,
// in fleet time, judged on [seataccess.SettleClock]. Before it, Google
// refusing the token is Google still applying the grant ([StillGranting]).
// The account's creation is such a write, and every grant one; the zero
// Deadline, passed, where the lane records none.
func GrantSettled(rec seataccess.Record) fleettime.Deadline {
	return settledBy(rec.Lanes[seataccess.LaneGoogleCloud].Settling, GrantSettle)
}

// StillGranting reports a seat token Google refused as it refuses one whose
// grant it has not applied yet: 403 or 404 from the mint itself, never from
// reaching Google as the provisioner, which is the connection's fault.
func StillGranting(err error) bool {
	if googleauth.IsStage(err) {
		return false
	}
	status := googleauth.Status(err)
	return status == http.StatusForbidden || status == http.StatusNotFound
}

// TokenRefusal is why Google would not issue a seat's token, as a clause that
// says what to fix, and whether a wait clears it: Google not reached, its rate
// limit or a 5xx. Never the token: an [*googleauth.APIError] carries none.
func TokenRefusal(err error) (string, bool) {
	if st, ok := errors.AsType[*googleauth.StageError](err); ok {
		if googleauth.Passes(st.Err) {
			return "Google did not answer Crewlet signing in as the provisioner: " + st.Err.Error(), true
		}
		said := "Google refused Crewlet signing in as the provisioner at " + string(st.Stage) + " (" +
			st.Err.Error() + "): run the Cloud Shell block on the Google Cloud connection again, then press Test"
		return said, false
	}
	if googleauth.Passes(err) {
		return err.Error(), true
	}
	api, ok := errors.AsType[*googleauth.APIError](err)
	switch {
	case !ok:
		return googleauth.Sentence(err), false
	case accountDisabled(api):
		return "Google says the agent's service account is disabled: turn the agent back on from the " +
			"Google Cloud Agents tab", false
	case StillGranting(err):
		return "Google refused the agent's token (" + api.Answer() + "): Crewlet's grant on its service " +
			"account is missing, or the account is gone; Retry the agent on the Google Cloud Agents tab", false
	}
	return "Google refused the agent's token: " + api.Answer(), false
}

// accountDisabled is Google's answer to a token of an account somebody disabled.
func accountDisabled(api *googleauth.APIError) bool {
	return api.Status == http.StatusBadRequest && strings.Contains(strings.ToLower(api.Message), "disabled")
}

// Withdrawn reports whether err is Google's clear no to a seat's token, by its
// status and code: from the mint, or from the provisioner's own before it, that
// the caller may not act as the account, or that the account is gone or disabled
// (https://cloud.google.com/iam/docs/permission-error-messages,
// https://cloud.google.com/iam/docs/service-accounts-disable-enable); from the
// federation, that its provider is gone or disabled, or takes this engine no
// longer (RFC 8693, section 2.2.2, and RFC 6749, section 5.2, have the codes).
//
// NOT ON THE LIST, so no no: an API switched off in the project, which is a 403
// for another reason, and a sign-in the federation could not check (invalid_grant),
// which a clock or its own fetch of a key can be at fault for.
func Withdrawn(err error) bool {
	api, ok := errors.AsType[*googleauth.APIError](err)
	if !ok {
		return false
	}
	if st, ok := errors.AsType[*googleauth.StageError](err); ok && st.Stage == googleauth.StageFederation {
		return (api.Status == http.StatusBadRequest || api.Status == http.StatusUnauthorized) &&
			(api.Code == "invalid_target" || api.Code == "unauthorized_client")
	}
	switch api.Status {
	case http.StatusForbidden:
		return api.Code == "PERMISSION_DENIED" &&
			(len(api.Reasons) == 0 || slices.Contains(api.Reasons, "IAM_PERMISSION_DENIED"))
	case http.StatusNotFound:
		return api.Code == "NOT_FOUND"
	}
	return accountDisabled(api)
}
