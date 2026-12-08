package main

import (
	"context"
	"errors"
	"testing"

	"github.com/leileipei/Enterprise_IM/internal/compositeauth"
	"github.com/leileipei/Enterprise_IM/internal/httpserver"
)

type stubAuth struct{ issuer string }

func (s stubAuth) Authenticate(context.Context, string) (httpserver.VerifiedIdentity, error) {
	return httpserver.VerifiedIdentity{Issuer: s.issuer}, errors.New("stub never verifies")
}

func TestBuildAuthenticatorSelection(t *testing.T) {
	const oidcIss = "https://sso.example.test/group"
	const localIss = "https://im.example.test/local"
	oidcAuth := stubAuth{issuer: oidcIss}
	localAuth := stubAuth{issuer: localIss}

	// both off -> nil, no error
	got, err := buildAuthenticator(false, false, oidcIss, nil, localIss, nil)
	if err != nil || got != nil {
		t.Fatalf("both off: got=%v err=%v", got, err)
	}

	// oidc only -> the oidc authenticator
	got, err = buildAuthenticator(true, false, oidcIss, oidcAuth, localIss, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := got.(*compositeauth.Authenticator); ok {
		t.Fatal("oidc-only must not be composite")
	}

	// local only -> the local authenticator
	got, err = buildAuthenticator(false, true, oidcIss, nil, localIss, localAuth)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := got.(*compositeauth.Authenticator); ok {
		t.Fatal("local-only must not be composite")
	}

	// both on -> composite
	got, err = buildAuthenticator(true, true, oidcIss, oidcAuth, localIss, localAuth)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := got.(*compositeauth.Authenticator); !ok {
		t.Fatal("both-on must be composite")
	}
}

func TestBuildAuthenticatorRejectsMisconfiguration(t *testing.T) {
	const oidcIss = "https://sso.example.test/group"
	const localIss = "https://im.example.test/local"
	oidcAuth := stubAuth{issuer: oidcIss}
	localAuth := stubAuth{issuer: localIss}

	cases := []struct {
		name                      string
		oidcEnabled, localEnabled bool
		oidcIssuer                string
		oidcAuth, localAuth       httpserver.Authenticator
	}{
		{"both on but same issuer", true, true, oidcIss, oidcAuth, localAuth},
		{"both on but blank local issuer", true, true, oidcIss, oidcAuth, localAuth},
		{"both on but missing oidc auth", true, true, oidcIss, nil, localAuth},
		{"both on but missing local auth", true, true, oidcIss, oidcAuth, nil},
		{"oidc on but no oidc auth", true, false, oidcIss, nil, nil},
		{"local on but no local auth", false, true, oidcIss, nil, nil},
	}
	for _, tc := range cases {
		oidcIssuer := tc.oidcIssuer
		localIssuer := localIss
		if tc.name == "both on but same issuer" {
			oidcIssuer = localIss // force collision
		}
		if tc.name == "both on but blank local issuer" {
			localIssuer = ""
		}
		if _, err := buildAuthenticator(tc.oidcEnabled, tc.localEnabled, oidcIssuer, tc.oidcAuth, localIssuer, tc.localAuth); err == nil {
			t.Fatalf("%s: expected error", tc.name)
		}
	}
}

func TestTrustedIssuersFollowsEnabledProviders(t *testing.T) {
	const oidcIss = "https://sso.example.test/group"
	const localIss = "https://im.example.test/local"

	cases := []struct {
		name                      string
		oidcEnabled, localEnabled bool
		oidcIssuer, localIssuer   string
		want                      []string
	}{
		{"no provider enabled", false, false, oidcIss, localIss, []string{}},
		{"oidc only", true, false, oidcIss, localIss, []string{oidcIss}},
		{"local only", false, true, oidcIss, localIss, []string{localIss}},
		{"both enabled", true, true, oidcIss, localIss, []string{oidcIss, localIss}},
		{"enabled with blank issuer stays closed", true, false, "", localIss, []string{}},
	}
	for _, tc := range cases {
		got := trustedIssuers(tc.oidcEnabled, tc.localEnabled, tc.oidcIssuer, tc.localIssuer)
		if len(got) != len(tc.want) {
			t.Errorf("%s: got %v want %v", tc.name, got, tc.want)
			continue
		}
		for i := range got {
			if got[i] != tc.want[i] {
				t.Errorf("%s: got %v want %v", tc.name, got, tc.want)
				break
			}
		}
	}
}
