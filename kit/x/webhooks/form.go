package webhooks

import (
	"bytes"
	"errors"
	"fmt"
	"net/url"
)

// maxFormPairs is the pair limit of DecodeForm (ADR 0050 section 2.2).
const maxFormPairs = 1000

// DecodeForm reads a body of the type application/x-www-form-urlencoded.
// It refuses a body that does not parse and a body with more than 1000 pairs.
// It keeps each value of a name that is present more than one time, in the order of the body.
//
// It does not read the body of a request. The caller passes the raw bytes from ReadBody,
// because the signature covers those bytes (ADR 0050 section 2.6). No error holds a part of the body.
func DecodeForm(body []byte) (url.Values, error) {
	n := 0
	for part := range bytes.SplitSeq(body, []byte("&")) {
		if len(part) > 0 {
			n++
		}
	}
	if n > maxFormPairs {
		return nil, fmt.Errorf("webhooks: the form body has %d pairs, over the limit of %d.\nTry: check that the source sends a form body of the vendor", n, maxFormPairs)
	}
	values, err := url.ParseQuery(string(body))
	if err != nil {
		// The error of url.ParseQuery quotes the body. It stays out of the message.
		return nil, errors.New("webhooks: the form body does not parse: it has a wrong percent escape or a semicolon.\nTry: check that the source sends application/x-www-form-urlencoded")
	}
	return values, nil
}
