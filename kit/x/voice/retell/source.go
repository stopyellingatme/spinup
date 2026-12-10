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

// SignatureHeader is the header of the signature of an event.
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

// Verify checks the header v=<milliseconds>,d=<hex>: HMAC-SHA256 with the API
// key over the raw body followed by the timestamp text. It refuses a timestamp
// that is more than 5 minutes from Request.Now.
func (s source) Verify(req webhooks.Request) error {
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
	now := req.Now
	if now.IsZero() {
		now = s.now()
	}
	if d := now.Sub(time.UnixMilli(ms)); d > window || d < -window {
		return webhooks.ErrSignature
	}
	mac := hmac.New(sha256.New, []byte(s.key))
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
