package localauthconfig_test

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/leileipei/Enterprise_IM/internal/localauth"
	"github.com/leileipei/Enterprise_IM/internal/localauthconfig"
)

func fakeIdentity() localauth.AuthenticatedIdentity {
	return localauth.AuthenticatedIdentity{
		TenantID:         "tenant-1",
		UserID:           "user-1",
		GlobalEmployeeNo: "AA001",
		DisplayName:      "测试用户",
	}
}

func env(values map[string]string) func(string) string {
	return func(key string) string { return values[key] }
}

func validLocalEnv(t *testing.T) map[string]string {
	t.Helper()
	keyPath := writePEMKey(t, "PRIVATE KEY", pkcs8Key(t))
	return map[string]string{
		"IM_LOCAL_AUTH_ENABLED":          "true",
		"IM_LOCAL_AUTH_ISSUER":           "https://im.example.test/local",
		"IM_LOCAL_AUTH_AUDIENCE":         "enterprise-im-api",
		"IM_LOCAL_AUTH_KEY_ID":           "local-key-1",
		"IM_LOCAL_AUTH_PRIVATE_KEY_PATH": keyPath,
	}
}

// pkcs8Key generates a fresh 2048-bit RSA key for key-loading tests.
func pkcs8Key(t *testing.T) []byte {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return der
}

func writePEMKey(t *testing.T, blockType string, der []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "local-signing.pem")
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: blockType, Bytes: der})
	if err := os.WriteFile(path, pemBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestConfigFromEnvDefaultsOff(t *testing.T) {
	cfg, err := localauthconfig.ConfigFromEnv(env(nil))
	if err != nil || cfg.Enabled {
		t.Fatalf("default must be disabled: enabled=%v err=%v", cfg.Enabled, err)
	}
	if cfg, err := localauthconfig.ConfigFromEnv(env(map[string]string{"IM_LOCAL_AUTH_ENABLED": "false"})); err != nil || cfg.Enabled {
		t.Fatalf("explicit false must disable: %v %v", cfg.Enabled, err)
	}
	if _, err := localauthconfig.ConfigFromEnv(env(map[string]string{"IM_LOCAL_AUTH_ENABLED": "yes"})); err == nil {
		t.Fatal("garbage enable flag must fail startup")
	}
}

func TestConfigFromEnvRequiresSecurityCriticalValues(t *testing.T) {
	for _, drop := range []string{"IM_LOCAL_AUTH_ISSUER", "IM_LOCAL_AUTH_AUDIENCE", "IM_LOCAL_AUTH_KEY_ID", "IM_LOCAL_AUTH_PRIVATE_KEY_PATH"} {
		settings := validLocalEnv(t)
		delete(settings, drop)
		if _, err := localauthconfig.ConfigFromEnv(env(settings)); err == nil {
			t.Fatalf("missing %s accepted", drop)
		}
	}
	// surrounding whitespace is rejected
	settings := validLocalEnv(t)
	settings["IM_LOCAL_AUTH_ISSUER"] = " https://im.example.test/local "
	if _, err := localauthconfig.ConfigFromEnv(env(settings)); err == nil {
		t.Fatal("issuer with surrounding whitespace accepted")
	}
	// relative key path rejected
	settings = validLocalEnv(t)
	settings["IM_LOCAL_AUTH_PRIVATE_KEY_PATH"] = "relative/key.pem"
	if _, err := localauthconfig.ConfigFromEnv(env(settings)); err == nil {
		t.Fatal("relative key path accepted")
	}
}

func TestConfigFromEnvParsesValidAndAppliesDefaults(t *testing.T) {
	cfg, err := localauthconfig.ConfigFromEnv(env(validLocalEnv(t)))
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Enabled || cfg.Issuer != "https://im.example.test/local" || cfg.Audience != "enterprise-im-api" || cfg.KeyID != "local-key-1" {
		t.Fatalf("unexpected config: %+v", cfg)
	}
	if cfg.TTL != localauthconfig.DefaultTokenTTL || cfg.LoginRatePerSecond != localauthconfig.DefaultLoginRatePerSecond || cfg.LoginBurst != localauthconfig.DefaultLoginBurst {
		t.Fatalf("defaults not applied: %+v", cfg)
	}
	// explicit overrides parse
	settings := validLocalEnv(t)
	settings["IM_LOCAL_AUTH_TOKEN_TTL"] = "15m"
	settings["IM_LOCAL_AUTH_LOGIN_RATE_PER_SECOND"] = "25"
	settings["IM_LOCAL_AUTH_LOGIN_BURST"] = "50"
	cfg, err = localauthconfig.ConfigFromEnv(env(settings))
	if err != nil || cfg.TTL != 15*time.Minute || cfg.LoginRatePerSecond != 25 || cfg.LoginBurst != 50 {
		t.Fatalf("overrides not applied: %+v err=%v", cfg, err)
	}
}

func TestConfigFromEnvRejectsBadOptionalValues(t *testing.T) {
	cases := []struct{ key, bad string }{
		{"IM_LOCAL_AUTH_TOKEN_TTL", "0s"},
		{"IM_LOCAL_AUTH_TOKEN_TTL", "-5m"},
		{"IM_LOCAL_AUTH_TOKEN_TTL", "48h"},
		{"IM_LOCAL_AUTH_TOKEN_TTL", "abc"},
		{"IM_LOCAL_AUTH_LOGIN_RATE_PER_SECOND", "0"},
		{"IM_LOCAL_AUTH_LOGIN_RATE_PER_SECOND", "-1"},
		{"IM_LOCAL_AUTH_LOGIN_RATE_PER_SECOND", "10001"},
		{"IM_LOCAL_AUTH_LOGIN_RATE_PER_SECOND", "x"},
		{"IM_LOCAL_AUTH_LOGIN_BURST", "0"},
		{"IM_LOCAL_AUTH_LOGIN_BURST", "-3"},
		{"IM_LOCAL_AUTH_LOGIN_BURST", "not-an-int"},
	}
	for _, tc := range cases {
		settings := validLocalEnv(t)
		settings[tc.key] = tc.bad
		if _, err := localauthconfig.ConfigFromEnv(env(settings)); err == nil {
			t.Fatalf("%s=%q accepted", tc.key, tc.bad)
		}
	}
}

func TestLoadPrivateKeyAcceptsPKCS8AndPKCS1(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	pkcs8, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	pkcs1 := x509.MarshalPKCS1PrivateKey(key)

	for _, tc := range []struct {
		name, blockType string
		der             []byte
	}{
		{"pkcs8", "PRIVATE KEY", pkcs8},
		{"pkcs1", "RSA PRIVATE KEY", pkcs1},
	} {
		path := writePEMKey(t, tc.blockType, tc.der)
		loaded, err := localauthconfig.LoadPrivateKey(path)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if loaded.PublicKey.N.Cmp(key.PublicKey.N) != 0 {
			t.Fatalf("%s: loaded key mismatch", tc.name)
		}
	}
}

func TestLoadPrivateKeyRejectsBadInput(t *testing.T) {
	dir := t.TempDir()
	// missing file
	if _, err := localauthconfig.LoadPrivateKey(filepath.Join(dir, "nope.pem")); err == nil {
		t.Fatal("missing file accepted")
	}
	// not PEM
	notPem := filepath.Join(dir, "not.pem")
	os.WriteFile(notPem, []byte("hello world"), 0o600)
	if _, err := localauthconfig.LoadPrivateKey(notPem); err == nil {
		t.Fatal("non-PEM accepted")
	}
	// unsupported PEM type
	wrongType := filepath.Join(dir, "wrong.pem")
	os.WriteFile(wrongType, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte("x")}), 0o600)
	if _, err := localauthconfig.LoadPrivateKey(wrongType); err == nil {
		t.Fatal("wrong PEM type accepted")
	}
	// too-small key
	small, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		t.Fatal(err)
	}
	smallDER, _ := x509.MarshalPKCS8PrivateKey(small)
	smallPath := writePEMKey(t, "PRIVATE KEY", smallDER)
	if _, err := localauthconfig.LoadPrivateKey(smallPath); err == nil {
		t.Fatal("sub-2048 key accepted")
	}
}

func TestSignerAndAuthenticatorRoundTrip(t *testing.T) {
	settings := validLocalEnv(t)
	cfg, err := localauthconfig.ConfigFromEnv(env(settings))
	if err != nil {
		t.Fatal(err)
	}
	// Wall-clock time (nil) so the issued token's iat/exp bracket the moment the
	// stateless verifier checks them; a fixed past clock would mint an expired token.
	signer, err := cfg.Signer(nil)
	if err != nil {
		t.Fatal(err)
	}
	authenticator, err := cfg.Authenticator(nil)
	if err != nil {
		t.Fatal(err)
	}
	token, _, err := signer.Issue(t.Context(), fakeIdentity())
	if err != nil {
		t.Fatal(err)
	}
	identity, err := authenticator.Authenticate(t.Context(), token)
	if err != nil {
		t.Fatal(err)
	}
	if identity.UserID != "user-1" || identity.TenantID != "tenant-1" || identity.Issuer != cfg.Issuer {
		t.Fatalf("round-trip identity mismatch: %+v", identity)
	}
}

func TestSignerFailsOnUnreadableKey(t *testing.T) {
	settings := validLocalEnv(t)
	settings["IM_LOCAL_AUTH_PRIVATE_KEY_PATH"] = filepath.Join(t.TempDir(), "missing.pem")
	cfg, err := localauthconfig.ConfigFromEnv(env(settings))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cfg.Signer(nil); err == nil {
		t.Fatal("signer built from missing key")
	}
	if _, err := cfg.Authenticator(nil); err == nil {
		t.Fatal("authenticator built from missing key")
	}
}
