package localoidc

import (
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// The admin console is the only browser client this identity source may serve.
// These tests pin that it can complete a real authorization-code + PKCE login
// against the loopback HTTPS origin, and that nothing broader is accepted.
// Every principal here stays synthetic.

var webVerifier = strings.Repeat("v", 64)

func webChallenge() string {
	sum := sha256.Sum256([]byte(webVerifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func webOrigin(t *testing.T) string {
	t.Helper()
	server := httptest.NewUnstartedServer(nil)
	defer server.Close()
	return "https://" + server.Listener.Addr().String()
}

// webFixture serves the four native clients plus the console client from one
// loopback origin, mirroring how cmd/im-local-test-idp wires a live stack.
func webFixture(t *testing.T, capacity int) *browserFixture {
	t.Helper()
	f := &browserFixture{now: time.Now().UTC().Truncate(time.Second)}
	f.server = httptest.NewUnstartedServer(nil)
	origin := "https://" + f.server.Listener.Addr().String()
	f.cfg = Config{
		Issuer: origin + "/oidc", Audience: "enterprise-im-api", MaxPending: capacity,
		Now: func() time.Time { return f.now },
		Clients: map[string]Client{
			"im-android": {ID: "im-android", RedirectURI: "com.enterpriseim.client:/oauth/callback"},
			"im-ios":     {ID: "im-ios", RedirectURI: "com.enterpriseim.client:/oauth/callback"},
			"im-macos":   {ID: "im-macos", RedirectURI: "http://127.0.0.1/oauth/callback", Loopback: true},
			WebClientID:  {ID: WebClientID, RedirectURI: origin + "/web/"},
		},
		Users: []User{{Subject: "local-alice", Name: "Alice"}, {Subject: "local-bob", Name: "Bob"}},
	}
	provider, err := New(f.cfg)
	if err != nil {
		t.Fatal(err)
	}
	f.server.Config.Handler = provider
	f.server.StartTLS()
	t.Cleanup(f.server.Close)
	f.client = f.server.Client()
	f.client.Jar, _ = cookiejar.New(nil)
	f.client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return f
}

func (f *browserFixture) webQuery() url.Values {
	random := base64.RawURLEncoding.EncodeToString([]byte(strings.Repeat("w", 32)))
	return url.Values{
		"client_id":             {WebClientID},
		"redirect_uri":          {strings.TrimSuffix(f.cfg.Issuer, "/oidc") + "/web/"},
		"response_type":         {"code"},
		"scope":                 {"openid profile"},
		"code_challenge_method": {"S256"},
		"code_challenge":        {webChallenge()},
		"state":                 {random},
		"nonce":                 {random},
	}
}

func (f *browserFixture) webExchange(code string) url.Values {
	return url.Values{
		"grant_type":    {"authorization_code"},
		"client_id":     {WebClientID},
		"code":          {code},
		"redirect_uri":  {strings.TrimSuffix(f.cfg.Issuer, "/oidc") + "/web/"},
		"code_verifier": {webVerifier},
	}
}

func TestWebClientCompletesConsoleLogin(t *testing.T) {
	f := webFixture(t, 256)
	q := f.webQuery()
	response, page := f.authorize(t, q)
	if response.StatusCode != 200 || !strings.Contains(string(page), "本地合成身份源") {
		t.Fatal("console login did not reach the identity selector", response.StatusCode)
	}
	chosen := f.choose(t, page, "local-alice")
	body(t, chosen)
	if chosen.StatusCode != 302 {
		t.Fatal("selection denied", chosen.StatusCode)
	}
	callback, err := url.Parse(chosen.Header.Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	origin := strings.TrimSuffix(f.cfg.Issuer, "/oidc")
	if callback.Scheme != "https" || callback.Host != strings.TrimPrefix(origin, "https://") || callback.Path != "/web/" {
		t.Fatal("callback left the console origin", callback.String())
	}
	code := callback.Query().Get("code")
	if code == "" || callback.Query().Get("state") != q.Get("state") {
		t.Fatal("callback lost code or state")
	}

	status, tokens := f.token(t, f.webExchange(code))
	if status != 200 {
		t.Fatal("console token exchange rejected", status)
	}
	access := f.verified(t, tokens["access_token"].(string), "enterprise-im-api")
	if access.Claims.(jwt.MapClaims)["client_id"] != WebClientID || access.Claims.(jwt.MapClaims)["sub"] != "local-alice" {
		t.Fatal("console access token bound to the wrong principal")
	}
	identity := f.verified(t, tokens["id_token"].(string), WebClientID)
	if identity.Claims.(jwt.MapClaims)["nonce"] != q.Get("nonce") {
		t.Fatal("console nonce lost")
	}

	if status, _ = f.token(t, f.webExchange(code)); status != 400 {
		t.Fatal("console code replay accepted")
	}
}

func TestWebClientRejectsEveryOtherCallback(t *testing.T) {
	f := webFixture(t, 256)
	origin := strings.TrimSuffix(f.cfg.Issuer, "/oidc")
	for _, name := range []string{"external", "other-path", "root", "native-scheme", "query", "fragment", "loopback-http"} {
		t.Run(name, func(t *testing.T) {
			q := f.webQuery()
			switch name {
			case "external":
				q.Set("redirect_uri", "https://external.invalid/web/")
			case "other-path":
				q.Set("redirect_uri", origin+"/admin/")
			case "root":
				q.Set("redirect_uri", origin+"/")
			case "native-scheme":
				q.Set("redirect_uri", "com.enterpriseim.client:/web/")
			case "query":
				q.Set("redirect_uri", origin+"/web/?x=1")
			case "fragment":
				q.Set("redirect_uri", origin+"/web/#x")
			case "loopback-http":
				q.Set("redirect_uri", "http://127.0.0.1:49152/web/")
			}
			response, _ := f.authorize(t, q)
			if response.StatusCode != 400 {
				t.Fatal("console callback accepted", response.StatusCode, q.Get("redirect_uri"))
			}
		})
	}
}

func TestWebClientRegistrationIsShapeBound(t *testing.T) {
	origin := webOrigin(t)
	native := map[string]Client{
		"im-android": {ID: "im-android", RedirectURI: "com.enterpriseim.client:/oauth/callback"},
		"im-ios":     {ID: "im-ios", RedirectURI: "com.enterpriseim.client:/oauth/callback"},
		"im-macos":   {ID: "im-macos", RedirectURI: "http://127.0.0.1/oauth/callback", Loopback: true},
	}
	users := []User{{Subject: "local-alice", Name: "Alice"}}
	build := func(clients map[string]Client) error {
		_, err := New(Config{Issuer: origin + "/oidc", Audience: "enterprise-im-api", Clients: clients, Users: users})
		return err
	}
	valid := map[string]Client{"im-android": native["im-android"], WebClientID: {ID: WebClientID, RedirectURI: origin + "/web/"}}
	if err := build(valid); err != nil {
		t.Fatal("console client registration rejected", err)
	}
	for _, bad := range []struct {
		name    string
		clients map[string]Client
	}{
		{"loopback-flag", map[string]Client{"im-android": native["im-android"], WebClientID: {ID: WebClientID, RedirectURI: origin + "/web/", Loopback: true}}},
		{"missing-path", map[string]Client{"im-android": native["im-android"], WebClientID: {ID: WebClientID, RedirectURI: origin}}},
		{"extra-segment", map[string]Client{"im-android": native["im-android"], WebClientID: {ID: WebClientID, RedirectURI: origin + "/web"}}},
		{"trailing-slash", map[string]Client{"im-android": native["im-android"], WebClientID: {ID: WebClientID, RedirectURI: origin + "/web//"}}},
		{"wrong-host", map[string]Client{"im-android": native["im-android"], WebClientID: {ID: WebClientID, RedirectURI: "https://localhost:49152/web/"}}},
		{"plain-http", map[string]Client{"im-android": native["im-android"], WebClientID: {ID: WebClientID, RedirectURI: "http://127.0.0.1:49152/web/"}}},
		{"id-mismatch", map[string]Client{"im-android": native["im-android"], WebClientID: {ID: "im-web", RedirectURI: origin + "/web/"}}},
		{"sixth-client", map[string]Client{"im-android": native["im-android"], WebClientID: {ID: WebClientID, RedirectURI: origin + "/web/"}, "im-extra": {ID: "im-extra", RedirectURI: origin + "/web/"}}},
	} {
		if err := build(bad.clients); err == nil {
			t.Fatal("malformed console client accepted", bad.name)
		}
	}
}

func TestWebClientCallbackCSPIsOriginBound(t *testing.T) {
	f := webFixture(t, 256)
	q := f.webQuery()
	response, page := f.authorize(t, q)
	origin := strings.TrimSuffix(f.cfg.Issuer, "/oidc")
	expected := "form-action 'self' " + origin + ";"
	if !strings.Contains(response.Header.Get("Content-Security-Policy"), expected) {
		t.Fatal("console callback CSP is not origin bound", response.Header.Get("Content-Security-Policy"))
	}
	if csp := response.Header.Get("Content-Security-Policy"); strings.Contains(csp, "/web/") {
		t.Fatal("console callback CSP carries a path", csp)
	}
	chosen := f.choose(t, page, "local-alice")
	body(t, chosen)
	if !strings.Contains(chosen.Header.Get("Content-Security-Policy"), expected) {
		t.Fatal("console redirect lost the bounded callback CSP")
	}
}

// The console client must not widen what any native client may do.
func TestWebClientDoesNotLeakIntoNativeClients(t *testing.T) {
	f := webFixture(t, 256)
	q := f.query()
	q.Set("client_id", "im-android")
	q.Set("redirect_uri", originOf(f)+"/web/")
	response, _ := f.authorize(t, q)
	if response.StatusCode != 400 {
		t.Fatal("native client adopted the console callback")
	}
}

func originOf(f *browserFixture) string {
	return strings.TrimSuffix(f.cfg.Issuer, "/oidc")
}