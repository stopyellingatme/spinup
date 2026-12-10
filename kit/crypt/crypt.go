package crypt

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
)

// ErrNoKeys marks a process with no data key.
var ErrNoKeys = errors.New("crypt: no data key is set")

// ErrUnknownKey marks a value whose key is not in the keyring.
var ErrUnknownKey = errors.New("crypt: the key of the value is not in the keyring")

// ErrOpen marks a value that does not open: it is damaged, it has another format, or it belongs to another place.
var ErrOpen = errors.New("crypt: the value does not open")

const (
	version      = "sc1"
	nonceSize    = 12
	tagSize      = 16
	maxPlaintext = 65536
	maxRow       = 500
)

var (
	namePattern = regexp.MustCompile(`^[a-z_][a-z0-9_]{0,62}$`)
	idPattern   = regexp.MustCompile(`^[a-z0-9]{1,16}$`)
	// data is unpadded base64url. Strict decoding refuses other padding bits, so
	// each text gives other bytes.
	data = base64.RawURLEncoding.Strict()
)

// Context names the place of one sealed value. Each field is a part of the check.
type Context struct {
	// Table is the table name. Required.
	Table string
	// Column is the column name. Required.
	Column string
	// TenantID is the tenant of the row. It is 0 only for a table with no tenant.
	TenantID int64
	// Row names the row inside the table and the tenant: the primary key as text, or a unique key of the row.
	// It never changes for the life of the row. Required.
	Row string
}

// check applies the rules of ADR 0048 section 4.2. The error never holds the Row.
func (c Context) check() error {
	var why string
	switch {
	case !namePattern.MatchString(c.Table):
		why = "the table name must match " + namePattern.String()
	case !namePattern.MatchString(c.Column):
		why = "the column name must match " + namePattern.String()
	case c.TenantID < 0:
		why = "the tenant ID must be 0 or more"
	case c.Row == "":
		why = "the Row is empty"
	case len(c.Row) > maxRow:
		why = fmt.Sprintf("the Row has more than %d bytes", maxRow)
	case strings.IndexByte(c.Row, 0) >= 0:
		why = "the Row holds a zero byte"
	default:
		return nil
	}
	return fmt.Errorf("crypt: the Context is not valid: %s.\nTry: build the Context from a valid table name, column name, tenant ID, and row key", why)
}

// aad returns the associated data of ADR 0048 section 4.1. The zero byte
// separates the fields, and check keeps a zero byte out of each field.
func aad(c Context) string {
	return version + "\x00" + c.Table + "\x00" + c.Column + "\x00" + strconv.FormatInt(c.TenantID, 10) + "\x00" + c.Row
}

// Keyring holds the data keys of the process. It is safe for use by many goroutines.
type Keyring struct {
	// s is a pointer, so a format of a Keyring value shows an address and no key.
	s *keyState
}

type keyState struct {
	primary string
	ids     []string
	aeads   map[string]cipher.AEAD
}

func newKeyring(ids []string, keys [][]byte) (*Keyring, error) {
	s := &keyState{primary: ids[0], ids: ids, aeads: make(map[string]cipher.AEAD, len(ids))}
	for i, id := range ids {
		block, err := aes.NewCipher(keys[i])
		if err != nil {
			return nil, fmt.Errorf("crypt: DATA_KEYS entry %d: the key does not make a cipher.\nTry: make each key with openssl rand -base64 32", i+1)
		}
		gcm, err := cipher.NewGCM(block)
		if err != nil {
			return nil, fmt.Errorf("crypt: DATA_KEYS entry %d: the key does not make a cipher.\nTry: make each key with openssl rand -base64 32", i+1)
		}
		s.aeads[id] = gcm
	}
	return &Keyring{s: s}, nil
}

func (k *Keyring) state() *keyState {
	if k == nil {
		return nil
	}
	return k.s
}

func noKeys() error {
	return fmt.Errorf("%w.\nTry: set DATA_KEYS to one or more <id>:<key> entries (openssl rand -base64 32 prints a key), then start the process again", ErrNoKeys)
}

func openError(c Context) error {
	return fmt.Errorf("%w (%s.%s).\nTry: build the Context of the Seal call again, and check that nobody changed or moved the value", ErrOpen, c.Table, c.Column)
}

// Seal encrypts plaintext for the place c with the primary key. The result is text for a text column.
func (k *Keyring) Seal(c Context, plaintext []byte) (string, error) {
	s := k.state()
	if s == nil {
		return "", noKeys()
	}
	if err := c.check(); err != nil {
		return "", err
	}
	if len(plaintext) > maxPlaintext {
		return "", fmt.Errorf("crypt: the plaintext of %s.%s has %d bytes, over the limit of %d.\nTry: seal a value of at most %d bytes, such as a token or a key", c.Table, c.Column, len(plaintext), maxPlaintext, maxPlaintext)
	}
	out := make([]byte, nonceSize, nonceSize+len(plaintext)+tagSize)
	if _, err := rand.Read(out); err != nil {
		return "", fmt.Errorf("crypt: cannot read a random value: %w.\nTry: check the random source of the host", err)
	}
	out = s.aeads[s.primary].Seal(out, out, plaintext, []byte(aad(c)))
	return version + "." + s.primary + "." + data.EncodeToString(out), nil
}

// parse splits a sealed value. It refuses a value with another form. The base64
// decoder skips CR and LF, so parse refuses a value that holds one of them.
func parse(sealed string) (id, body string, ok bool) {
	if strings.ContainsAny(sealed, "\r\n") {
		return "", "", false
	}
	v, rest, ok1 := strings.Cut(sealed, ".")
	id, body, ok2 := strings.Cut(rest, ".")
	if !ok1 || !ok2 || v != version || !idPattern.MatchString(id) || body == "" || strings.Contains(body, ".") {
		return "", "", false
	}
	return id, body, true
}

// Open decrypts a value of Seal. It succeeds only with the Context of the Seal call.
func (k *Keyring) Open(c Context, sealed string) ([]byte, error) {
	plain, _, err := k.open(c, sealed)
	return plain, err
}

func (k *Keyring) open(c Context, sealed string) ([]byte, string, error) {
	s := k.state()
	if s == nil {
		return nil, "", noKeys()
	}
	if err := c.check(); err != nil {
		return nil, "", err
	}
	id, body, ok := parse(sealed)
	if !ok {
		return nil, "", openError(c)
	}
	gcm, ok := s.aeads[id]
	if !ok {
		return nil, id, fmt.Errorf("%w: key ID %s (%s.%s).\nTry: put the DATA_KEYS entry of key %s back, then start the process again", ErrUnknownKey, id, c.Table, c.Column, id)
	}
	raw, err := data.DecodeString(body)
	if err != nil || len(raw) < nonceSize+tagSize {
		return nil, id, openError(c)
	}
	plain, err := gcm.Open(nil, raw[:nonceSize], raw[nonceSize:], []byte(aad(c)))
	if err != nil {
		return nil, id, openError(c)
	}
	if plain == nil {
		plain = []byte{}
	}
	return plain, id, nil
}

// Reseal returns sealed again under the primary key. changed is false, and out is sealed,
// when the value already uses the primary key. Reseal opens each value first, so it
// fails for a damaged value of the primary key too.
func (k *Keyring) Reseal(c Context, sealed string) (out string, changed bool, err error) {
	plain, id, err := k.open(c, sealed)
	if err != nil {
		return "", false, err
	}
	if id == k.s.primary {
		return sealed, false, nil
	}
	out, err = k.Seal(c, plain)
	if err != nil {
		return "", false, err
	}
	return out, true, nil
}

// Primary returns the ID of the key that Seal uses. It returns the empty text for a nil keyring.
func (k *Keyring) Primary() string {
	if s := k.state(); s != nil {
		return s.primary
	}
	return ""
}

// IDs returns each key ID of the keyring. The primary ID is first. It returns nil for a nil keyring.
func (k *Keyring) IDs() []string {
	if s := k.state(); s != nil {
		return append([]string(nil), s.ids...)
	}
	return nil
}

// KeyID returns the key ID of a sealed value. It does not decrypt.
func KeyID(sealed string) (string, error) {
	id, _, ok := parse(sealed)
	if !ok {
		return "", fmt.Errorf("%w: it does not have the form sc1.<key id>.<data>.\nTry: pass a value that Seal returned", ErrOpen)
	}
	return id, nil
}

// String prints the key IDs and no key byte, for example crypt.Keyring(primary=k2, keys=2).
func (k *Keyring) String() string {
	s := k.state()
	if s == nil {
		return "crypt.Keyring(none)"
	}
	return fmt.Sprintf("crypt.Keyring(primary=%s, keys=%d, ids=%s)", s.primary, len(s.ids), strings.Join(s.ids, ","))
}

// Format prints the text of String for each verb. It has a value receiver, so a
// Keyring value and a pointer to it both use it. A nil pointer prints <nil>.
func (k Keyring) Format(f fmt.State, verb rune) { formatText(f, verb, k.String()) }

// GoString prints the same text as String.
func (k *Keyring) GoString() string { return k.String() }

// LogValue prints the same text as String.
func (k *Keyring) LogValue() slog.Value { return slog.StringValue(k.String()) }
