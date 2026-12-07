package localauthconfig

import (
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/leileipei/Enterprise_IM/internal/localauthtoken"
)

// minKeyBits is the smallest RSA modulus accepted for the local signing key.
const minKeyBits = 2048

// LoadPrivateKey reads a PEM-encoded RSA private key from an absolute path,
// accepting both PKCS#8 ("PRIVATE KEY") and PKCS#1 ("RSA PRIVATE KEY")
// encodings. It rejects a key smaller than 2048 bits. The returned error never
// contains key material; a caller turns it into a startup failure.
func LoadPrivateKey(path string) (*rsa.PrivateKey, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, errors.New("local signing key is unreadable")
	}
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, errors.New("local signing key is not valid PEM")
	}
	var key *rsa.PrivateKey
	switch block.Type {
	case "PRIVATE KEY":
		parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
		if err != nil {
			return nil, errors.New("local signing key is not a valid PKCS#8 key")
		}
		rsaKey, ok := parsed.(*rsa.PrivateKey)
		if !ok {
			return nil, errors.New("local signing key is not an RSA key")
		}
		key = rsaKey
	case "RSA PRIVATE KEY":
		parsed, err := x509.ParsePKCS1PrivateKey(block.Bytes)
		if err != nil {
			return nil, errors.New("local signing key is not a valid PKCS#1 key")
		}
		key = parsed
	default:
		return nil, fmt.Errorf("local signing key has unsupported PEM type %q", block.Type)
	}
	if key.PublicKey.N.BitLen() < minKeyBits {
		return nil, errors.New("local signing key must be at least 2048 bits")
	}
	return key, nil
}

// Signer builds the RS256 token signer from the configured key and token
// parameters. now is injectable for deterministic tests and may be nil (the
// signer then uses wall-clock time).
func (c Config) Signer(now func() time.Time) (*localauthtoken.Signer, error) {
	if err := c.Validate(); err != nil {
		return nil, err
	}
	key, err := LoadPrivateKey(c.PrivateKeyPath)
	if err != nil {
		return nil, err
	}
	return localauthtoken.NewSigner(localauthtoken.Config{
		Issuer:   c.Issuer,
		Audience: c.Audience,
		TTL:      c.TTL,
		Now:      now,
	}, key, c.KeyID)
}

// Authenticator builds the local token verifier. It derives the verification
// public key from the configured signing key, so a node that can sign can also
// verify; distributing a public-only key ring or rotating keys is a later
// hardening. now is injectable for deterministic tests and may be nil.
func (c Config) Authenticator(now func() time.Time) (*localauthtoken.Authenticator, error) {
	if err := c.Validate(); err != nil {
		return nil, err
	}
	key, err := LoadPrivateKey(c.PrivateKeyPath)
	if err != nil {
		return nil, err
	}
	return localauthtoken.NewAuthenticator(localauthtoken.Config{
		Issuer:   c.Issuer,
		Audience: c.Audience,
		TTL:      c.TTL,
		Now:      now,
	}, map[string]*rsa.PublicKey{c.KeyID: &key.PublicKey})
}
