// Package secret encrypts the credentials the server keeps in its database
// (wallet keys, bot tokens, BYOK keys) with AES-256-GCM.
//
// A sealed value reads "enc:v1:<key id>:<base64url(nonce|ciphertext|tag)>".
// The keyring comes from ENCRYPTION_KEYS: comma-separated "<id>:<base64
// key>" entries of 32-byte keys. The first entry seals new values; every
// entry opens old ones, so a key rotates by prepending a new entry and
// dropping the old one once nothing is sealed under it (see [Stale]).
//
// One keyring serves the process ([Use]), so column types can seal and
// open in their database Value and Scan. Without one, values are stored as
// they are: a deployment adopts encryption by configuring keys, after which
// plaintext rows still read and are sealed by a background sweep.
package secret

import (
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync/atomic"
)

const prefix = "enc:v1:"

// ErrNoKey is returned when opening a sealed value without a keyring.
var ErrNoKey = errors.New("secret: value is encrypted but ENCRYPTION_KEYS is not set")

var keyID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,32}$`)

// Keyring holds the encryption keys by id.
type Keyring struct {
	primary string
	keys    map[string]cipher.AEAD
}

// ParseKeyring parses an ENCRYPTION_KEYS value. An empty spec yields nil.
func ParseKeyring(spec string) (*Keyring, error) {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return nil, nil
	}
	k := &Keyring{keys: map[string]cipher.AEAD{}}
	for entry := range strings.SplitSeq(spec, ",") {
		id, b64, ok := strings.Cut(strings.TrimSpace(entry), ":")
		if !ok || !keyID.MatchString(id) {
			return nil, fmt.Errorf("ENCRYPTION_KEYS: entries are <id>:<base64 key> with ids of letters, digits, _ or -")
		}
		if _, dup := k.keys[id]; dup {
			return nil, fmt.Errorf("ENCRYPTION_KEYS: key id %q is listed twice", id)
		}
		raw, err := base64.StdEncoding.DecodeString(b64)
		if err != nil || len(raw) != 32 {
			return nil, fmt.Errorf("ENCRYPTION_KEYS: key %q must be 32 bytes in standard base64 (openssl rand -base64 32)", id)
		}
		block, err := aes.NewCipher(raw)
		if err != nil {
			return nil, err
		}
		aead, err := cipher.NewGCMWithRandomNonce(block)
		if err != nil {
			return nil, err
		}
		k.keys[id] = aead
		if k.primary == "" {
			k.primary = id
		}
	}
	return k, nil
}

func (k *Keyring) seal(plain string) string {
	ct := k.keys[k.primary].Seal(nil, nil, []byte(plain), nil)
	return prefix + k.primary + ":" + base64.RawURLEncoding.EncodeToString(ct)
}

func (k *Keyring) open(s string) (string, error) {
	id, b64, ok := strings.Cut(strings.TrimPrefix(s, prefix), ":")
	if !ok {
		return "", errors.New("secret: malformed sealed value")
	}
	aead := k.keys[id]
	if aead == nil {
		return "", fmt.Errorf("secret: value is sealed under key %q, which ENCRYPTION_KEYS does not list", id)
	}
	ct, err := base64.RawURLEncoding.DecodeString(b64)
	if err != nil {
		return "", errors.New("secret: malformed sealed value")
	}
	plain, err := aead.Open(nil, nil, ct, nil)
	if err != nil {
		return "", fmt.Errorf("secret: value sealed under key %q does not decrypt (wrong key or tampered)", id)
	}
	return string(plain), nil
}

var active atomic.Pointer[Keyring]

// Use makes k the process keyring; nil turns encryption off.
func Use(k *Keyring) { active.Store(k) }

// Enabled reports whether a keyring is in use.
func Enabled() bool { return active.Load() != nil }

// IsSealed reports whether s is a sealed value.
func IsSealed(s string) bool { return strings.HasPrefix(s, prefix) }

// Seal encrypts plain under the primary key. The empty string and every
// value without a keyring are returned unchanged. A value is sealed anew
// even when it looks sealed: input is never trusted to be ciphertext, so a
// copied sealed value cannot smuggle another row's secret in.
func Seal(plain string) string {
	k := active.Load()
	if k == nil || plain == "" {
		return plain
	}
	return k.seal(plain)
}

// Open decrypts a sealed value; any other value is plaintext from before
// encryption and is returned unchanged.
func Open(s string) (string, error) {
	if !IsSealed(s) {
		return s, nil
	}
	k := active.Load()
	if k == nil {
		return "", ErrNoKey
	}
	return k.open(s)
}

// Stale reports whether a stored value needs sealing under the primary
// key: plaintext, or sealed under an older key. Without a keyring nothing
// is stale.
func Stale(s string) bool {
	k := active.Load()
	if k == nil || s == "" {
		return false
	}
	return !strings.HasPrefix(s, CurrentPrefix())
}

// Reseal returns s sealed under the primary key, opening it first when it
// is sealed under another one.
func Reseal(s string) (string, error) {
	plain, err := Open(s)
	if err != nil {
		return "", err
	}
	return Seal(plain), nil
}

// CurrentPrefix starts every value sealed under the primary key: a stale
// value does not start with it. Empty without a keyring.
func CurrentPrefix() string {
	k := active.Load()
	if k == nil {
		return ""
	}
	return prefix + k.primary + ":"
}

// Sealed is a value read sealed, e.g. a credential projected out of a
// jsonb column by SQL. It has to be opened before use.
type Sealed string

// Open decrypts s (see the package Open).
func (s Sealed) Open() (string, error) { return Open(string(s)) }
