// Package crypt seals small secrets for one place in the database (ADR 0048).
//
// A sealed value is text of the form sc1.<key id>.<data>. The data is AES-256-GCM
// output with a random value of 12 bytes. The associated data binds the value to
// its table, column, tenant, and row, so a value that moves to another place does
// not open. The keys come from DATA_KEYS. The first entry seals, and each entry opens.
//
// The package writes no log line. No error and no format of a Keyring or an Env
// holds a plaintext, a key, a sealed value, or the Row of a Context.
package crypt
