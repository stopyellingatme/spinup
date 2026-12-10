package crypt

import (
	"bytes"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"strconv"
	"strings"

	"github.com/stopyellingatme/spinup/kit/config"
)

const (
	maxEntries = 16
	keySize    = 32
	devID      = "dev"
	// devText gives the public dev key (ADR 0048 section 6.3). It is not a secret.
	devText  = "spinup dev data key, not a secret"
	parseTry = "\nTry: set DATA_KEYS to <id>:<key> entries with a comma between them. Make each key with openssl rand -base64 32"
)

// Env holds the variable of the package. Load it with config.Load.
type Env struct {
	Keys string `env:"DATA_KEYS"`
}

// String prints the key IDs and no key byte. A value of only white space is not valid.
func (e Env) String() string {
	if e.Keys == "" {
		return "crypt.Env(DATA_KEYS empty)"
	}
	ids, _, err := parseEntries(e.Keys)
	if err != nil {
		return "crypt.Env(DATA_KEYS not valid)"
	}
	return fmt.Sprintf("crypt.Env(DATA_KEYS ids=%s)", strings.Join(ids, ","))
}

// GoString prints the same text as String.
func (e Env) GoString() string { return e.String() }

// LogValue prints the same text as String.
func (e Env) LogValue() slog.Value { return slog.StringValue(e.String()) }

// Format prints the text of String for each verb, so no verb shows the field Keys.
func (e Env) Format(f fmt.State, verb rune) { formatText(f, verb, e.String()) }

// formatText writes text for the verb of a Format method. The verb q quotes the
// text. Each other verb writes it as it is, so no verb reaches a field.
func formatText(f fmt.State, verb rune, text string) {
	if verb == 'q' {
		text = strconv.Quote(text)
	}
	_, _ = io.WriteString(f, text)
}

// MarshalJSON writes the text of String, so a JSON log of a config struct holds no key.
func (e Env) MarshalJSON() ([]byte, error) { return json.Marshal(e.String()) }

func entryError(n int, why string) error {
	return fmt.Errorf("crypt: DATA_KEYS entry %d: %s.%s", n, why, parseTry)
}

// parseEntries applies the rules of ADR 0048 section 5.4. No error holds an entry or a part of it.
func parseEntries(value string) ([]string, [][]byte, error) {
	if strings.TrimSpace(value) == "" {
		return nil, nil, fmt.Errorf("crypt: DATA_KEYS has no entry.%s", parseTry)
	}
	entries := strings.Split(value, ",")
	if len(entries) > maxEntries {
		return nil, nil, fmt.Errorf("crypt: DATA_KEYS has %d entries, more than %d.%s", len(entries), maxEntries, parseTry)
	}
	ids := make([]string, 0, len(entries))
	keys := make([][]byte, 0, len(entries))
	for i, entry := range entries {
		n := i + 1
		id, text, ok := strings.Cut(strings.TrimSpace(entry), ":")
		switch {
		case !ok:
			return nil, nil, entryError(n, "the entry has no colon between the ID and the key")
		case !idPattern.MatchString(id):
			return nil, nil, entryError(n, "the ID must match "+idPattern.String())
		}
		for j, other := range ids {
			if other == id {
				return nil, nil, entryError(n, fmt.Sprintf("the ID is the ID of entry %d", j+1))
			}
		}
		// The decoder skips CR and LF, so a key with a line break would decode.
		if strings.ContainsAny(text, "\r\n") {
			return nil, nil, entryError(n, "the key holds a line break")
		}
		key, err := base64.StdEncoding.Strict().DecodeString(text)
		if err != nil {
			return nil, nil, entryError(n, "the key is not standard base64 with padding")
		}
		if len(key) != keySize {
			return nil, nil, entryError(n, fmt.Sprintf("the key has %d bytes, not %d", len(key), keySize))
		}
		if subtle.ConstantTimeCompare(key, bytes.Repeat(key[:1], keySize)) == 1 {
			return nil, nil, entryError(n, "the key has the same byte 32 times")
		}
		for j, other := range keys {
			if subtle.ConstantTimeCompare(other, key) == 1 {
				return nil, nil, entryError(n, fmt.Sprintf("the key is the key of entry %d", j+1))
			}
		}
		ids = append(ids, id)
		keys = append(keys, key)
	}
	return ids, keys, nil
}

// Parse reads a value in the format of DATA_KEYS. A test uses it.
func Parse(value string) (*Keyring, error) {
	ids, keys, err := parseEntries(value)
	if err != nil {
		return nil, err
	}
	return newKeyring(ids, keys)
}

func devKey() []byte {
	sum := sha256.Sum256([]byte(devText))
	return sum[:]
}

// Load returns the keyring of the app by the rules of ADR 0048 section 6. It returns ErrNoKeys when no rule gives a key.
// Only the empty text is empty. A value of only white space is set, and Load refuses it.
func Load(cfg config.Base, env Env) (*Keyring, error) {
	if env.Keys == "" {
		if cfg.Env == "dev" {
			return newKeyring([]string{devID}, [][]byte{devKey()})
		}
		return nil, fmt.Errorf("%w: DATA_KEYS is empty outside dev.\nTry: set DATA_KEYS with spinup secrets (openssl rand -base64 32 prints a key), then start the process again", ErrNoKeys)
	}
	ids, keys, err := parseEntries(env.Keys)
	if err != nil {
		return nil, err
	}
	if cfg.Env != "dev" {
		dev := devKey()
		for i := range ids {
			if ids[i] == devID {
				return nil, fmt.Errorf("crypt: DATA_KEYS entry %d: the ID dev works only in dev.\nTry: give the entry another ID", i+1)
			}
			if subtle.ConstantTimeCompare(keys[i], dev) == 1 {
				return nil, fmt.Errorf("crypt: DATA_KEYS entry %d: the key is the public dev key, and it works only in dev.\nTry: make a new key with openssl rand -base64 32", i+1)
			}
		}
	}
	return newKeyring(ids, keys)
}
