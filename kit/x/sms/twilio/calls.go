package twilio

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"

	"github.com/stopyellingatme/spinup/kit/httpc"
	"github.com/stopyellingatme/spinup/kit/x/sms"
)

// CheckTrunk returns nil when TWILIO_TRUNK_SID has a value. With no trunk it
// returns an error that wraps sms.ErrCallsNotConfigured. It sends no request.
// It implements sms.CallRouter (ADR 0054 section 11.4).
func (p *Provider) CheckTrunk() error {
	if p.trunkSID == "" {
		return errNoTrunk
	}
	return nil
}

// errNoTrunk is the error of CheckTrunk and RouteCalls with no trunk.
var errNoTrunk = fmt.Errorf("twilio: route the calls of a number: %w: TWILIO_TRUNK_SID is empty.\nTry: make the phone trunk in the console of the vendor one time, and set TWILIO_TRUNK_SID to its ID", sms.ErrCallsNotConfigured)

// RouteCalls sends each inbound call of the number with providerID to the phone
// trunk of TWILIO_TRUNK_SID (ADR 0054 section 11.4). It implements sms.CallRouter.
//
// It is one request: POST on the number with the form body TrunkSid=<trunk ID>.
// It has no retry, and the time limit is 30 seconds. A 2xx answer is a success.
// Each other answer is an error with the status and no text of the body. The
// request sets one value, so a repeat is safe. With no trunk it returns an error
// that wraps sms.ErrCallsNotConfigured, before a request.
func (p *Provider) RouteCalls(ctx context.Context, providerID string) error {
	if err := p.CheckTrunk(); err != nil {
		return err
	}
	if !sidPattern.MatchString(providerID) {
		return errors.New("twilio: route the calls of a number: the number ID is empty or has a character that is not a letter or a digit.\nTry: pass the provider ID of the bought order")
	}
	res, err := p.client.Do(ctx, httpc.Request{
		Method: http.MethodPost,
		Path:   p.numbersPath() + "/" + providerID + ".json",
		Header: formHeader.Clone(),
		Body:   []byte(url.Values{"TrunkSid": {p.trunkSID}}.Encode()),
	})
	if err != nil {
		return fmt.Errorf("twilio: route the calls of the number %s: %w\nTry: check the connection to the vendor, and route the calls again later. A repeat is safe", providerID, newNetworkCause(err))
	}
	switch {
	case res.Status >= 200 && res.Status < 300:
		return nil
	case res.Status == http.StatusNotFound:
		return fmt.Errorf("twilio: route the calls of the number %s: the vendor answered with HTTP status 404, so the account has no number with this ID.\nTry: check the number in the console of the vendor, and check TWILIO_ACCOUNT_SID", providerID)
	default:
		return fmt.Errorf("twilio: route the calls of the number %s: the vendor answered with HTTP status %d.\nTry: check TWILIO_TRUNK_SID, TWILIO_ACCOUNT_SID, TWILIO_AUTH_TOKEN, and the status of the vendor, and route the calls again later", providerID, res.Status)
	}
}
