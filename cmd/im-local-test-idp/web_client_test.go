package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The admin console browser login only works if this identity source actually
// knows the console client. These tests drive the real binary and assert that
// web_client is the only thing that decides whether it does.

func webClientFixture(t *testing.T, webClient bool) (string, RuntimeConfig) {
	t.Helper()
	root, e := filepath.EvalSymlinks(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	owner := strings.Repeat("c", 32)
	private := filepath.Join(root, owner)
	if e = os.Mkdir(private, 0700); e != nil {
		t.Fatal(e)
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{}`)) }))
	t.Cleanup(upstream.Close)
	cfg := RuntimeConfig{Owner: owner, Source: strings.Repeat("d", 40), PrivateDir: private,
		Listen: "127.0.0.1:0", Upstream: upstream.URL, LeaseSeconds: 60, WebClient: webClient}
	path := filepath.Join(private, "idp.json")
	saveConfig(t, path, cfg)
	return path, cfg
}

func opaqueValue(seed byte) string {
	return base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{seed}, 32))
}

func challenge() string {
	sum := sha256.Sum256([]byte(strings.Repeat("v", 64)))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func consoleLoginStatus(t *testing.T, webClient bool) int {
	t.Helper()
	path, cfg := webClientFixture(t, webClient)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- run(ctx, []string{"--config", path}, io.Discard) }()

	readyPath := filepath.Join(cfg.PrivateDir, "idp-ready.json")
	var ready Ready
	end := time.Now().Add(10 * time.Second)
	for {
		b, e := os.ReadFile(readyPath)
		if e == nil && json.Unmarshal(b, &ready) == nil && ready.Origin != "" {
			break
		}
		select {
		case e := <-done:
			t.Fatal("identity source stopped before ready", e)
		default:
		}
		if time.Now().After(end) {
			t.Fatal("ready deadline")
		}
		time.Sleep(10 * time.Millisecond)
	}
	ca, e := os.ReadFile(ready.CACert)
	if e != nil {
		t.Fatal(e)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(ca) {
		t.Fatal("unusable local CA")
	}
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}}, Timeout: 5 * time.Second}

	query := "client_id=enterprise-im-web&redirect_uri=" + url.QueryEscape(ready.Origin+"/web/") +
		"&response_type=code&scope=openid+profile&code_challenge_method=S256&code_challenge=" + challenge() +
		"&state=" + opaqueValue(1) + "&nonce=" + opaqueValue(2)
	res, e := client.Get(ready.Issuer + "/authorize?" + query)
	if e != nil {
		t.Fatal(e)
	}
	defer res.Body.Close()
	io.Copy(io.Discard, res.Body)
	return res.StatusCode
}

func TestWebClientConfigDecidesConsoleLogin(t *testing.T) {
	if status := consoleLoginStatus(t, false); status != 400 {
		t.Fatal("console login reachable without web_client", status)
	}
	if status := consoleLoginStatus(t, true); status != 200 {
		t.Fatal("console login unreachable with web_client", status)
	}
}