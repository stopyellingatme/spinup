package twilio

import (
	"encoding/base64"
	"net/http"
	"net/url"

	"github.com/stopyellingatme/spinup/kit/httpc"
)

// SendTimeout is the time limit of one call.
const SendTimeout = sendTimeout

// Signature returns the header value that the check of the adapter expects.
func Signature(token, address string, form url.Values) string {
	return base64.StdEncoding.EncodeToString(signature(token, address, form))
}

// PurchaseRule is the table of ADR 0054 section 5.2.
func PurchaseRule(base, env string, transport bool) error { return purchaseRule(base, env, transport) }

// WithNetwork replaces the network and keeps the purchase guard of the base URL.
func WithNetwork(t http.RoundTripper) Option { return withNetwork(t) }

// NoWait makes the tries of a read follow each other with no wait.
func NoWait() Option { return withBackoff(httpc.Backoff{Rand: func() float64 { return 0 }}) }
