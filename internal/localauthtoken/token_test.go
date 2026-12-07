package localauthtoken_test

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/leileipei/Enterprise_IM/internal/localauth"
	"github.com/leileipei/Enterprise_IM/internal/localauthtoken"
)

const (
	testIssuer   = "enterprise-im-local"
	testAudience = "enterprise-im-api"
	testTenant   = "00000000-0000-4000-8000-000000000401"
	testUser     = "00000000-0000-4000-8000-000000000411"
	testKid      = "local-key-1"
)

func testConfig(now time.Time) localauthtoken.Config {
	return localauthtoken.Config{Issuer: testIssuer, Audience: testAudience, TTL: time.Hour, Now: func() time.Time { return now }}
}

// baseTime anchors issuance slightly behind the real wall clock so an issued
// token's iat is in the past and its exp in the future when the stateless
// verifier (which checks exp/iat against real time) accepts it. It is truncated
// to a second to match the JWT time-claim precision the Signer applies.
func baseTime() time.Time { return time.Now().UTC().Add(-time.Minute).Truncate(time.Second) }

func mustKey(t *testing.T) *rsa.PrivateKey {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func mustSigner(t *testing.T, key *rsa.PrivateKey, now time.Time) *localauthtoken.Signer {
	t.Helper()
	signer, err := localauthtoken.NewSigner(testConfig(now), key, testKid)
	if err != nil {
		t.Fatal(err)
	}
	return signer
}

func mustAuthenticator(t *testing.T, keys map[string]*rsa.PublicKey, now time.Time) *localauthtoken.Authenticator {
	t.Helper()
	auth, err := localauthtoken.NewAuthenticator(testConfig(now), keys)
	if err != nil {
		t.Fatal(err)
	}
	return auth
}

func ring(key *rsa.PublicKey) map[string]*rsa.PublicKey {
	return map[string]*rsa.PublicKey{testKid: key}
}

// signRaw builds and signs a raw RS256 token for negative-path tests.
func signRaw(t *testing.T, key *rsa.PrivateKey, kid string, claims jwt.MapClaims) string {
	t.Helper()
	token := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
	if kid != "" {
		token.Header["kid"] = kid
	}
	token.Header["typ"] = "JWT"
	signed, err := token.SignedString(key)
	if err != nil {
		t.Fatal(err)
	}
	return signed
}

func validClaims(now time.Time) jwt.MapClaims {
	return jwt.MapClaims{
		"iss":       testIssuer,
		"sub":       testUser,
		"aud":       testAudience,
		"exp":       jwt.NewNumericDate(now.Add(time.Hour)),
		"iat":       jwt.NewNumericDate(now),
		"jti":       "jti-1",
		"tenant_id": testTenant,
	}
}

func testIdentity() localauth.AuthenticatedIdentity {
	return localauth.AuthenticatedIdentity{TenantID: testTenant, UserID: testUser, GlobalEmployeeNo: "LT001", DisplayName: "本地戊"}
}

func TestIssueThenAuthenticateRoundTrip(t *testing.T) {
	now := baseTime()
	key := mustKey(t)
	signer := mustSigner(t, key, now)
	auth := mustAuthenticator(t, ring(&key.PublicKey), now)

	raw, expiresAt, err := signer.Issue(context.Background(), testIdentity())
	if err != nil {
		t.Fatalf("issue: %v", err)
	}
	if !expiresAt.Equal(now.Add(time.Hour)) {
		t.Fatalf("unexpected expiry: %v", expiresAt)
	}
	id, err := auth.Authenticate(context.Background(), raw)
	if err != nil {
		t.Fatalf("authenticate: %v", err)
	}
	if id.TenantID != testTenant || id.UserID != testUser || id.Issuer != testIssuer || id.Subject != testUser {
		t.Fatalf("unexpected identity: %+v", id)
	}
	if !id.ExpiresAt.Equal(expiresAt) {
		t.Fatalf("expiry mismatch: token=%v verified=%v", expiresAt, id.ExpiresAt)
	}
}

func TestIssueRejectsEmptyIdentity(t *testing.T) {
	now := baseTime()
	signer := mustSigner(t, mustKey(t), now)
	if _, _, err := signer.Issue(context.Background(), localauth.AuthenticatedIdentity{UserID: testUser}); !errors.Is(err, localauthtoken.ErrInvalidToken) {
		t.Fatalf("expected ErrInvalidToken for empty tenant, got %v", err)
	}
	if _, _, err := signer.Issue(context.Background(), localauth.AuthenticatedIdentity{TenantID: testTenant}); !errors.Is(err, localauthtoken.ErrInvalidToken) {
		t.Fatalf("expected ErrInvalidToken for empty user, got %v", err)
	}
}

func TestAuthenticateRejectsTamperedSignature(t *testing.T) {
	now := baseTime()
	key := mustKey(t)
	signer := mustSigner(t, key, now)
	auth := mustAuthenticator(t, ring(&key.PublicKey), now)
	raw, _, err := signer.Issue(context.Background(), testIdentity())
	if err != nil {
		t.Fatal(err)
	}
	parts := []byte(raw)
	// Flip one byte in the signature segment (after the second dot).
	idx := len(parts) - 1
	for i := len(parts) - 1; i >= 0; i-- {
		if parts[i] == '.' {
			idx = i + 1
			break
		}
	}
	if parts[idx] == 'A' {
		parts[idx] = 'B'
	} else {
		parts[idx] = 'A'
	}
	if _, err := auth.Authenticate(context.Background(), string(parts)); !errors.Is(err, localauthtoken.ErrInvalidToken) {
		t.Fatalf("expected ErrInvalidToken for tampered token, got %v", err)
	}
}

func TestAuthenticateRejectsExpiredToken(t *testing.T) {
	now := baseTime()
	key := mustKey(t)
	auth := mustAuthenticator(t, ring(&key.PublicKey), now)
	claims := validClaims(now)
	claims["exp"] = jwt.NewNumericDate(now.Add(-time.Hour))
	claims["iat"] = jwt.NewNumericDate(now.Add(-2 * time.Hour))
	if _, err := auth.Authenticate(context.Background(), signRaw(t, key, testKid, claims)); !errors.Is(err, localauthtoken.ErrInvalidToken) {
		t.Fatalf("expected ErrInvalidToken for expired token, got %v", err)
	}
}

func TestAuthenticateRejectsWrongIssuer(t *testing.T) {
	now := baseTime()
	key := mustKey(t)
	auth := mustAuthenticator(t, ring(&key.PublicKey), now)
	claims := validClaims(now)
	claims["iss"] = "https://other.example.test"
	if _, err := auth.Authenticate(context.Background(), signRaw(t, key, testKid, claims)); !errors.Is(err, localauthtoken.ErrInvalidToken) {
		t.Fatalf("expected ErrInvalidToken for wrong issuer, got %v", err)
	}
}

func TestAuthenticateRejectsWrongAudience(t *testing.T) {
	now := baseTime()
	key := mustKey(t)
	auth := mustAuthenticator(t, ring(&key.PublicKey), now)
	claims := validClaims(now)
	claims["aud"] = "some-other-api"
	if _, err := auth.Authenticate(context.Background(), signRaw(t, key, testKid, claims)); !errors.Is(err, localauthtoken.ErrInvalidToken) {
		t.Fatalf("expected ErrInvalidToken for wrong audience, got %v", err)
	}
}

func TestAuthenticateRejectsWrongSigningKey(t *testing.T) {
	now := baseTime()
	key := mustKey(t)
	attacker := mustKey(t)
	auth := mustAuthenticator(t, ring(&key.PublicKey), now)
	// Signed with a key outside the ring but claiming the ring's kid.
	if _, err := auth.Authenticate(context.Background(), signRaw(t, attacker, testKid, validClaims(now))); !errors.Is(err, localauthtoken.ErrInvalidToken) {
		t.Fatalf("expected ErrInvalidToken for wrong key, got %v", err)
	}
}

func TestAuthenticateRejectsUnknownKid(t *testing.T) {
	now := baseTime()
	key := mustKey(t)
	auth := mustAuthenticator(t, ring(&key.PublicKey), now)
	if _, err := auth.Authenticate(context.Background(), signRaw(t, key, "unknown-kid", validClaims(now))); !errors.Is(err, localauthtoken.ErrInvalidToken) {
		t.Fatalf("expected ErrInvalidToken for unknown kid, got %v", err)
	}
}

func TestAuthenticateRejectsMissingKid(t *testing.T) {
	now := baseTime()
	key := mustKey(t)
	auth := mustAuthenticator(t, ring(&key.PublicKey), now)
	if _, err := auth.Authenticate(context.Background(), signRaw(t, key, "", validClaims(now))); !errors.Is(err, localauthtoken.ErrInvalidToken) {
		t.Fatalf("expected ErrInvalidToken for missing kid, got %v", err)
	}
}

func TestAuthenticateRejectsHS256AlgorithmConfusion(t *testing.T) {
	now := baseTime()
	key := mustKey(t)
	auth := mustAuthenticator(t, ring(&key.PublicKey), now)
	// Classic alg-confusion: sign an HS256 token using the RSA public key as the
	// HMAC secret, with a kid present in the ring. RS256-only + RSA-method check
	// must reject it.
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, validClaims(now))
	token.Header["kid"] = testKid
	signed, err := token.SignedString([]byte(key.PublicKey.N.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := auth.Authenticate(context.Background(), signed); !errors.Is(err, localauthtoken.ErrInvalidToken) {
		t.Fatalf("expected ErrInvalidToken for HS256 confusion, got %v", err)
	}
}

func TestAuthenticateRejectsEmptySubject(t *testing.T) {
	now := baseTime()
	key := mustKey(t)
	auth := mustAuthenticator(t, ring(&key.PublicKey), now)
	claims := validClaims(now)
	claims["sub"] = ""
	if _, err := auth.Authenticate(context.Background(), signRaw(t, key, testKid, claims)); !errors.Is(err, localauthtoken.ErrInvalidToken) {
		t.Fatalf("expected ErrInvalidToken for empty subject, got %v", err)
	}
}

func TestAuthenticateRejectsMalformedTokens(t *testing.T) {
	now := baseTime()
	key := mustKey(t)
	auth := mustAuthenticator(t, ring(&key.PublicKey), now)
	for _, raw := range []string{"", "garbage", "a.b.c", "eyJhbGciOiJSU0lzIn0..sig"} {
		if _, err := auth.Authenticate(context.Background(), raw); !errors.Is(err, localauthtoken.ErrInvalidToken) {
			t.Fatalf("expected ErrInvalidToken for %q, got %v", raw, err)
		}
	}
}

func TestKeyRotationAcceptsCurrentAndRejectsRetired(t *testing.T) {
	now := baseTime()
	oldKey := mustKey(t)
	newKey := mustKey(t)
	// Verifier trusts both kids during rotation.
	both := map[string]*rsa.PublicKey{"old-kid": &oldKey.PublicKey, "new-kid": &newKey.PublicKey}
	auth := mustAuthenticator(t, both, now)

	oldSigner, err := localauthtoken.NewSigner(testConfig(now), oldKey, "old-kid")
	if err != nil {
		t.Fatal(err)
	}
	newSigner, err := localauthtoken.NewSigner(testConfig(now), newKey, "new-kid")
	if err != nil {
		t.Fatal(err)
	}
	oldRaw, _, err := oldSigner.Issue(context.Background(), testIdentity())
	if err != nil {
		t.Fatal(err)
	}
	newRaw, _, err := newSigner.Issue(context.Background(), testIdentity())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := auth.Authenticate(context.Background(), oldRaw); err != nil {
		t.Fatalf("old key must verify during rotation: %v", err)
	}
	if _, err := auth.Authenticate(context.Background(), newRaw); err != nil {
		t.Fatalf("new key must verify during rotation: %v", err)
	}
	// After the old key is retired, tokens signed with it are rejected.
	retired := map[string]*rsa.PublicKey{"new-kid": &newKey.PublicKey}
	authRetired := mustAuthenticator(t, retired, now)
	if _, err := authRetired.Authenticate(context.Background(), oldRaw); !errors.Is(err, localauthtoken.ErrInvalidToken) {
		t.Fatalf("expected ErrInvalidToken after key retirement, got %v", err)
	}
	if _, err := authRetired.Authenticate(context.Background(), newRaw); err != nil {
		t.Fatalf("current key must still verify after retirement: %v", err)
	}
}

func TestSignerConfigValidation(t *testing.T) {
	key := mustKey(t)
	cases := []struct {
		name   string
		config localauthtoken.Config
		kid    string
		key    *rsa.PrivateKey
	}{
		{"empty issuer", localauthtoken.Config{Audience: testAudience, TTL: time.Hour}, testKid, key},
		{"untrimmed issuer", localauthtoken.Config{Issuer: " x ", Audience: testAudience, TTL: time.Hour}, testKid, key},
		{"empty audience", localauthtoken.Config{Issuer: testIssuer, TTL: time.Hour}, testKid, key},
		{"non-positive ttl", localauthtoken.Config{Issuer: testIssuer, Audience: testAudience}, testKid, key},
		{"nil key", testConfig(time.Time{}), testKid, nil},
		{"empty kid", testConfig(time.Time{}), "", key},
		{"untrimmed kid", testConfig(time.Time{}), " x ", key},
	}
	for _, c := range cases {
		if _, err := localauthtoken.NewSigner(c.config, c.key, c.kid); err == nil {
			t.Fatalf("%s: expected error", c.name)
		}
	}
}

func TestAuthenticatorRejectsEmptyKeyRing(t *testing.T) {
	now := baseTime()
	if _, err := localauthtoken.NewAuthenticator(testConfig(now), nil); err == nil {
		t.Fatal("expected error for nil key ring")
	}
	if _, err := localauthtoken.NewAuthenticator(testConfig(now), map[string]*rsa.PublicKey{}); err == nil {
		t.Fatal("expected error for empty key ring")
	}
	if _, err := localauthtoken.NewAuthenticator(testConfig(now), map[string]*rsa.PublicKey{testKid: nil}); err == nil {
		t.Fatal("expected error for nil key in ring")
	}
}
