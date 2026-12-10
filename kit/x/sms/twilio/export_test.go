package twilio

import (
	"encoding/base64"
	"net/url"
)

// SendTimeout is the time limit of one call.
const SendTimeout = sendTimeout

// Signature returns the header value that the check of the adapter expects.
func Signature(token, address string, form url.Values) string {
	return base64.StdEncoding.EncodeToString(signature(token, address, form))
}
