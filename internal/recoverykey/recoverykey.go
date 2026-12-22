// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

// Package recoverykey makes and reads the recovery key, the only secret that
// opens a backup repository.
//
// A key is 8 groups of 4 Crockford base32 characters joined by dashes:
//
//	H7KM-2QXV-9RTW-ZP4N-S8JY-G3VK-M6WT-JJTJ
//
// The first 28 characters are 140 random bits. The last group is a check: the
// leading 20 bits of SHA-256 over "kauri-recovery-key-v1:" followed by those
// 28 characters, upper case and without dashes.
//
// That exact text, dashes included, is the repository's Kopia password, so a
// printed key works in the stock kopia tool without Kauri. Kopia does not
// forgive typing differences the way Parse does: there, the key must be typed
// exactly as printed.
//
// The format is permanent. Changing any of it breaks keys already printed.
package recoverykey

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"unicode"
)

// Groups is how many groups a key has.
const Groups = 8

const (
	alphabet  = "0123456789ABCDEFGHJKMNPQRSTVWXYZ" // Crockford base32
	groupLen  = 4
	numGroups = Groups
	dataLen   = groupLen * (numGroups - 1)
	keyLen    = groupLen * numGroups

	// checkDomain is part of the permanent key format.
	checkDomain = "kauri-recovery-key-v1:"

	redacted = "[recovery key redacted]"
)

// Errors from Parse, to be matched with errors.Is. No error includes the key;
// ErrCharacter names only the one character that cannot be part of a key.
var (
	ErrLength    = errors.New("recovery key has the wrong length")
	ErrCharacter = errors.New("recovery key has an invalid character")
	ErrCheck     = errors.New("recovery key failed its check, likely a typo")
)

// Key is a valid recovery key from Generate or Parse. Formatting, logging or
// JSON-encoding a Key never shows it; only Reveal and Group do.
//
// The zero Key holds no key: Reveal panics, Group returns "" and MatchesGroup
// returns false.
//
// Keys cannot be compared with ==, and reflect.DeepEqual reports them as
// different. JSON encoding drops the key, so it does not round-trip.
type Key struct {
	// chars returns the 32 characters without dashes. It is a closure, not a
	// string, because fmt prints the raw contents of a Key it finds in an
	// unexported field; for a func, that is only an address.
	chars func() string
}

func newKey(chars string) Key {
	return Key{func() string { return chars }}
}

// Generate returns a new random key.
func Generate() (Key, error) {
	b := make([]byte, dataLen)
	if _, err := rand.Read(b); err != nil {
		return Key{}, fmt.Errorf("generate recovery key: %w", err)
	}
	for i := range b {
		b[i] = alphabet[b[i]&31] // 5 random bits each; 256 is a multiple of 32, so no bias
	}
	data := string(b)
	return newKey(data + check(data)), nil
}

// Parse reads a typed key. It ignores case, spaces and dashes, and reads O as
// 0 and I or L as 1. Errors match ErrCharacter, ErrLength or ErrCheck, tried
// in that order.
func Parse(typed string) (Key, error) {
	chars, err := normalize(typed)
	if err != nil {
		return Key{}, err
	}
	if len(chars) != keyLen {
		return Key{}, fmt.Errorf("%w: got %d characters, want %d", ErrLength, len(chars), keyLen)
	}
	if chars[dataLen:] != check(chars[:dataLen]) {
		return Key{}, ErrCheck
	}
	return newKey(chars), nil
}

// normalize returns typed as canonical characters without spaces or dashes.
func normalize(typed string) (string, error) {
	var b strings.Builder
	for _, r := range typed {
		// Pd is every kind of dash: word processors turn "-" into others.
		if unicode.IsSpace(r) || unicode.Is(unicode.Pd, r) {
			continue
		}
		if 'a' <= r && r <= 'z' {
			r -= 'a' - 'A'
		}
		switch r {
		case 'O':
			r = '0'
		case 'I', 'L':
			r = '1'
		}
		if !strings.ContainsRune(alphabet, r) {
			return "", fmt.Errorf("%w: %q", ErrCharacter, r)
		}
		b.WriteRune(r)
	}
	return b.String(), nil
}

// check returns the last group for the 28 data characters: 20 bits, most
// significant first.
func check(data string) string {
	sum := sha256.Sum256([]byte(checkDomain + data))
	n := binary.BigEndian.Uint32(sum[:]) >> 12
	return string([]byte{
		alphabet[n>>15], alphabet[n>>10&31], alphabet[n>>5&31], alphabet[n&31],
	})
}

// Reveal returns the key as printed, which is exactly the Kopia password. It
// panics on a zero Key, so that a missing key can never become an empty
// password.
func (k Key) Reveal() string {
	if k.chars == nil {
		panic("recoverykey: Reveal called on a zero Key")
	}
	groups := make([]string, numGroups)
	for i := range groups {
		groups[i] = k.Group(i + 1)
	}
	return strings.Join(groups, "-")
}

// Group returns group i, counting from 1, or "" if there is no such group.
// It is part of the secret.
func (k Key) Group(i int) string {
	if k.chars == nil || i < 1 || i > numGroups {
		return ""
	}
	return k.chars()[(i-1)*groupLen : i*groupLen]
}

// MatchesGroup reports whether typed is group i, counting from 1. It is as
// forgiving as Parse and compares in constant time.
func (k Key) MatchesGroup(i int, typed string) bool {
	want := k.Group(i)
	got, err := normalize(typed)
	if want == "" || err != nil {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
}

// String returns a fixed placeholder, never the key.
func (k Key) String() string { return redacted }

// GoString is String for %#v.
func (k Key) GoString() string { return redacted }

// LogValue is String for slog, whose JSON output does not use String.
func (k Key) LogValue() slog.Value { return slog.StringValue(redacted) }
