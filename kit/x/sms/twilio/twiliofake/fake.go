// Package twiliofake is an in-memory fake of the texts API of Twilio for tests
// and dev (ADR 0050 section 10). It holds no recorded payload: each payload is
// synthetic. Each behavior of the fake has an entry in [Provenance] with its
// source page and the date.
//
// The adapter does not import this package. An app uses it in its tests and in
// its dev program api/cmd/fakes/main.go only.
package twiliofake

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/stopyellingatme/spinup/kit/x/sms/twilio"
)

// Options configure the fake.
type Options struct {
	// AccountSID and AuthToken are the credentials that the fake accepts and signs with. Empty means the dev values.
	AccountSID string
	AuthToken  string
	// Now is the clock. Zero means time.Now.
	Now func() time.Time
	// Client sends the replies. Zero means a client with a time limit of 10 seconds.
	Client *http.Client
}

// Request is one API request that the fake got.
type Request struct {
	Method string
	Path   string
	Header http.Header
	Body   []byte
}

// Message is one text that the fake accepted.
type Message struct {
	SID, To, From string
	// Body is empty after a redact (T14).
	Body   string
	Status string
	// At is the time of the send, by the clock of the fake.
	At time.Time
}

// InboundInput describes a synthetic reply.
type InboundInput struct {
	From, To, Body string
	// OptOutType is sent as the field of that name when it is not empty (T13).
	OptOutType string
}

// The vendor codes of the fake. Each one is a guess or a page fact, as its entry says.
const (
	codeAuth         = 20003 // T3: a guess
	codeNotFound     = 20404 // T14: a guess
	codeBodyRequired = 21602 // T4: a guess
	codeFromRequired = 21603 // T4: a guess
	codeToRequired   = 21604 // T4: a guess
	codeFromUnknown  = 21606 // T8: a guess
	codeBodyTooLong  = 21617 // T7: a guess
	codeOptedOut     = twilio.CodeOptedOut
	maxBodyChars     = 1600
	messagesPath     = "/2010-04-01/Accounts/{AccountSid}/Messages.json"
	messagePath      = "/2010-04-01/Accounts/{AccountSid}/Messages/{Sid}.json"
)

// The keywords of the vendor (T10).
var (
	stopWords  = []string{"STOP", "STOPALL", "UNSUBSCRIBE", "CANCEL", "END", "QUIT", "REVOKE", "OPTOUT"}
	startWords = []string{"START", "UNSTOP"}
)

var numberPattern = regexp.MustCompile(`^\+[1-9][0-9]{6,14}$`)

type failure struct {
	path         string
	status, code int
}

type block struct{ sender, person string }

// Fake is a concurrent, in-memory texts API and reply sender.
type Fake struct {
	mu      sync.Mutex
	o       Options
	seq     int
	numbers map[string]*numberEntry
	// offered is the list of Offer. Nil means the default numbers of ADR 0054 section 8.2.
	offered  []string
	messages []*Message
	inbound  map[string]*Message
	blocked  map[block]bool
	requests []Request
	failures []failure
}

// New returns a fake with no listener.
func New(o Options) *Fake {
	if o.AccountSID == "" {
		o.AccountSID = twilio.DevAccountSID
	}
	if o.AuthToken == "" {
		o.AuthToken = twilio.DevAuthToken
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Client == nil {
		o.Client = &http.Client{Timeout: 10 * time.Second}
	}
	return &Fake{o: o, numbers: map[string]*numberEntry{}, blocked: map[block]bool{}, inbound: map[string]*Message{}}
}

// route is one route of the fake. Each one has an entry in Provenance.
type route struct {
	// name is the route in the form of the vendor page, for the provenance check.
	name string
	// pattern is the pattern of the mux. A mux wildcard is a whole segment, so the
	// message route has {file} where the page has {Sid}.json.
	pattern string
	control bool
	serve   func(f *Fake, w http.ResponseWriter, r *http.Request, body []byte)
}

var routes = []route{
	{"POST " + messagesPath, "POST " + messagesPath, false, (*Fake).send},
	{"POST " + messagePath, "POST /2010-04-01/Accounts/{AccountSid}/Messages/{file}", false, (*Fake).redact},
	{"GET " + messagePath, "GET /2010-04-01/Accounts/{AccountSid}/Messages/{file}", false, (*Fake).getMessage},
	{"POST /_fake/numbers", "POST /_fake/numbers", true, (*Fake).controlNumber},
	{"POST /_fake/inbound", "POST /_fake/inbound", true, (*Fake).controlInbound},
	{"GET /_fake/messages", "GET /_fake/messages", true, (*Fake).controlMessages},
	{"GET " + searchPath, "GET " + searchPath, false, (*Fake).search},
	{"POST " + numbersPath, "POST " + numbersPath, false, (*Fake).buy},
	{"GET " + numbersPath, "GET " + numbersPath, false, (*Fake).listNumbers},
	{"DELETE " + numberPath, "DELETE /2010-04-01/Accounts/{AccountSid}/IncomingPhoneNumbers/{file}", false, (*Fake).release},
	{"POST " + numberPath, "POST /2010-04-01/Accounts/{AccountSid}/IncomingPhoneNumbers/{file}", false, (*Fake).update},
}

// routeNames returns "METHOD path" for each route of Handler, in the form of the vendor page.
func routeNames() []string {
	out := make([]string, 0, len(routes))
	for _, r := range routes {
		out = append(out, r.name)
	}
	return out
}

// Handler serves the API of the vendor and the control routes of ADR 0050 section 10.3.
func (f *Fake) Handler() http.Handler {
	mux := http.NewServeMux()
	for _, rt := range routes {
		mux.HandleFunc(rt.pattern, func(w http.ResponseWriter, r *http.Request) {
			body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
			if err != nil {
				writeError(w, http.StatusBadRequest, 0, "the body could not be read")
				return
			}
			if !f.admit(w, r, body, rt.control) {
				return
			}
			rt.serve(f, w, r, body)
		})
	}
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if f.admit(w, r, body, false) {
			writeError(w, http.StatusNotFound, codeNotFound, "the fake has no such route")
		}
	})
	return mux
}

// admit records an API request, checks the credentials of an API route (T2, T3),
// and answers a failure of FailNext. It reports whether the route runs.
func (f *Fake) admit(w http.ResponseWriter, r *http.Request, body []byte, control bool) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !control {
		f.requests = append(f.requests, Request{Method: r.Method, Path: r.URL.Path, Header: r.Header.Clone(), Body: slices.Clone(body)})
		user, pass, ok := r.BasicAuth()
		account := r.PathValue("AccountSid")
		if !ok || !same(user, f.o.AccountSID) || !same(pass, f.o.AuthToken) || (account != "" && account != f.o.AccountSID) {
			writeError(w, http.StatusUnauthorized, codeAuth, "Authenticate")
			return false
		}
	}
	for i, fail := range f.failures {
		if fail.path == r.URL.Path {
			f.failures = append(f.failures[:i], f.failures[i+1:]...)
			writeError(w, fail.status, fail.code, "an injected failure")
			return false
		}
	}
	return true
}

func same(a, b string) bool { return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1 }

type transport struct{ h http.Handler }

func (t transport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Body != nil {
		defer r.Body.Close()
	}
	if err := r.Context().Err(); err != nil {
		return nil, err
	}
	served := r
	if served.Body == nil {
		// A client request with no body has a nil Body, and a handler reads a server request.
		served = r.Clone(r.Context())
		served.Body = http.NoBody
	}
	rec := httptest.NewRecorder()
	t.h.ServeHTTP(rec, served)
	res := rec.Result()
	res.Request = r
	return res, nil
}

// Transport returns a transport that serves each request from the fake with no socket.
func (f *Fake) Transport() http.RoundTripper { return transport{f.Handler()} }

// Requests returns each API request that the fake got: the method, the path, the header, and the body.
// It holds no request of a control route.
func (f *Fake) Requests() []Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]Request, len(f.requests))
	for i, r := range f.requests {
		out[i] = Request{Method: r.Method, Path: r.Path, Header: r.Header.Clone(), Body: slices.Clone(r.Body)}
	}
	return out
}

// FailNext makes the next request on path answer with status and, when code is not 0, the vendor code.
// The body is the error JSON of T6.
func (f *Fake) FailNext(path string, status, code int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failures = append(f.failures, failure{path, status, code})
}

// AddNumber makes a sender number. inboundURL is the address that gets the replies to it. It can be empty.
// A second call for the same number replaces the address. The number is a number
// of the account with an empty label (ADR 0054 section 8.3).
func (f *Fake) AddNumber(number, inboundURL string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if n, ok := f.numbers[number]; ok {
		n.inbound = inboundURL
		return
	}
	f.numbers[number] = &numberEntry{sid: f.nextNumberSID(), inbound: inboundURL}
}

// Messages returns each text that the fake accepted, in order. The body is empty after a redact.
func (f *Fake) Messages() []Message {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]Message, len(f.messages))
	for i, m := range f.messages {
		out[i] = *m
	}
	return out
}

// Blocked reports whether the person stopped texts of the sender number (T10).
func (f *Fake) Blocked(sender, person string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.blocked[block{sender, person}]
}

// nextSID returns a new synthetic message SID. The caller holds the lock.
func (f *Fake) nextSID() string {
	f.seq++
	return fmt.Sprintf("SM%032x", f.seq)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	data, _ := json.Marshal(v)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(data)
}

// writeError answers with the error JSON of T6: code, message, more_info, and status.
// With code 0 the body has no code and no more_info.
func writeError(w http.ResponseWriter, status, code int, message string) {
	body := map[string]any{"message": message, "status": status}
	if code != 0 {
		body["code"] = code
		body["more_info"] = fmt.Sprintf("https://www.twilio.com/docs/errors/%d", code)
	}
	writeJSON(w, status, body)
}

func messageJSON(accountSID string, m *Message) map[string]any {
	direction := "outbound-api"
	if m.Status == "received" {
		direction = "inbound"
	}
	return map[string]any{
		"sid": m.SID, "account_sid": accountSID, "to": m.To, "from": m.From, "body": m.Body,
		"status": m.Status, "direction": direction, "num_segments": "1", "api_version": "2010-04-01",
	}
}

// T34.
func (f *Fake) getMessage(w http.ResponseWriter, r *http.Request, _ []byte) {
	sid, ok := strings.CutSuffix(r.PathValue("file"), ".json")
	if !ok || sid == "" {
		writeError(w, http.StatusNotFound, codeNotFound, "the fake has no such route")
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if m := f.inbound[sid]; m != nil {
		writeJSON(w, http.StatusOK, messageJSON(f.o.AccountSID, m))
		return
	}
	for _, m := range f.messages {
		if m.SID == sid {
			writeJSON(w, http.StatusOK, messageJSON(f.o.AccountSID, m))
			return
		}
	}
	writeError(w, http.StatusNotFound, codeNotFound, "The requested resource was not found")
}

// T1, T4, T5, T7, T8, T9.
func (f *Fake) send(w http.ResponseWriter, _ *http.Request, body []byte) {
	form, err := url.ParseQuery(string(body))
	if err != nil {
		writeError(w, http.StatusBadRequest, 0, "the body is not a form")
		return
	}
	to, from, text := form.Get("To"), form.Get("From"), form.Get("Body")
	switch {
	case to == "":
		writeError(w, http.StatusBadRequest, codeToRequired, "A 'To' phone number is required.")
		return
	case from == "":
		writeError(w, http.StatusBadRequest, codeFromRequired, "A 'From' phone number is required.")
		return
	case text == "":
		writeError(w, http.StatusBadRequest, codeBodyRequired, "Message body is required.")
		return
	case utf8.RuneCountInString(text) > maxBodyChars:
		writeError(w, http.StatusBadRequest, codeBodyTooLong, "The concatenated message body exceeds the 1600 character limit.")
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.numbers[from]; !ok {
		writeError(w, http.StatusBadRequest, codeFromUnknown, "The 'From' number is not a number of the account.")
		return
	}
	if f.blocked[block{from, to}] {
		writeError(w, http.StatusBadRequest, codeOptedOut, "Attempt to send to unsubscribed recipient")
		return
	}
	m := &Message{SID: f.nextSID(), To: to, From: from, Body: text, Status: "queued", At: f.o.Now()}
	f.messages = append(f.messages, m)
	writeJSON(w, http.StatusCreated, messageJSON(f.o.AccountSID, m))
}

// T14.
func (f *Fake) redact(w http.ResponseWriter, r *http.Request, body []byte) {
	sid, ok := strings.CutSuffix(r.PathValue("file"), ".json")
	if !ok || sid == "" {
		writeError(w, http.StatusNotFound, codeNotFound, "the fake has no such route")
		return
	}
	form, err := url.ParseQuery(string(body))
	if err != nil || len(form) != 1 || !form.Has("Body") || form.Get("Body") != "" {
		writeError(w, http.StatusBadRequest, 0, "the fake supports only the redact: a form with Body and an empty value")
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, m := range f.messages {
		if m.SID == sid {
			m.Body = ""
			writeJSON(w, http.StatusOK, messageJSON(f.o.AccountSID, m))
			return
		}
	}
	writeError(w, http.StatusNotFound, codeNotFound, "The requested resource was not found")
}

// T16.
func (f *Fake) controlNumber(w http.ResponseWriter, _ *http.Request, body []byte) {
	var in struct {
		Number string `json:"number"`
		URL    string `json:"url"`
	}
	if err := json.Unmarshal(body, &in); err != nil || !numberPattern.MatchString(in.Number) {
		writeError(w, http.StatusBadRequest, 0, `the body must be {"number": "+15555550100", "url": "<inbound address>"}, with a number in E.164 form`)
		return
	}
	if in.URL != "" {
		if u, err := url.Parse(in.URL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			writeError(w, http.StatusBadRequest, 0, "url must be an absolute http or https address, or empty")
			return
		}
	}
	f.AddNumber(in.Number, in.URL)
	writeJSON(w, http.StatusCreated, map[string]string{"number": in.Number, "url": in.URL})
}

// T17.
func (f *Fake) controlInbound(w http.ResponseWriter, r *http.Request, body []byte) {
	var in struct {
		From       string `json:"from"`
		To         string `json:"to"`
		Body       string `json:"body"`
		OptOutType string `json:"opt_out_type"`
	}
	if err := json.Unmarshal(body, &in); err != nil || in.From == "" || in.To == "" {
		writeError(w, http.StatusBadRequest, 0, "the body must be JSON with from and to, and can hold body and opt_out_type")
		return
	}
	sid, err := f.Inbound(r.Context(), InboundInput{From: in.From, To: in.To, Body: in.Body, OptOutType: in.OptOutType})
	switch {
	case errors.Is(err, errNoNumber):
		writeError(w, http.StatusNotFound, 0, "the fake has no such number: add it with POST /_fake/numbers")
	case err != nil:
		writeJSON(w, http.StatusBadGateway, map[string]string{"message_sid": sid, "message": "the reply was not delivered"})
	default:
		writeJSON(w, http.StatusCreated, map[string]string{"message_sid": sid})
	}
}

// T18.
func (f *Fake) controlMessages(w http.ResponseWriter, _ *http.Request, _ []byte) {
	list := f.Messages()
	out := make([]map[string]any, 0, len(list))
	for i := range list {
		out = append(out, messageJSON(f.o.AccountSID, &list[i]))
	}
	writeJSON(w, http.StatusOK, map[string]any{"messages": out})
}

var errNoNumber = errors.New("twiliofake: the fake has no such number")

// Inbound sends one reply of a person: a signed form request to the inbound address of the number (T11, T12).
// It first applies the keyword rule of T10. A number with no inbound address gets the block and no request.
// It sends the request one time, and does not send it again after a failure (T15).
func (f *Fake) Inbound(ctx context.Context, in InboundInput) (messageSID string, err error) {
	f.mu.Lock()
	n, ok := f.numbers[in.To]
	if !ok {
		f.mu.Unlock()
		return "", fmt.Errorf("send a reply: %w\nTry: add the number with AddNumber or POST /_fake/numbers first", errNoNumber)
	}
	word := strings.ToUpper(strings.TrimSpace(in.Body))
	switch {
	case slices.Contains(stopWords, word):
		f.blocked[block{in.To, in.From}] = true
	case slices.Contains(startWords, word):
		delete(f.blocked, block{in.To, in.From})
	}
	messageSID = f.nextSID()
	f.inbound[messageSID] = &Message{SID: messageSID, From: in.From, To: in.To, Body: in.Body, Status: "received", At: f.o.Now()}
	target := n.inbound
	f.mu.Unlock()
	if target == "" {
		return messageSID, nil
	}
	form := Form(f.o.AccountSID, messageSID, in)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, strings.NewReader(form.Encode()))
	if err != nil {
		return messageSID, fmt.Errorf("twiliofake: send the reply %s: the inbound address does not parse: %w\nTry: set an absolute http or https address with AddNumber", messageSID, err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set(twilio.SignatureHeader, Sign(f.o.AuthToken, target, form))
	res, err := f.o.Client.Do(req)
	if err != nil {
		return messageSID, fmt.Errorf("twiliofake: send the reply %s: %w\nTry: check that the app runs and listens at the inbound address of the number", messageSID, err)
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 1<<20))
	_ = res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return messageSID, fmt.Errorf("twiliofake: send the reply %s: the inbound address answered with HTTP status %d, and the fake does not send it again\nTry: check the log of the app, then send the reply again", messageSID, res.StatusCode)
	}
	return messageSID, nil
}

// Form returns the form of one reply (T11). A test posts it straight to a handler.
// It sends OptOutType only when the input names it (T13).
func Form(accountSID, messageSID string, in InboundInput) url.Values {
	form := url.Values{
		"MessageSid":  {messageSID},
		"AccountSid":  {accountSID},
		"From":        {in.From},
		"To":          {in.To},
		"Body":        {in.Body},
		"NumMedia":    {"0"},
		"NumSegments": {"1"},
	}
	if in.OptOutType != "" {
		form.Set("OptOutType", in.OptOutType)
	}
	return form
}

// Sign returns the header value for a request to address with the form (T12): the
// standard base64 of the HMAC-SHA1, with the auth token, of the address followed by
// each name and its value, with the names in byte order. For a name that is present
// more than one time it adds the name and a value one time for each different value,
// in byte order. That part is assumed (ADR 0050 section 10.6).
//
// This function shares no code with the check of the adapter, so that a test of the
// pair and the fixed vector of the adapter guard each other.
func Sign(authToken, address string, form url.Values) string {
	var text bytes.Buffer
	text.WriteString(address)
	keys := make([]string, 0, len(form))
	for k := range form {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		seen := map[string]bool{}
		var values []string
		for _, v := range form[k] {
			if !seen[v] {
				seen[v] = true
				values = append(values, v)
			}
		}
		sort.Strings(values)
		for _, v := range values {
			text.WriteString(k + v)
		}
	}
	mac := hmac.New(sha1.New, []byte(authToken))
	mac.Write(text.Bytes())
	return base64.StdEncoding.EncodeToString(mac.Sum(nil))
}
