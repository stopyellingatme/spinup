// Package twilio is the texts adapter for Twilio (ADR 0050 section 9). It is a
// thin client on kit/httpc with no vendor SDK.
//
// A send is one request. The adapter sets no idempotency header, so the
// standard transport sends the write one time (ADR 0045 section 2.7), and the
// send has no retry loop. When no complete answer arrives, the result is
// sms.Unknown, and the service never sends the text again under its key.
//
// The adapter also implements sms.NumberProvider (ADR 0054 section 7). A purchase
// of a number is one request with no retry, like a send. A purchase is allowed
// only through a transport of a test, at a fake on a loopback host outside
// production, or at the vendor in production (ADR 0054 section 5.2). The search,
// the read, and the release try up to 3 times after a network error, a 429, or a 5xx.
//
// The adapter also implements sms.CallRouter (ADR 0054 section 11.4). RouteCalls
// sends the calls of a bought number to the phone trunk of TWILIO_TRUNK_SID with
// one update request and no retry. The purchase sends no trunk.
//
// The adapter sends no status callback address, so the vendor sends no delivery
// state. The webhook source checks the signature of each reply over the public
// address of the request (webhooks.Request.URL) and the form body.
//
// No error of the adapter holds a phone number, a body, or the auth token. An
// error of the transport keeps only its kind, not its text.
package twilio

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/stopyellingatme/spinup/kit/config"
	"github.com/stopyellingatme/spinup/kit/httpc"
	"github.com/stopyellingatme/spinup/kit/x/sms"
	"github.com/stopyellingatme/spinup/kit/x/webhooks"
)

// DevAccountSID and DevAuthToken are the credentials that the adapter and the fake use in dev.
const (
	DevAccountSID = "ACdevfake00000000000000000000000000"
	DevAuthToken  = "dev-fake-token"
)

// DefaultBaseURL is the address of the real API.
const DefaultBaseURL = "https://api.twilio.com"

// Name is the name of the adapter.
const Name = "twilio"

// SourceName is the name of the webhook source. The vendor has other products with
// webhooks, and each one needs its own source.
const SourceName = "twilio_sms"

// EventType is the event type of a text of a person.
const EventType = "message"

// SignatureHeader is the header of the signature of a reply.
const SignatureHeader = "X-Twilio-Signature"

// CodeOptedOut is the vendor code of a send to a person who stopped texts of the sender (ADR 0050 section 9.4).
const CodeOptedOut = 21610

// sendTimeout is the time limit of one call (ADR 0050 section 9.3).
const sendTimeout = 30 * time.Second

// apiVersion is the path prefix of each call.
const apiVersion = "/2010-04-01"

// Env holds the variables of the adapter. Load it with config.Load.
type Env struct {
	AccountSID string `env:"TWILIO_ACCOUNT_SID"`
	AuthToken  string `env:"TWILIO_AUTH_TOKEN"`
	APIBase    string `env:"TWILIO_API_BASE"`
	DevFakes   string `env:"SPINUP_DEV_FAKES"`
	// TrunkSID is the ID of the phone trunk of the account (ADR 0054 section 11.4). Empty means no
	// trunk: RouteCalls returns sms.ErrCallsNotConfigured. A value that is not 1 to 64 letters and digits fails New.
	TrunkSID string `env:"TWILIO_TRUNK_SID"`
}

// Option configures the adapter.
type Option func(*options)

type options struct {
	transport http.RoundTripper
	// network replaces the network for a test of the purchase guard. The guard
	// does not read it, so the guard of the test is the guard of the base URL.
	network http.RoundTripper
	// backoff is the wait between the tries of a read. Zero means the default of httpc.
	backoff httpc.Backoff
}

// WithTransport replaces the network. A test passes the transport of the fake.
// With a transport, a purchase of a number is allowed in each environment
// (ADR 0054 section 5.2), because the target is the transport of the test.
func WithTransport(t http.RoundTripper) Option { return func(o *options) { o.transport = t } }

// withNetwork replaces the network and keeps the purchase guard of the base URL.
// Only the tests of the package use it.
func withNetwork(t http.RoundTripper) Option { return func(o *options) { o.network = t } }

// withBackoff sets the wait between the tries of a read. Only the tests of the package use it.
func withBackoff(b httpc.Backoff) Option { return func(o *options) { o.backoff = b } }

// Provider is the Twilio adapter. It implements sms.Sender, sms.Receiver,
// sms.InboundConfirmer, sms.NumberProvider, sms.PurchaseGuard, and sms.CallRouter.
type Provider struct {
	accountSID string
	token      string
	// trunkSID is the value of TWILIO_TRUNK_SID. Empty means no trunk.
	trunkSID string
	client   *httpc.Client
	backoff  httpc.Backoff
	// buyRefusal is the value of the table of ADR 0054 section 5.2. New computes it
	// one time. Nil means that a purchase is allowed.
	buyRefusal error
}

var (
	_ sms.Sender         = (*Provider)(nil)
	_ sms.Receiver       = (*Provider)(nil)
	_ sms.NumberProvider = (*Provider)(nil)
	_ sms.PurchaseGuard  = (*Provider)(nil)
	_ sms.CallRouter     = (*Provider)(nil)
)

// New returns the adapter. It returns sms.ErrNotConfigured when no rule of
// ADR 0050 section 9.2 gives credentials. The rules, in this order:
//
//   - TWILIO_API_BASE is set: the value is the base URL. The credentials are the
//     two variables, or DevAccountSID and DevAuthToken when both are empty. In
//     production this fails.
//   - TWILIO_ACCOUNT_SID and TWILIO_AUTH_TOKEN are set: the real API.
//   - Both are empty, cfg.Env is dev, and SPINUP_DEV_FAKES is set:
//     <SPINUP_DEV_FAKES>/twilio with the dev credentials.
//   - Each other case: sms.ErrNotConfigured.
//
// One of the two credentials with no value for the other is an error. Outside
// dev the adapter does not read SPINUP_DEV_FAKES.
func New(cfg config.Base, env Env, opts ...Option) (*Provider, error) {
	o := options{}
	for _, opt := range opts {
		opt(&o)
	}
	sid, token := strings.TrimSpace(env.AccountSID), strings.TrimSpace(env.AuthToken)
	switch {
	case sid != "" && token == "":
		return nil, errors.New("twilio: TWILIO_ACCOUNT_SID is set and TWILIO_AUTH_TOKEN is empty, and a call needs both\nTry: set TWILIO_AUTH_TOKEN to the auth token of the account, or remove TWILIO_ACCOUNT_SID")
	case sid == "" && token != "":
		return nil, errors.New("twilio: TWILIO_AUTH_TOKEN is set and TWILIO_ACCOUNT_SID is empty, and a call needs both\nTry: set TWILIO_ACCOUNT_SID to the account SID, or remove TWILIO_AUTH_TOKEN")
	}
	var base string
	switch {
	case env.APIBase != "":
		b, err := httpc.APIBase(cfg.Env, "TWILIO_API_BASE", env.APIBase, DefaultBaseURL)
		if err != nil {
			return nil, fmt.Errorf("twilio: %w", err)
		}
		base = b
		if sid == "" {
			sid, token = DevAccountSID, DevAuthToken
		}
	case sid != "":
		base = DefaultBaseURL
	case cfg.Env == "dev" && env.DevFakes != "":
		b, err := httpc.APIBase(cfg.Env, "SPINUP_DEV_FAKES", strings.TrimRight(env.DevFakes, "/")+"/"+Name, DefaultBaseURL)
		if err != nil {
			return nil, fmt.Errorf("twilio: %w", err)
		}
		base, sid, token = b, DevAccountSID, DevAuthToken
	default:
		return nil, fmt.Errorf("twilio: %w: TWILIO_ACCOUNT_SID and TWILIO_AUTH_TOKEN are empty\nTry: set TWILIO_ACCOUNT_SID and TWILIO_AUTH_TOKEN, or in dev start the fakes and set SPINUP_DEV_FAKES", sms.ErrNotConfigured)
	}
	if cfg.Env == "production" && token == DevAuthToken {
		return nil, errors.New("twilio: configuration failed because TWILIO_AUTH_TOKEN contains the public dev token in production.\nTry: set TWILIO_AUTH_TOKEN to the token of the account")
	}
	// The check of the trunk ID is loose, because ADR 0054 section 11.4 did not verify its exact form.
	if env.TrunkSID != "" && !sidPattern.MatchString(env.TrunkSID) {
		return nil, errors.New("twilio: TWILIO_TRUNK_SID is not a trunk ID: it has more than 64 characters, or a character that is not a letter or a digit\nTry: copy the ID of the phone trunk from the console of the vendor, or remove TWILIO_TRUNK_SID when the app has no voice trunk")
	}
	if !sidPattern.MatchString(sid) {
		return nil, errors.New("twilio: TWILIO_ACCOUNT_SID is not an account SID: it has a character that is not a letter or a digit\nTry: copy the account SID from the console of the vendor")
	}
	transport := o.transport
	if transport == nil {
		transport = o.network
	}
	client, err := httpc.New(httpc.Options{
		Name:      Name,
		BaseURL:   base,
		Timeout:   sendTimeout,
		Header:    http.Header{"Authorization": {"Basic " + base64.StdEncoding.EncodeToString([]byte(sid+":"+token))}},
		Transport: transport,
	})
	if err != nil {
		return nil, fmt.Errorf("twilio: %w", err)
	}
	return &Provider{accountSID: sid, token: token, trunkSID: env.TrunkSID, client: client, backoff: o.backoff,
		buyRefusal: purchaseRule(base, cfg.Env, o.transport != nil)}, nil
}

// sidPattern is the form of an account SID and of a message SID in a path.
var sidPattern = regexp.MustCompile(`^[A-Za-z0-9]{1,64}$`)

// Name returns "twilio".
func (p *Provider) Name() string { return Name }

// messagesPath is the path of the message list of the account.
func (p *Provider) messagesPath() string {
	return apiVersion + "/Accounts/" + p.accountSID + "/Messages"
}

// Send gives one text to the vendor with one request (ADR 0050 sections 9.3 and 9.4).
// A nil error means that the vendor accepted the text. Each other result is a *sms.SendError.
func (p *Provider) Send(ctx context.Context, m sms.Outbound) (string, error) {
	form := url.Values{"To": {m.To}, "From": {m.From}, "Body": {m.Body}}
	res, err := p.client.Do(ctx, httpc.Request{
		Method: http.MethodPost,
		Path:   p.messagesPath() + ".json",
		Header: http.Header{"Content-Type": {"application/x-www-form-urlencoded"}, "Accept": {"application/json"}},
		Body:   []byte(form.Encode()),
	})
	if err != nil {
		return "", networkError(err)
	}
	return sendResult(res.Status, res.Body)
}

// sendResult maps one complete answer to the result of ADR 0050 section 9.4.
func sendResult(status int, body []byte) (string, error) {
	fail := func(outcome sms.Outcome, code string) (string, error) {
		return "", &sms.SendError{Adapter: Name, Outcome: outcome, Code: code, Err: statusCause{status}}
	}
	httpCode := "http_" + strconv.Itoa(status)
	switch {
	case status >= 200 && status < 300:
		var out struct {
			SID string `json:"sid"`
		}
		if json.Unmarshal(body, &out) != nil || strings.TrimSpace(out.SID) == "" {
			return fail(sms.Unknown, httpCode)
		}
		return out.SID, nil
	case status == http.StatusBadRequest:
		code := vendorCode(body)
		switch {
		case code == CodeOptedOut:
			return fail(sms.OptedOut, strconv.Itoa(code))
		case code > 0:
			return fail(sms.Rejected, strconv.Itoa(code))
		default:
			return fail(sms.Rejected, httpCode)
		}
	case status == http.StatusUnauthorized, status == http.StatusForbidden, status == http.StatusNotFound, status == http.StatusTooManyRequests:
		return fail(sms.NotSent, httpCode)
	case status > 400 && status < 500:
		return fail(sms.Rejected, httpCode)
	default:
		// A 5xx status, a 3xx status, and each other status: the vendor does not
		// say that no text went out, so the result is not known.
		return fail(sms.Unknown, httpCode)
	}
}

// vendorCode reads the field code of an error answer. It returns 0 when the body has no readable code.
func vendorCode(body []byte) int {
	var out struct {
		Code json.Number `json:"code"`
	}
	if json.Unmarshal(body, &out) != nil {
		return 0
	}
	n, err := strconv.Atoi(out.Code.String())
	if err != nil || n <= 0 {
		return 0
	}
	return n
}

// networkError maps a call with no complete answer: a dial error is NotSent,
// because no byte left the process. Each other error, the time limit included, is Unknown.
func networkError(err error) error {
	cause := newNetworkCause(err)
	if cause.op == "dial" {
		return &sms.SendError{Adapter: Name, Outcome: sms.NotSent, Code: "dial", Err: cause}
	}
	return &sms.SendError{Adapter: Name, Outcome: sms.Unknown, Code: "network", Err: cause}
}

// networkCause is the cause of an error of a call with no complete answer. It
// keeps the kind of the failure and never the text of the transport error,
// because a transport can put a part of the request in that text. errors.Is
// still reaches context.DeadlineExceeded and context.Canceled.
type networkCause struct {
	op  string
	ctx error
}

func newNetworkCause(err error) networkCause {
	c := networkCause{op: "network"}
	var op *net.OpError
	if errors.As(err, &op) && op.Op == "dial" {
		c.op = "dial"
	}
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		c.ctx = context.DeadlineExceeded
	case errors.Is(err, context.Canceled):
		c.ctx = context.Canceled
	}
	return c
}

func (e networkCause) Error() string {
	if e.op == "dial" {
		return "twilio: the call got no connection to the vendor"
	}
	return "twilio: the call got no complete answer from the vendor"
}

func (e networkCause) Unwrap() error { return e.ctx }

// statusCause is the cause of a SendError for an answer. It holds the status only,
// never a part of the body, because the body of the vendor can name the number.
type statusCause struct{ status int }

func (e statusCause) Error() string {
	return "twilio: the vendor answered with HTTP status " + strconv.Itoa(e.status)
}

// Redact removes the body of one text at the vendor (ADR 0050 section 9.5): one
// POST to the message with an empty Body. A 2xx answer and a 404 answer are a success.
func (p *Provider) Redact(ctx context.Context, providerID string) error {
	if !sidPattern.MatchString(providerID) {
		return errors.New("twilio: redact a text: the message ID is empty or has a character that is not a letter or a digit\nTry: pass the provider ID that Send returned")
	}
	res, err := p.client.Do(ctx, httpc.Request{
		Method: http.MethodPost,
		Path:   p.messagesPath() + "/" + providerID + ".json",
		Header: http.Header{"Content-Type": {"application/x-www-form-urlencoded"}, "Accept": {"application/json"}},
		Body:   []byte("Body="),
	})
	if err != nil {
		return fmt.Errorf("twilio: redact the text %s: %w\nTry: check the connection to the vendor. The next run of the prune calls again", providerID, newNetworkCause(err))
	}
	if (res.Status >= 200 && res.Status < 300) || res.Status == http.StatusNotFound {
		return nil
	}
	return fmt.Errorf("twilio: redact the text %s: the vendor answered with HTTP status %d\nTry: check TWILIO_ACCOUNT_SID, TWILIO_AUTH_TOKEN, and the status of the vendor. The next run of the prune calls again", providerID, res.Status)
}

// Source returns the webhook source of the adapter (ADR 0050 section 9.6).
func (p *Provider) Source() webhooks.Source { return source{token: p.token} }

// EventType returns "message".
func (p *Provider) EventType() string { return EventType }
