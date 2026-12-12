package retell

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/stopyellingatme/spinup/kit/httpc"
	"github.com/stopyellingatme/spinup/kit/x/voice"
)

// readTries is the maximum number of tries of the read of a number (ADR 0054 section 11.5).
const readTries = 3

// TypeImported is the value of phone_number_type for an imported number (F29).
// The vendor gives other values to a number that it sold.
const TypeImported = "custom"

// hostPattern is a host name: labels of letters, digits, and hyphens, joined with dots.
var hostPattern = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?(\.[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?)*$`)

// trunk holds the values of an import. The password is a secret: it goes only
// into the body of the import request.
type trunk struct {
	termination, username, password string
}

// newTrunk checks the trunk values of env (ADR 0054 section 11.5).
func newTrunk(env Env) (trunk, error) {
	t := trunk{termination: env.SIPTerminationURI, username: env.SIPUsername, password: env.SIPPassword}
	switch {
	case t.username != "" && t.password == "":
		return trunk{}, errors.New("retell: RETELL_SIP_USERNAME is set and RETELL_SIP_PASSWORD is empty, and the credential of the phone trunk needs both.\n" +
			"Try: set RETELL_SIP_PASSWORD to the password of the credential list of the trunk, or remove RETELL_SIP_USERNAME for a trunk with an allowlist")
	case t.password != "" && t.username == "":
		return trunk{}, errors.New("retell: RETELL_SIP_PASSWORD is set and RETELL_SIP_USERNAME is empty, and the credential of the phone trunk needs both.\n" +
			"Try: set RETELL_SIP_USERNAME to the user name of the credential list of the trunk, or remove RETELL_SIP_PASSWORD for a trunk with an allowlist")
	case t.termination != "" && (len(t.termination) > 253 || !hostPattern.MatchString(t.termination)):
		return trunk{}, fmt.Errorf("retell: RETELL_SIP_TERMINATION_URI %q is not a host name.\n"+
			"Try: set RETELL_SIP_TERMINATION_URI to the termination address of the trunk as a host name, with no scheme, no port, no path, and no space", t.termination)
	}
	return t, nil
}

// checkNumber refuses a number that is not in E.164 form.
func checkNumber(action, number string) error {
	if len(number) < 2 || number[0] != '+' || strings.Trim(number[1:], "0123456789") != "" {
		return fmt.Errorf("retell: %s %q: the number is not in E.164 form\nTry: write the number with + and the country code, for example +15555550100", action, number)
	}
	return nil
}

// numberState is the result of the read of a number.
type numberState struct {
	found bool
	// typ is phone_number_type of a found number.
	typ string
}

// ImportNumber makes number known at the vendor, so that BindNumber can use it
// (ADR 0054 section 11.5). number is in E.164 form. A number that the vendor
// has from an earlier import is a success.
//
// It reads the number first. A number with the type custom ends the work. A
// number with another type is an error: the vendor sold that number. A 4xx
// answer of the read that is not 401, 403, or 429 means that the vendor does
// not have the number, and the adapter sends one import with the termination
// address and, when it is set, the credential of the trunk. The import sends no
// agent and no label. It has no retry.
//
// With no RETELL_SIP_TERMINATION_URI it returns an error that wraps
// voice.ErrTrunkNotConfigured, before a request.
func (p *Provider) ImportNumber(ctx context.Context, number string) error {
	action := "import the number"
	if err := checkNumber(action, number); err != nil {
		return err
	}
	if p.trunk.termination == "" {
		return fmt.Errorf("retell: %s %s: %w: RETELL_SIP_TERMINATION_URI is empty\n"+
			"Try: make the phone trunk at the texts vendor one time, and set RETELL_SIP_TERMINATION_URI to its termination address", action, number, voice.ErrTrunkNotConfigured)
	}
	st, err := p.readNumber(ctx, action, number)
	if err != nil {
		return err
	}
	if st.found {
		if st.typ == TypeImported {
			return nil
		}
		return soldError(action, number, st.typ)
	}
	body, err := json.Marshal(struct {
		PhoneNumber   string `json:"phone_number"`
		Termination   string `json:"termination_uri"`
		TrunkUsername string `json:"sip_trunk_auth_username,omitempty"`
		TrunkPassword string `json:"sip_trunk_auth_password,omitempty"`
	}{number, p.trunk.termination, p.trunk.username, p.trunk.password})
	if err != nil {
		return fmt.Errorf("retell: %s %s: the body could not be encoded\nTry: check RETELL_SIP_TERMINATION_URI and RETELL_SIP_USERNAME", action, number)
	}
	res, err := p.client.Do(ctx, httpc.Request{Method: http.MethodPost, Path: "/import-phone-number", Body: body})
	if err != nil {
		return networkError(action, number, err, "check the connection to the vendor, then call ImportNumber again. The read before the import makes a repeat safe")
	}
	if res.Status < 200 || res.Status >= 300 {
		return fmt.Errorf("retell: %s %s: the vendor answered the import with HTTP status %d\n"+
			"Try: check RETELL_SIP_TERMINATION_URI, the credential of the trunk, RETELL_API_KEY, and the status of the vendor, then call ImportNumber again", action, number, res.Status)
	}
	return nil
}

// ForgetNumber removes an imported number at the vendor (ADR 0054 section
// 11.5). A number that the vendor does not have is a success.
//
// It reads the number first. A 4xx answer of the read that is not 401, 403,
// or 429 ends the work. A number with the type custom gets one delete with no
// retry. A number with another type is an error: the vendor sold that number,
// and its delete would give the number back to the carrier. ForgetNumber needs
// no trunk value.
func (p *Provider) ForgetNumber(ctx context.Context, number string) error {
	action := "forget the number"
	if err := checkNumber(action, number); err != nil {
		return err
	}
	st, err := p.readNumber(ctx, action, number)
	if err != nil {
		return err
	}
	if !st.found {
		return nil
	}
	if st.typ != TypeImported {
		return soldError(action, number, st.typ)
	}
	res, err := p.client.Do(ctx, httpc.Request{Method: http.MethodDelete, Path: "/delete-phone-number/" + url.PathEscape(number)})
	if err != nil {
		return networkError(action, number, err, "check the connection to the vendor, then call ForgetNumber again. The read before the delete makes a repeat safe")
	}
	if res.Status < 200 || res.Status >= 300 {
		return fmt.Errorf("retell: %s %s: the vendor answered the delete with HTTP status %d\n"+
			"Try: check RETELL_API_KEY and the status of the vendor, then call ForgetNumber again", action, number, res.Status)
	}
	return nil
}

// readNumber reads number with up to readTries tries. It tries again after a
// network error, a 429, or a 5xx. A 4xx answer that is not 401, 403, or 429
// means that the vendor does not have the number.
func (p *Provider) readNumber(ctx context.Context, action, number string) (numberState, error) {
	req := httpc.Request{Method: http.MethodGet, Path: "/get-phone-number/" + url.PathEscape(number), Header: http.Header{"Accept": {"application/json"}}}
	var last *httpc.Response
	err := httpc.Retry(ctx, readTries, p.backoff, func(ctx context.Context, _ int) (bool, error) {
		res, err := p.client.Do(ctx, req)
		if err != nil {
			last = nil
			return true, err
		}
		last = res
		return res.Status == http.StatusTooManyRequests || res.Status >= 500, nil
	})
	if err != nil || last == nil {
		if err == nil {
			err = errors.New("no answer")
		}
		return numberState{}, networkError(action, number, err, "check the connection to the vendor, then call again")
	}
	switch s := last.Status; {
	case s == http.StatusOK:
		var out struct {
			PhoneNumber string `json:"phone_number"`
			Type        string `json:"phone_number_type"`
		}
		if json.Unmarshal(last.Body, &out) != nil || out.Type == "" {
			return numberState{}, fmt.Errorf("retell: %s %s: the answer of the read has no phone_number_type\nTry: check RETELL_API_BASE and the status of the vendor, then call again", action, number)
		}
		return numberState{found: true, typ: out.Type}, nil
	case s == http.StatusUnauthorized || s == http.StatusForbidden:
		return numberState{}, fmt.Errorf("retell: %s %s: the vendor refused the read with HTTP status %d\nTry: check RETELL_API_KEY", action, number, s)
	case s == http.StatusTooManyRequests:
		return numberState{}, fmt.Errorf("retell: %s %s: the vendor answered the read with HTTP status 429 after %d tries\nTry: wait, then call again", action, number, readTries)
	case s >= 400 && s < 500:
		return numberState{}, nil
	default:
		return numberState{}, fmt.Errorf("retell: %s %s: the vendor answered the read with HTTP status %d\nTry: check the status of the vendor, then call again", action, number, s)
	}
}

// soldError is the refusal of a number that the vendor sold.
func soldError(action, number, typ string) error {
	return fmt.Errorf("retell: %s %s: the vendor has the number with the type %q, so the vendor sold it, and the kit does not import or delete such a number\n"+
		"Try: bind the number with BindNumber with no import, or release it in the dashboard of the vendor", action, number, typ)
}

// errTransport replaces the text of a transport error. That text can hold
// the request body, and the import body holds the trunk password.
var errTransport = errors.New("the transport failed (the kit drops the text of the cause, because it can hold the trunk password)")

// networkError names a call with no complete answer. It keeps only the class
// of the cause: a cancel, a deadline, or a transport failure. It drops the
// Try: line of httpc, so the error ends with one Try: line.
func networkError(action, number string, err error, try string) error {
	cause := errTransport
	switch {
	case errors.Is(err, context.Canceled):
		cause = context.Canceled
	case errors.Is(err, context.DeadlineExceeded):
		cause = context.DeadlineExceeded
	}
	return fmt.Errorf("retell: %s %s: no complete answer arrived: %w\nTry: %s", action, number, cause, try)
}
