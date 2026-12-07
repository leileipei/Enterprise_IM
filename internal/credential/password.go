// Package credential provides password hashing primitives for locally managed
// accounts. It depends only on the Go standard library so it can be reused by
// the local-authentication increment without pulling in a database or any new
// module dependency. The encoded digest is self-describing (algorithm,
// iteration count, salt, digest) so parameters can be raised later without
// invalidating stored credentials.
package credential

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

const (
	// Algorithm is the prefix identifying the encoded digest format.
	Algorithm = "pbkdf2-sha256"

	defaultIterations = 600000
	saltBytes         = 16
	keyBytes          = 32

	// MaxPasswordBytes bounds the accepted password length to limit the work a
	// single hash can require. Minimum length policy belongs to the storage or
	// endpoint layer, not here.
	MaxPasswordBytes = 4096

	// maxVerifyIterations caps the iteration count parsed from a stored digest
	// so a corrupted or tampered value cannot force an unbounded hash.
	maxVerifyIterations = 10_000_000
)

var (
	// ErrEmptyPassword reports a zero-length password.
	ErrEmptyPassword = errors.New("password must not be empty")
	// ErrPasswordTooLong reports a password exceeding MaxPasswordBytes.
	ErrPasswordTooLong = errors.New("password is too long")
	// ErrMalformedHash reports a stored digest that cannot be parsed.
	ErrMalformedHash = errors.New("malformed credential hash")
)

// HashPassword derives a self-describing PBKDF2-HMAC-SHA256 digest for the
// password using a fresh random salt. It returns the encoded form on success.
func HashPassword(password string) (string, error) {
	if len(password) == 0 {
		return "", ErrEmptyPassword
	}
	if len(password) > MaxPasswordBytes {
		return "", ErrPasswordTooLong
	}
	salt := make([]byte, saltBytes)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("generate salt: %w", err)
	}
	key, err := pbkdf2.Key(sha256.New, password, salt, defaultIterations, keyBytes)
	if err != nil {
		return "", fmt.Errorf("derive key: %w", err)
	}
	return encode(defaultIterations, salt, key), nil
}

// VerifyPassword reports whether the password matches the encoded digest. It
// re-derives using the iteration count and salt carried in the digest so the
// stored parameters remain authoritative. A digest that cannot be parsed yields
// ErrMalformedHash; a well-formed digest with a non-matching password yields
// (false, nil). Comparison is constant time.
func VerifyPassword(password, encoded string) (bool, error) {
	algorithm, iterations, salt, want, err := decode(encoded)
	if err != nil {
		return false, err
	}
	if algorithm != Algorithm {
		return false, fmt.Errorf("%w: unknown algorithm %q", ErrMalformedHash, algorithm)
	}
	if len(password) > MaxPasswordBytes {
		return false, nil
	}
	got, err := pbkdf2.Key(sha256.New, password, salt, iterations, len(want))
	if err != nil {
		return false, fmt.Errorf("derive key: %w", err)
	}
	return subtle.ConstantTimeCompare(got, want) == 1, nil
}

func encode(iterations int, salt, key []byte) string {
	return strings.Join([]string{
		Algorithm,
		strconv.Itoa(iterations),
		base64.StdEncoding.EncodeToString(salt),
		base64.StdEncoding.EncodeToString(key),
	}, "$")
}

func decode(encoded string) (algorithm string, iterations int, salt, key []byte, err error) {
	parts := strings.Split(encoded, "$")
	if len(parts) != 4 {
		return "", 0, nil, nil, fmt.Errorf("%w: expected 4 segments", ErrMalformedHash)
	}
	algorithm = parts[0]
	iterations, err = strconv.Atoi(parts[1])
	if err != nil || iterations <= 0 || iterations > maxVerifyIterations {
		return "", 0, nil, nil, fmt.Errorf("%w: invalid iteration count", ErrMalformedHash)
	}
	salt, err = base64.StdEncoding.DecodeString(parts[2])
	if err != nil || len(salt) == 0 {
		return "", 0, nil, nil, fmt.Errorf("%w: invalid salt", ErrMalformedHash)
	}
	key, err = base64.StdEncoding.DecodeString(parts[3])
	if err != nil || len(key) == 0 {
		return "", 0, nil, nil, fmt.Errorf("%w: invalid digest", ErrMalformedHash)
	}
	return algorithm, iterations, salt, key, nil
}