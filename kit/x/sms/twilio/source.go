package twilio

import (
	"crypto/hmac"
	// SHA-1 is the signature rule of the vendor (ADR 0050 section 9.6). The adapter cannot pick the hash.
	"crypto/sha1"
	"encoding/base64"
	"errors"
	"net"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/stopyellingatme/spinup/kit/x/sms"
	"github.com/stopyellingatme/spinup/kit/x/webhooks"
)

// source verifies the replies of the vendor. One auth token signs each reply of the account.
type source struct {
	token string
}

func (s source) Name() string { return SourceName }

// Verify checks the header X-Twilio-Signature of a reply with signature.
func (s source) Verify(req webhooks.Request) error {
	if req.URL == "" {
		// A module with no origin cannot know the address that the vendor signed (ADR 0050 section 2.5).
		return webhooks.ErrSignature
	}
	got, err := base64.StdEncoding.DecodeString(req.Header.Get(SignatureHeader))
	if err != nil || len(got) == 0 {
		return webhooks.ErrSignature
	}
	form, err := webhooks.DecodeForm(req.Body)
	if err != nil {
		return webhooks.ErrSignature
	}
	// The vendor sends one value for each name of a reply. The signature text of
	// a name with two values is the same as the text of one value that joins
	// them, so a repeated name can change the keyword and keep the signature.
	// The text of a value can also hold a name: "Body=Start Doing it" has the
	// same text as "Body=Start " with the name "Doing it". Each name on the page
	// of the vendor matches namePattern, so the check refuses each other form of
	// a name. A valid name can still divide a value and preserve the signature.
	// ConfirmInbound checks the parsed fields against the record of the vendor.
	// Verify permits unknown names (ADR 0050 section 9.6).
	for name, values := range form {
		if len(values) > 1 || !namePattern.MatchString(name) {
			return webhooks.ErrSignature
		}
	}
	for _, address := range addresses(req.URL) {
		if hmac.Equal(got, signature(s.token, address, form)) {
			return nil
		}
	}
	return webhooks.ErrSignature
}

// namePattern is the form of each name of a reply on the page
// messaging/guides/webhook-request of the vendor (read 2026-12-10, entry T11 of
// twiliofake.Provenance): a capital letter, then letters and digits.
var namePattern = regexp.MustCompile(`^[A-Z][A-Za-z0-9]*$`)

// defaultPorts are the ports that the vendor can add to the address or remove from it.
var defaultPorts = map[string]string{"https": "443", "http": "80"}

// addresses returns the trusted URL, and the same URL with the default port of
// its scheme added or removed. The vendor signs the address with or without that
// port, and its own validator checks both forms
// (https://github.com/twilio/twilio-python/blob/main/twilio/request_validator.py).
// Both forms come from the trusted URL only. A URL with another port has one form.
func addresses(trusted string) []string {
	u, err := url.Parse(trusted)
	if err != nil || u.Host == "" || u.User != nil {
		return []string{trusted}
	}
	port, ok := defaultPorts[u.Scheme]
	if !ok {
		return []string{trusted}
	}
	host := u.Hostname()
	var other string
	switch u.Port() {
	case "":
		other = net.JoinHostPort(host, port)
	case port:
		other = host
		if strings.Contains(host, ":") {
			other = "[" + host + "]"
		}
	default:
		return []string{trusted}
	}
	prefix := u.Scheme + "://" + u.Host
	if !strings.HasPrefix(trusted, prefix) {
		return []string{trusted}
	}
	return []string{trusted, u.Scheme + "://" + other + trusted[len(prefix):]}
}

// signature returns the HMAC-SHA1, with the auth token, of the text that the
// vendor signs (ADR 0050 section 9.6): the public address, then for each name of
// the form in byte order, the name and then its value, with nothing between them.
// The caller compares the result in constant time with hmac.Equal.
//
// Assumed, and not stated on a page of the vendor (ADR 0050 section 10.6): the
// order of the names is byte order, and a name that is present more than one
// time adds the name and then the value one time for each different value, with
// the values in byte order. A reply with words has no such name on the page that
// lists the fields, and Verify refuses a reply with a repeated name. When a test
// with the real vendor shows another rule, only this function changes.
func signature(token, address string, form url.Values) []byte {
	mac := hmac.New(sha1.New, []byte(token))
	mac.Write([]byte(address))
	names := make([]string, 0, len(form))
	for name := range form {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		values := slices.Clone(form[name])
		slices.Sort(values)
		for _, v := range slices.Compact(values) {
			mac.Write([]byte(name))
			mac.Write([]byte(v))
		}
	}
	return mac.Sum(nil)
}

// Meta returns the type "message" and the key of the value MessageSid.
func (s source) Meta(body []byte) (webhooks.Meta, error) {
	form, err := webhooks.DecodeForm(body)
	if err != nil {
		return webhooks.Meta{}, err
	}
	id := form.Get("MessageSid")
	if id == "" {
		return webhooks.Meta{}, errMessageSID
	}
	return webhooks.Meta{Type: EventType, Key: id}, nil
}

var errMessageSID = errors.New("twilio: the reply has no MessageSid\nTry: check that the address of the number at the vendor is the line of twilio_sms that webhooks urls prints")

// ParseInbound reads a verified reply (ADR 0050 section 9.7): MessageSid, From,
// To, and Body. The field OptOutType sets the keyword. The adapter reads no media
// field, so a reply with pictures arrives as a text.
func (p *Provider) ParseInbound(payload []byte) (sms.Inbound, error) {
	form, err := webhooks.DecodeForm(payload)
	if err != nil {
		return sms.Inbound{}, err
	}
	in := sms.Inbound{ID: form.Get("MessageSid"), From: form.Get("From"), To: form.Get("To"), Body: form.Get("Body")}
	if in.ID == "" {
		return sms.Inbound{}, errMessageSID
	}
	switch strings.ToUpper(strings.TrimSpace(form.Get("OptOutType"))) {
	case "STOP":
		in.Keyword = sms.KeywordStop
	case "START":
		in.Keyword = sms.KeywordStart
	case "HELP":
		in.Keyword = sms.KeywordHelp
	}
	return in, nil
}
