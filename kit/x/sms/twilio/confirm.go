package twilio

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/stopyellingatme/spinup/kit/httpc"
	"github.com/stopyellingatme/spinup/kit/x/sms"
	"github.com/stopyellingatme/spinup/kit/x/webhooks"
)

var _ sms.InboundConfirmer = (*Provider)(nil)

// ConfirmInbound reads the message from the account and compares its direction, numbers, and body.
// A missing message or a mismatch wraps webhooks.ErrUnresolved for a permanent refusal.
// Each other failure permits a retry of the webhook job.
func (p *Provider) ConfirmInbound(ctx context.Context, in sms.Inbound) error {
	refused := func() error {
		return webhooks.Fail("sms_inbound_refused", "the vendor did not confirm the inbound text", webhooks.ErrUnresolved)
	}
	if !sidPattern.MatchString(in.ID) {
		return refused()
	}
	res, err := p.client.Do(ctx, httpc.Request{
		Method: http.MethodGet,
		Path:   p.messagesPath() + "/" + in.ID + ".json",
		Header: http.Header{"Accept": {"application/json"}},
	})
	if err != nil {
		return webhooks.Fail("sms_inbound_confirm", "cannot read the inbound text from the vendor", newNetworkCause(err))
	}
	if res.Status == http.StatusNotFound {
		return refused()
	}
	if res.Status < 200 || res.Status >= 300 {
		return webhooks.Fail("sms_inbound_confirm", "cannot read the inbound text from the vendor", statusCause{res.Status})
	}
	var out struct {
		Direction string  `json:"direction"`
		From      *string `json:"from"`
		To        *string `json:"to"`
		Body      *string `json:"body"`
	}
	if json.Unmarshal(res.Body, &out) != nil {
		return webhooks.Fail("sms_inbound_confirm", "the vendor returned an invalid message record", nil)
	}
	if out.Direction != "inbound" || out.From == nil || out.To == nil || out.Body == nil ||
		*out.From != in.From || *out.To != in.To || *out.Body != in.Body {
		return refused()
	}
	return nil
}
