package retell

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"regexp"
	"strconv"
	"time"

	"github.com/stopyellingatme/spinup/kit/x/webhooks"
)

// SignatureHeader is the header of the signature of an event and of a tool call.
const SignatureHeader = "X-Retell-Signature"

// window is the largest distance between the time of a signature and the time of the check.
const window = 5 * time.Minute

var signaturePattern = regexp.MustCompile(`^v=([0-9]{1,19}),d=([0-9a-fA-F]+)$`)

// source verifies the events of the vendor. One key signs each event of the account.
type source struct {
	key string
	now func() time.Time
}

func (s source) Name() string { return Name }

// Verify checks the signature of an event with verify.
func (s source) Verify(req webhooks.Request) error { return verify(s.key, s.now, req) }

// verify checks the header X-Retell-Signature of an event and of a tool call
// (ADR 0046 section 3.10, ADR 0049 section T3.4). The value has the form
// v=<milliseconds>,d=<hex>: HMAC-SHA256 with the API key over the raw body
// followed by the timestamp text. It compares in constant time, and it refuses
// a timestamp that is more than 5 minutes from Request.Now. With a zero
// Request.Now it uses now. It makes no database call and no network call.
//
// Not verified for a tool call (Provenance entry F25): the vendor page states
// the header, the hash, the API key, the raw body, and the same verify function
// of the vendor library as for an event. It does not state that the header value
// of a tool call has the form v=<milliseconds>,d=<hex>, or that it has a
// timestamp and a window. This function takes the form of an event. When a test
// with the real vendor shows another form, only this function changes.
func verify(key string, now func() time.Time, req webhooks.Request) error {
	m := signaturePattern.FindStringSubmatch(req.Header.Get(SignatureHeader))
	if m == nil {
		return webhooks.ErrSignature
	}
	ms, err := strconv.ParseInt(m[1], 10, 64)
	if err != nil {
		return webhooks.ErrSignature
	}
	got, err := hex.DecodeString(m[2])
	if err != nil {
		return webhooks.ErrSignature
	}
	at := req.Now
	if at.IsZero() {
		at = now()
	}
	if d := at.Sub(time.UnixMilli(ms)); d > window || d < -window {
		return webhooks.ErrSignature
	}
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write(req.Body)
	mac.Write([]byte(m[1]))
	if !hmac.Equal(got, mac.Sum(nil)) {
		return webhooks.ErrSignature
	}
	return nil
}

// Meta reads event and call.call_id. The key of each event of the list of an
// agent is <event>:<call_id>. The key of each other event also holds the first
// 16 hex characters of the SHA-256 of the body, because such an event can
// repeat during one call.
func (s source) Meta(body []byte) (webhooks.Meta, error) {
	var in struct {
		Event string `json:"event"`
		Call  struct {
			CallID string `json:"call_id"`
		} `json:"call"`
	}
	if err := webhooks.DecodeJSON(body, &in); err != nil {
		return webhooks.Meta{}, err
	}
	if in.Event == "" || in.Call.CallID == "" {
		return webhooks.Meta{}, errors.New("retell: the event has no event name or no call.call_id\nTry: check that the vendor sends call events to this route")
	}
	key := in.Event + ":" + in.Call.CallID
	if !listed(in.Event) {
		sum := sha256.Sum256(body)
		key += ":" + hex.EncodeToString(sum[:])[:16]
	}
	return webhooks.Meta{Type: in.Event, Key: key}, nil
}

func listed(event string) bool {
	for _, e := range webhookEvents {
		if e == event {
			return true
		}
	}
	return false
}
