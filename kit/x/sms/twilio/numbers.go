package twilio

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/stopyellingatme/spinup/kit/httpc"
	"github.com/stopyellingatme/spinup/kit/x/sms"
)

// The number calls of ADR 0054 section 7.
const (
	// maxTag is the limit of FriendlyName at the vendor, in characters (ADR 0054 section 7.3).
	maxTag = 64
	// readTries is the maximum number of tries of a read and of a release (ADR 0054 sections 7.5 to 7.7).
	readTries = 3
	// defaultSearch and maxSearch are the limits of NumberSearch.Limit (ADR 0054 section 2).
	defaultSearch = 10
	maxSearch     = 50
	// maxPageSize is the largest PageSize of a search (ADR 0054 section 7.1).
	maxPageSize = 150
	// vendorHost is the host of DefaultBaseURL.
	vendorHost = "api.twilio.com"
)

// The codes of a BuyError that the adapter sets itself.
const (
	// CodeNotAllowed is the code of a purchase that the guard refused (ADR 0054 section 5.2).
	CodeNotAllowed = "not_allowed"
	// CodeBadArgument is the code of a purchase with an argument that the adapter cannot send.
	CodeBadArgument = "bad_argument"
)

// tryNotAllowed is the Try: line of a refused purchase (ADR 0054 section 5.2).
const tryNotAllowed = "Try: use the fake in dev (SPINUP_DEV_FAKES with a loopback address), or run the purchase in production."

var (
	numberPattern  = regexp.MustCompile(`^\+[1-9][0-9]{6,14}$`)
	countryPattern = regexp.MustCompile(`^[A-Z]{2}$`)
	digitsPattern  = regexp.MustCompile(`^[0-9]{0,15}$`)
)

// purchaseRule is the table of ADR 0054 section 5.2. It returns nil when a
// purchase is allowed, and an error with the Try: line of the ADR when it is not.
// base is the base URL that the adapter uses, env is config.Base.Env, and
// transport reports whether WithTransport is set. The first row that fits decides.
//
// The rule reads the destination, and not the variable that gave it. It compares
// the host in lower case, with no port and with no dot at its end. It does no
// name lookup, so a host name that only a name server maps to a loopback address
// is refused.
func purchaseRule(base, env string, transport bool) error {
	if transport {
		return nil
	}
	u, err := url.Parse(base)
	if err != nil {
		return fmt.Errorf("twilio: a purchase of a number is not allowed in this process, because the base URL does not parse.\n%s", tryNotAllowed)
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if loopbackHost(host) {
		if env == "production" {
			return fmt.Errorf("twilio: a purchase of a number is not allowed in this process, because the base URL is a loopback host and the environment is production.\n%s", tryNotAllowed)
		}
		return nil
	}
	if base == DefaultBaseURL && env == "production" {
		return nil
	}
	if host == vendorHost {
		return fmt.Errorf("twilio: a purchase of a number is not allowed in this process, because the base URL is the address of the vendor and the environment is %q, not production.\n%s", env, tryNotAllowed)
	}
	return fmt.Errorf("twilio: a purchase of a number is not allowed in this process, because the host %q of the base URL is not a loopback host and is not the address of the vendor.\n%s", host, tryNotAllowed)
}

// loopbackHost reports whether host is localhost, an address in 127.0.0.0/8, or ::1.
// host is in lower case, with no port and with no dot at its end.
func loopbackHost(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// CanBuy returns nil when a purchase of a number is allowed in this process, and
// an error that says why when it is not (ADR 0054 section 5.2). It implements sms.PurchaseGuard.
func (p *Provider) CanBuy() error { return p.buyRefusal }

// numbersPath is the path of the number list of the account.
func (p *Provider) numbersPath() string {
	return apiVersion + "/Accounts/" + p.accountSID + "/IncomingPhoneNumbers"
}

// formHeader is the header of a request with a form body.
var formHeader = http.Header{"Content-Type": {"application/x-www-form-urlencoded"}, "Accept": {"application/json"}}

// BuyNumber buys one number with one request (ADR 0054 sections 1.2, 7.2, 7.3, and 7.4).
// The request names the exact number, sets inboundURL as SmsUrl with the method
// POST, and sends tag as FriendlyName. It sends no voice address, no trunk, no
// address record, no bundle, and no idempotency header. It has no retry. Each
// error is a *sms.BuyError.
func (p *Provider) BuyNumber(ctx context.Context, number, inboundURL, tag string) (sms.OwnedNumber, error) {
	if p.buyRefusal != nil {
		return sms.OwnedNumber{}, &sms.BuyError{Refused: true, Code: CodeNotAllowed}
	}
	if !numberPattern.MatchString(number) || strings.TrimSpace(inboundURL) == "" || tag == "" || utf8.RuneCountInString(tag) > maxTag {
		return sms.OwnedNumber{}, &sms.BuyError{Refused: true, Code: CodeBadArgument}
	}
	form := url.Values{"PhoneNumber": {number}, "SmsUrl": {inboundURL}, "SmsMethod": {http.MethodPost}, "FriendlyName": {tag}}
	res, err := p.client.Do(ctx, httpc.Request{
		Method: http.MethodPost,
		Path:   p.numbersPath() + ".json",
		Header: formHeader.Clone(),
		Body:   []byte(form.Encode()),
	})
	if err != nil {
		code := "network"
		if errors.Is(err, context.DeadlineExceeded) {
			code = "timeout"
		}
		return sms.OwnedNumber{}, &sms.BuyError{Code: code}
	}
	return buyResult(res.Status, res.Body)
}

// ownedJSON is one number of the account in an answer of the vendor.
type ownedJSON struct {
	SID          string `json:"sid"`
	PhoneNumber  string `json:"phone_number"`
	FriendlyName string `json:"friendly_name"`
	SMSURL       string `json:"sms_url"`
}

func (o ownedJSON) owned() sms.OwnedNumber {
	return sms.OwnedNumber{ProviderID: o.SID, Number: o.PhoneNumber, Tag: o.FriendlyName, InboundURL: o.SMSURL}
}

// buyResult maps one complete answer to the result of ADR 0054 section 7.4.
func buyResult(status int, body []byte) (sms.OwnedNumber, error) {
	httpCode := "http_" + strconv.Itoa(status)
	switch {
	case status >= 200 && status < 300:
		var out ownedJSON
		if json.Unmarshal(body, &out) != nil || strings.TrimSpace(out.SID) == "" || strings.TrimSpace(out.PhoneNumber) == "" {
			return sms.OwnedNumber{}, &sms.BuyError{Code: httpCode}
		}
		return out.owned(), nil
	case status >= 400 && status < 500:
		// A 4xx answer says that the vendor did not do the work. This holds for
		// 401, 403, and 429 also.
		if code := vendorCode(body); code > 0 {
			return sms.OwnedNumber{}, &sms.BuyError{Refused: true, Code: strconv.Itoa(code)}
		}
		return sms.OwnedNumber{}, &sms.BuyError{Refused: true, Code: httpCode}
	default:
		// A 3xx status, a 5xx status, and each other status: no answer says what the vendor did.
		return sms.OwnedNumber{}, &sms.BuyError{Code: httpCode}
	}
}

// read sends one read or one release with up to readTries tries (ADR 0054 sections 7.5 to 7.7).
// It tries again after a network error, a 429, or a 5xx. It returns the last
// answer, or an error when the last try got no complete answer.
func (p *Provider) read(ctx context.Context, req httpc.Request) (*httpc.Response, error) {
	var last *httpc.Response
	err := httpc.Retry(ctx, readTries, p.backoff, func(ctx context.Context, _ int) (bool, error) {
		res, err := p.client.Do(ctx, req)
		if err != nil {
			last = nil
			return true, newNetworkCause(err)
		}
		last = res
		return res.Status == http.StatusTooManyRequests || res.Status >= 500, nil
	})
	if err != nil {
		var cause networkCause
		if errors.As(err, &cause) {
			return nil, cause
		}
		return nil, newNetworkCause(err)
	}
	return last, nil
}

// SearchNumbers returns numbers that the vendor offers, that can send and get
// texts, and that need no address record (ADR 0054 sections 7.1 and 7.7). It asks
// the vendor for three times the limit, at most 150, and returns at most the limit.
func (p *Provider) SearchNumbers(ctx context.Context, q sms.NumberSearch) ([]sms.AvailableNumber, error) {
	switch {
	case !countryPattern.MatchString(q.Country):
		return nil, errors.New("twilio: search numbers: the country is not an ISO 3166-1 code with two capital letters.\nTry: pass a code such as US in NumberSearch.Country")
	case !digitsPattern.MatchString(q.AreaCode) || !digitsPattern.MatchString(q.Contains):
		return nil, errors.New("twilio: search numbers: the area code or the part holds a character that is not a digit, or more than 15 digits.\nTry: pass digits only in NumberSearch.AreaCode and NumberSearch.Contains")
	case q.Limit < 0 || q.Limit > maxSearch:
		return nil, fmt.Errorf("twilio: search numbers: the limit %d is outside the range 0 to %d.\nTry: pass a limit from 1 to %d, or zero for %d", q.Limit, maxSearch, maxSearch, defaultSearch)
	}
	limit := q.Limit
	if limit == 0 {
		limit = defaultSearch
	}
	query := url.Values{"SmsEnabled": {"true"}, "PageSize": {strconv.Itoa(min(3*limit, maxPageSize))}}
	if q.AreaCode != "" {
		query.Set("AreaCode", q.AreaCode)
	}
	if q.Contains != "" {
		query.Set("Contains", q.Contains)
	}
	res, err := p.read(ctx, httpc.Request{
		Method: http.MethodGet,
		Path:   apiVersion + "/Accounts/" + p.accountSID + "/AvailablePhoneNumbers/" + q.Country + "/Local.json",
		Query:  query,
		Header: http.Header{"Accept": {"application/json"}},
	})
	if err != nil {
		return nil, fmt.Errorf("twilio: search numbers in %s: %w\nTry: check the connection to the vendor, and search again later", q.Country, err)
	}
	switch {
	case res.Status == http.StatusNotFound:
		return nil, fmt.Errorf("twilio: search numbers in %s: the vendor has no local numbers for texts in the country (HTTP status 404).\nTry: search in another country, or check the list of countries of the vendor", q.Country)
	case res.Status < 200 || res.Status >= 300:
		return nil, fmt.Errorf("twilio: search numbers in %s: the vendor answered with HTTP status %d.\nTry: check TWILIO_ACCOUNT_SID, TWILIO_AUTH_TOKEN, and the status of the vendor, and search again later", q.Country, res.Status)
	}
	var out struct {
		Numbers []struct {
			PhoneNumber         string `json:"phone_number"`
			Locality            string `json:"locality"`
			Region              string `json:"region"`
			Country             string `json:"iso_country"`
			AddressRequirements string `json:"address_requirements"`
			// The decode of encoding/json ignores the case of a name, so "SMS" also fits "sms".
			Capabilities struct {
				Voice bool `json:"voice"`
				SMS   bool `json:"sms"`
				MMS   bool `json:"mms"`
			} `json:"capabilities"`
		} `json:"available_phone_numbers"`
	}
	if err := json.Unmarshal(res.Body, &out); err != nil {
		return nil, fmt.Errorf("twilio: search numbers in %s: the answer of the vendor is not the JSON of a search (HTTP status %d).\nTry: check TWILIO_API_BASE, and search again later", q.Country, res.Status)
	}
	list := make([]sms.AvailableNumber, 0, limit)
	for _, n := range out.Numbers {
		// ADR 0054 section 7.1: the purchase sends no address record.
		if n.AddressRequirements != "none" || !n.Capabilities.SMS || !numberPattern.MatchString(n.PhoneNumber) {
			continue
		}
		list = append(list, sms.AvailableNumber{
			Number: n.PhoneNumber, Locality: n.Locality, Region: n.Region, Country: n.Country,
			SMS: n.Capabilities.SMS, MMS: n.Capabilities.MMS, Voice: n.Capabilities.Voice,
		})
		if len(list) == limit {
			break
		}
	}
	return list, nil
}

// FindNumber reads the number of the account with its tag and its inbound
// address (ADR 0054 section 7.5). It returns an error that wraps
// sms.ErrNumberNotOwned when the list holds no entry with the exact number.
func (p *Provider) FindNumber(ctx context.Context, number string) (sms.OwnedNumber, error) {
	if !numberPattern.MatchString(number) {
		return sms.OwnedNumber{}, errors.New("twilio: find a number: the number is not in E.164 form.\nTry: pass a number such as +15555550100")
	}
	res, err := p.read(ctx, httpc.Request{
		Method: http.MethodGet,
		Path:   p.numbersPath() + ".json",
		Query:  url.Values{"PhoneNumber": {number}},
		Header: http.Header{"Accept": {"application/json"}},
	})
	if err != nil {
		return sms.OwnedNumber{}, fmt.Errorf("twilio: find a number: %w\nTry: check the connection to the vendor, and read again later", err)
	}
	if res.Status < 200 || res.Status >= 300 {
		return sms.OwnedNumber{}, fmt.Errorf("twilio: find a number: the vendor answered with HTTP status %d.\nTry: check TWILIO_ACCOUNT_SID, TWILIO_AUTH_TOKEN, and the status of the vendor, and read again later", res.Status)
	}
	var out struct {
		Numbers []ownedJSON `json:"incoming_phone_numbers"`
	}
	if err := json.Unmarshal(res.Body, &out); err != nil {
		return sms.OwnedNumber{}, fmt.Errorf("twilio: find a number: the answer of the vendor is not the JSON of a list (HTTP status %d).\nTry: check TWILIO_API_BASE, and read again later", res.Status)
	}
	// The filter of the vendor can also match a part of a number, so only the exact number counts.
	for _, n := range out.Numbers {
		if n.PhoneNumber == number && strings.TrimSpace(n.SID) != "" {
			return n.owned(), nil
		}
	}
	return sms.OwnedNumber{}, fmt.Errorf("twilio: find a number: %w.\nTry: check the number in the console of the vendor", sms.ErrNumberNotOwned)
}

// ReleaseNumber gives the number back to the vendor (ADR 0054 section 7.6). A 2xx
// answer and a 404 answer are a success. It tries up to 3 times after a network
// error, a 429, or a 5xx, because a repeat of the delete of one ID is safe.
func (p *Provider) ReleaseNumber(ctx context.Context, providerID string) error {
	if !sidPattern.MatchString(providerID) {
		return errors.New("twilio: release a number: the number ID is empty or has a character that is not a letter or a digit.\nTry: pass the provider ID that BuyNumber returned")
	}
	res, err := p.read(ctx, httpc.Request{
		Method: http.MethodDelete,
		Path:   p.numbersPath() + "/" + providerID + ".json",
		Header: http.Header{"Accept": {"application/json"}},
	})
	if err != nil {
		return fmt.Errorf("twilio: release the number %s: %w\nTry: check the connection to the vendor, and release again later", providerID, err)
	}
	if (res.Status >= 200 && res.Status < 300) || res.Status == http.StatusNotFound {
		return nil
	}
	return fmt.Errorf("twilio: release the number %s: the vendor answered with HTTP status %d.\nTry: check TWILIO_ACCOUNT_SID, TWILIO_AUTH_TOKEN, and the status of the vendor, and release again later", providerID, res.Status)
}
