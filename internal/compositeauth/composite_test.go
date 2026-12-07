package compositeauth_test

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/leileipei/Enterprise_IM/internal/compositeauth"
	"github.com/leileipei/Enterprise_IM/internal/httpserver"
	"github.com/leileipei/Enterprise_IM/internal/localauth"
	"github.com/leileipei/Enterprise_IM/internal/localauthtoken"
)

const (
	oidcIssuer  = "https://sso.example.test/group"
	localIssuer = "https://im.example.test/local"
	audience    = "enterprise-im-api"
	tenantID    = "00000000-0000-4000-8000-000000000701"
	userID      = "00000000-0000-4000-8000-000000000711"
	signingKid  = "composite-test-key"
)

// fakeVerifier is a stand-in provider authenticator that accepts exactly one
// pre-minted token string, so routing can be tested without a second real IdP.
type fakeVerifier struct {
	issuer string
	token  string
	calls  int
}

func (f *fakeVerifier) Authenticate(_ context.Context, raw string) (httpserver.VerifiedIdentity, error) {
	f.calls++
	if raw != f.token {
		return httpserver.VerifiedIdentity{}, errors.New("invalid token")
	}
	return httpserver.VerifiedIdentity{
		TenantID: tenantID,
		UserID:   userID,
		Issuer:   f.issuer,
		Subject:  userID,
	}, nil
}

// localKeyPair mints a token and returns it together with a local authenticator
// that shares the same key, so routing tests verify against the right ring.
func localKeyPair(t *testing.T) (string, httpserver.Authenticator) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := localauthtoken.NewSigner(localauthtoken.Config{
		Issuer:   localIssuer,
		Audience: audience,
		TTL:      time.Hour,
	}, key, signingKid)
	if err != nil {
		t.Fatal(err)
	}
	token, _, err := signer.Issue(context.Background(), localauth.AuthenticatedIdentity{
		TenantID: tenantID, UserID: userID, GlobalEmployeeNo: "AA001", DisplayName: "测试",
	})
	if err != nil {
		t.Fatal(err)
	}
	auth, err := localauthtoken.NewAuthenticator(localauthtoken.Config{
		Issuer:   localIssuer,
		Audience: audience,
		TTL:      time.Hour,
	}, map[string]*rsa.PublicKey{signingKid: &key.PublicKey})
	if err != nil {
		t.Fatal(err)
	}
	return token, auth
}

func newComposite(t *testing.T, members ...compositeauth.Member) *compositeauth.Authenticator {
	t.Helper()
	c, err := compositeauth.New(members...)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestNewRejectsInvalidMembership(t *testing.T) {
	good := &fakeVerifier{issuer: oidcIssuer, token: "x"}
	if _, err := compositeauth.New(); err == nil {
		t.Fatal("empty member set accepted")
	}
	if _, err := compositeauth.New(compositeauth.Member{Issuer: oidcIssuer, Authenticator: nil}); err == nil {
		t.Fatal("nil authenticator accepted")
	}
	if _, err := compositeauth.New(compositeauth.Member{Issuer: "  ", Authenticator: good}); err == nil {
		t.Fatal("blank issuer accepted")
	}
	if _, err := compositeauth.New(compositeauth.Member{Issuer: " a ", Authenticator: good}); err == nil {
		t.Fatal("issuer with surrounding whitespace accepted")
	}
	if _, err := compositeauth.New(
		compositeauth.Member{Issuer: oidcIssuer, Authenticator: good},
		compositeauth.Member{Issuer: oidcIssuer, Authenticator: good},
	); err == nil {
		t.Fatal("duplicate issuer accepted")
	}
}

func TestAuthenticateRoutesByIssuer(t *testing.T) {
	localToken, localAuth := localKeyPair(t)
	oidcMember := &fakeVerifier{issuer: oidcIssuer, token: localToken}
	c := newComposite(t,
		compositeauth.Member{Issuer: oidcIssuer, Authenticator: oidcMember},
		compositeauth.Member{Issuer: localIssuer, Authenticator: localAuth},
	)

	// A token whose iss is the local issuer is verified by the local authenticator.
	identity, err := c.Authenticate(context.Background(), localToken)
	if err != nil {
		t.Fatalf("local token rejected: %v", err)
	}
	if identity.UserID != userID || identity.TenantID != tenantID || identity.Issuer != localIssuer {
		t.Fatalf("unexpected identity: %+v", identity)
	}
	if oidcMember.calls != 0 {
		t.Fatal("oidc verifier was consulted for a local-issuer token")
	}
}

func TestAuthenticateRejectsUnknownIssuer(t *testing.T) {
	oidcMember := &fakeVerifier{issuer: oidcIssuer, token: "unused"}
	localAuth := mustLocalAuthenticator(t)
	c := newComposite(t,
		compositeauth.Member{Issuer: oidcIssuer, Authenticator: oidcMember},
		compositeauth.Member{Issuer: localIssuer, Authenticator: localAuth},
	)
	token := mintTokenWithIssuer(t, "https://attacker.example.test")
	if _, err := c.Authenticate(context.Background(), token); !errors.Is(err, compositeauth.ErrInvalidToken) {
		t.Fatalf("unknown issuer: want ErrInvalidToken, got %v", err)
	}
	if oidcMember.calls != 0 {
		t.Fatal("a member was consulted for an unowned issuer")
	}
}

func TestAuthenticateForgedIssuerCannotBeAccepted(t *testing.T) {
	// A token signed with the LOCAL key but claiming the OIDC issuer must be
	// rejected: routing sends it to the OIDC verifier, which enforces its own
	// issuer/audience and signature and refuses it.
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	// signer whose configured issuer is OIDC but uses the local-style claims; the
	// local authenticator only trusts localIssuer, so this must fail regardless.
	oidcVerifier := mustOIDCRejectingVerifier(t)
	localAuth := mustLocalAuthenticator(t)
	c := newComposite(t,
		compositeauth.Member{Issuer: oidcIssuer, Authenticator: oidcVerifier},
		compositeauth.Member{Issuer: localIssuer, Authenticator: localAuth},
	)
	forged := mintTokenWithIssuerAndKey(t, oidcIssuer, key)
	if _, err := c.Authenticate(context.Background(), forged); err == nil {
		t.Fatal("forged-issuer token accepted")
	}
}

func TestAuthenticateRejectsMalformedToken(t *testing.T) {
	localAuth := mustLocalAuthenticator(t)
	c := newComposite(t, compositeauth.Member{Issuer: localIssuer, Authenticator: localAuth})
	cases := []string{"", "not-a-jwt", "a.b", "a.b.c", strings.Repeat("x", 9000)}
	for _, bad := range cases {
		if _, err := c.Authenticate(context.Background(), bad); !errors.Is(err, compositeauth.ErrInvalidToken) {
			t.Fatalf("malformed %q: want ErrInvalidToken, got %v", bad, err)
		}
	}
}

func mustLocalAuthenticator(t *testing.T) httpserver.Authenticator {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	auth, err := localauthtoken.NewAuthenticator(localauthtoken.Config{
		Issuer:   localIssuer,
		Audience: audience,
		TTL:      time.Hour,
	}, map[string]*rsa.PublicKey{signingKid: &key.PublicKey})
	if err != nil {
		t.Fatal(err)
	}
	return auth
}

// mustOIDCRejectingVerifier returns a verifier that only accepts tokens issued
// for the OIDC issuer by a key it does NOT hold, so any locally-forged token is
// rejected — modelling the real OIDC authenticator's independent verification.
func mustOIDCRejectingVerifier(t *testing.T) httpserver.Authenticator {
	t.Helper()
	// An authenticator configured for oidcIssuer with an unrelated key ring will
	// reject any token not signed by that ring, including a forged one.
	otherKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	auth, err := localauthtoken.NewAuthenticator(localauthtoken.Config{
		Issuer:   oidcIssuer,
		Audience: audience,
		TTL:      time.Hour,
	}, map[string]*rsa.PublicKey{signingKid: &otherKey.PublicKey})
	if err != nil {
		t.Fatal(err)
	}
	return auth
}

func mintTokenWithIssuer(t *testing.T, issuer string) string {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return mintTokenWithIssuerAndKey(t, issuer, key)
}

func mintTokenWithIssuerAndKey(t *testing.T, issuer string, key *rsa.PrivateKey) string {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Second)
	claims := jwt.RegisteredClaims{
		Issuer:    issuer,
		Subject:   userID,
		Audience:  jwt.ClaimStrings{audience},
		ExpiresAt: jwt.NewNumericDate(now.Add(time.Hour)),
		IssuedAt:  jwt.NewNumericDate(now),
		ID:        "test-jti",
	}
	token := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
	token.Header["kid"] = signingKid
	signed, err := token.SignedString(key)
	if err != nil {
		t.Fatal(err)
	}
	return signed
}
