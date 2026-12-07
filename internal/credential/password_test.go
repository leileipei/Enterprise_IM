package credential_test

import (
	"encoding/base64"
	"errors"
	"strings"
	"testing"

	"github.com/leileipei/Enterprise_IM/internal/credential"
)

func TestHashPasswordRoundTrip(t *testing.T) {
	const password = "correct horse battery staple"
	encoded, err := credential.HashPassword(password)
	if err != nil {
		t.Fatalf("hash: %v", err)
	}
	ok, err := credential.VerifyPassword(password, encoded)
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	if !ok {
		t.Fatal("expected password to verify against its own hash")
	}
}

func TestHashPasswordIsSalted(t *testing.T) {
	const password = "same input twice"
	a, err := credential.HashPassword(password)
	if err != nil {
		t.Fatalf("hash a: %v", err)
	}
	b, err := credential.HashPassword(password)
	if err != nil {
		t.Fatalf("hash b: %v", err)
	}
	if a == b {
		t.Fatal("expected distinct salts to yield distinct digests")
	}
	for _, encoded := range []string{a, b} {
		if ok, err := credential.VerifyPassword(password, encoded); err != nil || !ok {
			t.Fatalf("expected both digests to verify: ok=%v err=%v", ok, err)
		}
	}
}

func TestVerifyPasswordWrongPassword(t *testing.T) {
	encoded, err := credential.HashPassword("right password")
	if err != nil {
		t.Fatalf("hash: %v", err)
	}
	ok, err := credential.VerifyPassword("wrong password", encoded)
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	if ok {
		t.Fatal("expected wrong password to fail verification")
	}
}

func TestVerifyPasswordTamperedDigest(t *testing.T) {
	encoded, err := credential.HashPassword("some password")
	if err != nil {
		t.Fatalf("hash: %v", err)
	}
	parts := strings.Split(encoded, "$")
	if len(parts) != 4 {
		t.Fatalf("unexpected encoded format: %q", encoded)
	}
	digest, err := base64.StdEncoding.DecodeString(parts[3])
	if err != nil {
		t.Fatalf("decode digest: %v", err)
	}
	digest[0] ^= 0xFF
	parts[3] = base64.StdEncoding.EncodeToString(digest)
	tampered := strings.Join(parts, "$")
	ok, err := credential.VerifyPassword("some password", tampered)
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	if ok {
		t.Fatal("expected tampered digest to fail verification")
	}
}

func TestVerifyPasswordEncodedFormat(t *testing.T) {
	encoded, err := credential.HashPassword("format check")
	if err != nil {
		t.Fatalf("hash: %v", err)
	}
	parts := strings.Split(encoded, "$")
	if len(parts) != 4 || parts[0] != credential.Algorithm {
		t.Fatalf("unexpected format: %q", encoded)
	}
	if parts[1] == "" || parts[2] == "" || parts[3] == "" {
		t.Fatalf("empty segment in %q", encoded)
	}
}

func TestHashPasswordRejectsEmpty(t *testing.T) {
	if _, err := credential.HashPassword(""); !errors.Is(err, credential.ErrEmptyPassword) {
		t.Fatalf("expected ErrEmptyPassword, got %v", err)
	}
}

func TestHashPasswordRejectsTooLong(t *testing.T) {
	long := strings.Repeat("a", credential.MaxPasswordBytes+1)
	if _, err := credential.HashPassword(long); !errors.Is(err, credential.ErrPasswordTooLong) {
		t.Fatalf("expected ErrPasswordTooLong, got %v", err)
	}
}

func TestHashPasswordAcceptsMaxLength(t *testing.T) {
	atLimit := strings.Repeat("a", credential.MaxPasswordBytes)
	encoded, err := credential.HashPassword(atLimit)
	if err != nil {
		t.Fatalf("hash at limit: %v", err)
	}
	if ok, err := credential.VerifyPassword(atLimit, encoded); err != nil || !ok {
		t.Fatalf("expected max-length password to verify: ok=%v err=%v", ok, err)
	}
}

func TestVerifyPasswordRejectsMalformed(t *testing.T) {
	cases := map[string]string{
		"empty":         "",
		"too few parts": "pbkdf2-sha256$600000$c2FsdA",
		"unknown algo":  "bcrypt$600000$c2FsdA$aGFzaA",
		"bad iter":      "pbkdf2-sha256$notanumber$c2FsdA$aGFzaA",
		"zero iter":     "pbkdf2-sha256$0$c2FsdA$aGFzaA",
		"negative iter": "pbkdf2-sha256$-5$c2FsdA$aGFzaA",
		"huge iter":     "pbkdf2-sha256$99999999999$c2FsdA$aGFzaA",
		"bad salt b64":  "pbkdf2-sha256$600000$!!!!$aGFzaA",
		"empty salt":    "pbkdf2-sha256$600000$$aGFzaA",
		"bad digest":    "pbkdf2-sha256$600000$c2FsdA$!!!!",
		"empty digest":  "pbkdf2-sha256$600000$c2FsdA$$",
	}
	for name, encoded := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := credential.VerifyPassword("whatever", encoded); !errors.Is(err, credential.ErrMalformedHash) {
				t.Fatalf("expected ErrMalformedHash, got %v", err)
			}
		})
	}
}

func TestVerifyPasswordOversizePasswordFailsClosed(t *testing.T) {
	encoded, err := credential.HashPassword("a")
	if err != nil {
		t.Fatalf("hash: %v", err)
	}
	long := strings.Repeat("a", credential.MaxPasswordBytes+1)
	ok, err := credential.VerifyPassword(long, encoded)
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	if ok {
		t.Fatal("expected oversize password to fail without hashing")
	}
}