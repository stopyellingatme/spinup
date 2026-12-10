package twiliofake

import (
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// The number routes of ADR 0054 section 8.
const (
	searchPath  = "/2010-04-01/Accounts/{AccountSid}/AvailablePhoneNumbers/{CountryCode}/Local.json"
	numbersPath = "/2010-04-01/Accounts/{AccountSid}/IncomingPhoneNumbers.json"
	numberPath  = "/2010-04-01/Accounts/{AccountSid}/IncomingPhoneNumbers/{Sid}.json"
	// codeNotAvailable is the code of a purchase of a number that the account cannot buy (T22).
	codeNotAvailable = 21422
	// defaultPageSize and maxPageSize are the limits of PageSize of a search.
	defaultPageSize = 50
	maxPageSize     = 1000
	// defaultArea is the area code of the default offer with no area code (ADR 0054 section 8.2).
	defaultArea = "555"
)

// defaultOffer is the form of a number of the default offer: the area code, then 5550100 to 5550104.
var (
	defaultOffer = regexp.MustCompile(`^\+1[2-9][0-9]{2}555010[0-4]$`)
	areaPattern  = regexp.MustCompile(`^[2-9][0-9]{2}$`)
)

// numberEntry is one number of the account of the fake.
type numberEntry struct {
	sid     string
	inbound string
	// tag is the label of the purchase. It is empty for a number of AddNumber.
	tag string
	// trunk is the TrunkSid of the last update (T30). It is empty with no trunk.
	trunk string
}

// OwnedNumber is one number of the account of the fake.
type OwnedNumber struct {
	// SID is the ID of the number. It starts with PN.
	SID    string
	Number string
	// Tag is the FriendlyName of the purchase. It is empty for a number of AddNumber.
	Tag string
	// InboundURL is the SmsUrl of the purchase, or the address of AddNumber.
	InboundURL string
}

// nextNumberSID returns a new synthetic number SID. The caller holds the lock.
func (f *Fake) nextNumberSID() string {
	f.seq++
	return fmt.Sprintf("PN%032x", f.seq)
}

// Offer sets the numbers that a search returns and that a purchase accepts (T29).
// With no call, the fake offers the five fiction numbers of ADR 0054 section 8.2.
// A call with no number makes the offer empty.
func (f *Fake) Offer(numbers ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.offered = append([]string{}, numbers...)
}

// Owned returns the numbers of the account with their tags and their inbound
// addresses, in the order of the numbers (T29). It holds the numbers of a
// purchase and of AddNumber, and no released number.
func (f *Fake) Owned() []OwnedNumber {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]OwnedNumber, 0, len(f.numbers))
	for number, e := range f.numbers {
		out = append(out, OwnedNumber{SID: e.sid, Number: number, Tag: e.tag, InboundURL: e.inbound})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Number < out[j].Number })
	return out
}

// offers reports whether the fake offers number. The caller holds the lock.
func (f *Fake) offers(number string) bool {
	if f.offered != nil {
		return slices.Contains(f.offered, number)
	}
	return defaultOffer.MatchString(number)
}

// candidates returns the numbers of a search before the filters. The caller holds the lock.
// The default offer is for a country of the North American plan only, because the
// fiction range 555-0100 to 555-0199 is a range of that plan.
func (f *Fake) candidates(country, area string) []string {
	if f.offered != nil {
		return slices.Clone(f.offered)
	}
	if country != "US" && country != "CA" {
		return nil
	}
	if area == "" {
		area = defaultArea
	}
	if !areaPattern.MatchString(area) {
		return nil
	}
	out := make([]string, 0, 5)
	for i := range 5 {
		out = append(out, "+1"+area+"555010"+strconv.Itoa(i))
	}
	return out
}

// T19, T20, T29.
func (f *Fake) search(w http.ResponseWriter, r *http.Request, _ []byte) {
	country := r.PathValue("CountryCode")
	q := r.URL.Query()
	area, contains := q.Get("AreaCode"), q.Get("Contains")
	size := defaultPageSize
	if v := q.Get("PageSize"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > maxPageSize {
			writeError(w, http.StatusBadRequest, 0, "PageSize must be a number from 1 to 1000")
			return
		}
		size = n
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	list := make([]map[string]any, 0, 5)
	for _, n := range f.candidates(country, area) {
		_, owned := f.numbers[n]
		switch {
		case owned,
			area != "" && !strings.HasPrefix(n, "+1"+area),
			contains != "" && !strings.Contains(strings.TrimPrefix(n, "+"), contains):
			continue
		}
		list = append(list, map[string]any{
			"friendly_name": n, "phone_number": n, "locality": "Fiction", "region": "ZZ", "iso_country": country,
			"address_requirements": "none", "beta": false,
			"capabilities": map[string]bool{"voice": true, "sms": true, "mms": true},
		})
		if len(list) == size {
			break
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"available_phone_numbers": list, "uri": r.URL.Path})
}

func numberJSON(accountSID, number string, e *numberEntry) map[string]any {
	var trunk any
	if e.trunk != "" {
		trunk = e.trunk
	}
	return map[string]any{
		"sid": e.sid, "account_sid": accountSID, "phone_number": number, "friendly_name": e.tag,
		"sms_url": e.inbound, "sms_method": http.MethodPost, "api_version": "2010-04-01", "trunk_sid": trunk,
		"capabilities": map[string]bool{"voice": true, "sms": true, "mms": true},
	}
}

// T21, T22, T25, T28.
func (f *Fake) buy(w http.ResponseWriter, _ *http.Request, body []byte) {
	form, err := url.ParseQuery(string(body))
	if err != nil {
		writeError(w, http.StatusBadRequest, 0, "the body is not a form")
		return
	}
	number := form.Get("PhoneNumber")
	if !numberPattern.MatchString(number) {
		writeError(w, http.StatusBadRequest, 0, "the fake needs PhoneNumber in E.164 form, and it does not pick a number for an AreaCode")
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, owned := f.numbers[number]; owned || !f.offers(number) {
		writeError(w, http.StatusBadRequest, codeNotAvailable, "PhoneNumber is not available.")
		return
	}
	e := &numberEntry{sid: f.nextNumberSID(), inbound: form.Get("SmsUrl"), tag: form.Get("FriendlyName")}
	f.numbers[number] = e
	writeJSON(w, http.StatusCreated, numberJSON(f.o.AccountSID, number, e))
}

// T23, T26.
func (f *Fake) listNumbers(w http.ResponseWriter, r *http.Request, _ []byte) {
	filter := r.URL.Query().Get("PhoneNumber")
	f.mu.Lock()
	defer f.mu.Unlock()
	numbers := make([]string, 0, len(f.numbers))
	for n := range f.numbers {
		if filter == "" || n == filter {
			numbers = append(numbers, n)
		}
	}
	sort.Strings(numbers)
	list := make([]map[string]any, 0, len(numbers))
	for _, n := range numbers {
		list = append(list, numberJSON(f.o.AccountSID, n, f.numbers[n]))
	}
	writeJSON(w, http.StatusOK, map[string]any{"incoming_phone_numbers": list, "uri": r.URL.Path})
}

// T24, T27.
func (f *Fake) release(w http.ResponseWriter, r *http.Request, _ []byte) {
	sid, ok := strings.CutSuffix(r.PathValue("file"), ".json")
	if !ok || sid == "" {
		writeError(w, http.StatusNotFound, codeNotFound, "the fake has no such route")
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for n, e := range f.numbers {
		if e.sid == sid {
			delete(f.numbers, n)
			w.WriteHeader(http.StatusNoContent)
			return
		}
	}
	writeError(w, http.StatusNotFound, codeNotFound, "The requested resource was not found")
}

// Trunk returns the trunk ID that the number has after an update with TrunkSid (T33).
// ok is false for a number that the fake does not have, and for a number with no trunk.
func (f *Fake) Trunk(number string) (trunkSID string, ok bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	e, found := f.numbers[number]
	if !found || e.trunk == "" {
		return "", false
	}
	return e.trunk, true
}

// T30, T31, T32. The fake supports only the update of TrunkSid. A text to the number
// still goes to its SmsUrl, and a send from it still works.
func (f *Fake) update(w http.ResponseWriter, r *http.Request, body []byte) {
	sid, ok := strings.CutSuffix(r.PathValue("file"), ".json")
	if !ok || sid == "" {
		writeError(w, http.StatusNotFound, codeNotFound, "the fake has no such route")
		return
	}
	form, err := url.ParseQuery(string(body))
	if err != nil || len(form) != 1 || len(form["TrunkSid"]) != 1 {
		writeError(w, http.StatusBadRequest, 0, "the fake supports only the update of TrunkSid: a form with one TrunkSid value")
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for n, e := range f.numbers {
		if e.sid == sid {
			e.trunk = form.Get("TrunkSid")
			writeJSON(w, http.StatusOK, numberJSON(f.o.AccountSID, n, e))
			return
		}
	}
	writeError(w, http.StatusNotFound, codeNotFound, "The requested resource was not found")
}
