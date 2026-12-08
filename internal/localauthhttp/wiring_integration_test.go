package localauthhttp_test

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/time/rate"

	"github.com/leileipei/Enterprise_IM/internal/compositeauth"
	"github.com/leileipei/Enterprise_IM/internal/httpserver"
	"github.com/leileipei/Enterprise_IM/internal/localauth"
	"github.com/leileipei/Enterprise_IM/internal/localauthconfig"
	"github.com/leileipei/Enterprise_IM/internal/localauthhttp"
	"github.com/leileipei/Enterprise_IM/internal/policystore"
)

// recordingSelfService captures the identity the protected route resolves and
// returns an empty self-context, so the test proves the auth wiring (token ->
// composite -> bearer middleware -> protected route) without needing membership
// rows in the database.
type recordingSelfService struct {
	gotTenant string
	gotUser   string
	calls     int
}

func (s *recordingSelfService) GetSelfContext(_ context.Context, tenantID, userID string) (policystore.SelfContext, error) {
	s.gotTenant = tenantID
	s.gotUser = userID
	s.calls++
	return policystore.SelfContext{}, nil
}

// stubOIDCAuthenticator never accepts a token; it only exists so the composite
// has an OIDC member whose issuer is distinct from the local issuer.
type stubOIDCAuthenticator struct{}

func (stubOIDCAuthenticator) Authenticate(context.Context, string) (httpserver.VerifiedIdentity, error) {
	return httpserver.VerifiedIdentity{}, httpserver.ErrAuthUnavailable
}

func writeLocalKeyFile(t *testing.T) (path string, issuer, audience, kid string) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	path = filepath.Join(t.TempDir(), "local-signing.pem")
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	return path, "https://im.example.test/local", "enterprise-im-api", "local-key-1"
}

// TestLocalLoginEndToEndThroughComposite is the headline proof: a client posts
// tenant + employee number + password to the mounted login endpoint, receives a
// local access token, and that token is accepted by a protected route through a
// composite (OIDC + local) authenticator, resolving the correct identity.
func TestLocalLoginEndToEndThroughComposite(t *testing.T) {
	conn := testDB(t)
	seedUsers(t, conn)

	keyPath, issuer, audience, kid := writeLocalKeyFile(t)
	cfg := localauthconfig.Config{
		Enabled: true, Issuer: issuer, Audience: audience, TTL: time.Hour,
		KeyID: kid, PrivateKeyPath: keyPath, LoginRatePerSecond: 100, LoginBurst: 100,
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	signer, err := cfg.Signer(nil)
	if err != nil {
		t.Fatal(err)
	}
	localAuth, err := cfg.Authenticator(nil)
	if err != nil {
		t.Fatal(err)
	}
	composite, err := compositeauth.New(
		compositeauth.Member{Issuer: "https://sso.example.test/group", Authenticator: stubOIDCAuthenticator{}},
		compositeauth.Member{Issuer: issuer, Authenticator: localAuth},
	)
	if err != nil {
		t.Fatal(err)
	}

	self := &recordingSelfService{}
	protected, err := httpserver.HandlerWithSelfContext(http.NotFoundHandler(), composite, self)
	if err != nil {
		t.Fatal(err)
	}
	limiter, err := localauthhttp.NewGlobalRateLimiter(rate.Limit(cfg.LoginRatePerSecond), cfg.LoginBurst)
	if err != nil {
		t.Fatal(err)
	}
	login := &localauthhttp.Handler{
		DB:      conn,
		Auth:    localauth.Service{DB: conn},
		Issuer:  signer,
		Limiter: limiter,
	}
	root, err := httpserver.HandlerWithLocalLogin(protected, login)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(root)
	defer srv.Close()

	// 1. log in with the local credential
	body, _ := json.Marshal(map[string]string{"tenant": tenantCode, "employee_no": empA, "password": goodPass})
	resp, err := srv.Client().Post(srv.URL+httpserver.LocalLoginPath, "application/json", strings.NewReader(string(body)))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("login status = %d, want 200", resp.StatusCode)
	}
	var out struct {
		AccessToken string `json:"access_token"`
		TokenType   string `json:"token_type"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if out.AccessToken == "" || out.TokenType != "Bearer" {
		t.Fatalf("bad login response: %+v", out)
	}

	// 2. present the token to a protected route; the composite routes it to the
	// local verifier, which accepts it and resolves the seeded identity.
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/v1/me", nil)
	req.Header.Set("Authorization", "Bearer "+out.AccessToken)
	presp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer presp.Body.Close()
	if presp.StatusCode != http.StatusOK {
		t.Fatalf("protected status = %d, want 200", presp.StatusCode)
	}
	if self.calls != 1 || self.gotTenant != tenantA || self.gotUser != userA {
		t.Fatalf("identity not resolved: calls=%d tenant=%q user=%q", self.calls, self.gotTenant, self.gotUser)
	}
}

// TestLocalLoginTokenRejectedByUnrelatedIssuer proves routing safety: a token
// claiming an issuer the composite does not own is rejected before any member
// verifies it, so a protected route never accepts it.
func TestLocalLoginTokenRejectedByUnrelatedIssuer(t *testing.T) {
	conn := testDB(t)
	seedUsers(t, conn)

	keyPath, issuer, audience, kid := writeLocalKeyFile(t)
	cfg := localauthconfig.Config{
		Enabled: true, Issuer: issuer, Audience: audience, TTL: time.Hour,
		KeyID: kid, PrivateKeyPath: keyPath, LoginRatePerSecond: 100, LoginBurst: 100,
	}
	signer, err := cfg.Signer(nil)
	if err != nil {
		t.Fatal(err)
	}
	localAuth, err := cfg.Authenticator(nil)
	if err != nil {
		t.Fatal(err)
	}
	composite, err := compositeauth.New(
		compositeauth.Member{Issuer: issuer, Authenticator: localAuth},
	)
	if err != nil {
		t.Fatal(err)
	}

	self := &recordingSelfService{}
	protected, err := httpserver.HandlerWithSelfContext(http.NotFoundHandler(), composite, self)
	if err != nil {
		t.Fatal(err)
	}
	limiter, _ := localauthhttp.NewGlobalRateLimiter(rate.Limit(100), 100)
	login := &localauthhttp.Handler{DB: conn, Auth: localauth.Service{DB: conn}, Issuer: signer, Limiter: limiter}
	root, err := httpserver.HandlerWithLocalLogin(protected, login)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(root)
	defer srv.Close()

	// log in to obtain a genuine local token, then tamper its issuer claim so it
	// names an issuer the composite does not own.
	body, _ := json.Marshal(map[string]string{"tenant": tenantCode, "employee_no": empA, "password": goodPass})
	resp, err := srv.Client().Post(srv.URL+httpserver.LocalLoginPath, "application/json", strings.NewReader(string(body)))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out struct{ AccessToken string }
	json.NewDecoder(resp.Body).Decode(&out)

	forged := forgeIssuer(out.AccessToken, "https://attacker.example.test")
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/v1/me", nil)
	req.Header.Set("Authorization", "Bearer "+forged)
	presp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer presp.Body.Close()
	if presp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("forged-issuer token status = %d, want 401", presp.StatusCode)
	}
	if self.calls != 0 {
		t.Fatal("protected route was reached with a forged-issuer token")
	}
}

// forgeIssuer rewrites only the payload's "iss" claim of a compact JWT without
// re-signing, producing a token whose issuer no longer matches its signature.
func forgeIssuer(token, issuer string) string {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return token
	}
	payload := parts[1]
	// payload is base64url without padding; decode, swap iss, re-encode.
	decoded, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		return token
	}
	var claims map[string]any
	if json.Unmarshal(decoded, &claims) != nil {
		return token
	}
	claims["iss"] = issuer
	reencoded, err := json.Marshal(claims)
	if err != nil {
		return token
	}
	parts[1] = base64.RawURLEncoding.EncodeToString(reencoded)
	return strings.Join(parts, ".")
}
