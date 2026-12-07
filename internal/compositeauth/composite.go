// Package compositeauth composes several token authenticators behind the single
// httpserver.Authenticator interface, routing each incoming token to the one
// provider that owns its issuer. It lets a deployment accept tokens from an
// external OIDC provider and from the system-owned local identity provider at
// the same time, or run the local provider alone.
//
// Routing reads only the token's unverified "iss" claim to choose which
// verifier to call; it never authorizes on that value. The selected verifier
// then performs full cryptographic verification, including its own issuer and
// audience enforcement and signature check, so a token cannot be steered into
// acceptance by forging its issuer claim.
package compositeauth

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"

	"github.com/leileipei/Enterprise_IM/internal/httpserver"
)

// ErrInvalidToken reports a token the composite router cannot dispatch: it is
// too large, malformed, carries no usable issuer, or names an issuer no
// configured provider owns. It is the same class of failure the individual
// authenticators return for a bad token, so the bearer middleware maps it to a
// generic 401.
var ErrInvalidToken = errors.New("invalid access token")

// maxTokenBytes bounds the raw token before any parsing, mirroring the limit
// the bearer middleware and the individual authenticators apply.
const maxTokenBytes = 8192

// Member binds a token issuer to the authenticator that verifies tokens for it.
type Member struct {
	Issuer        string
	Authenticator httpserver.Authenticator
}

// Authenticator dispatches token verification by issuer to a configured member.
type Authenticator struct {
	byIssuer map[string]httpserver.Authenticator
}

// New builds a composite authenticator from its members. It fails closed on an
// empty member set, a nil authenticator, a blank issuer, or two members
// claiming the same issuer (which would make routing ambiguous).
func New(members ...Member) (*Authenticator, error) {
	if len(members) == 0 {
		return nil, errors.New("composite authenticator requires at least one member")
	}
	byIssuer := make(map[string]httpserver.Authenticator, len(members))
	for _, m := range members {
		if m.Authenticator == nil {
			return nil, errors.New("composite member authenticator is required")
		}
		if strings.TrimSpace(m.Issuer) != m.Issuer || m.Issuer == "" {
			return nil, errors.New("composite member issuer must be non-blank without surrounding whitespace")
		}
		if _, exists := byIssuer[m.Issuer]; exists {
			return nil, errors.New("composite member issuers must be unique")
		}
		byIssuer[m.Issuer] = m.Authenticator
	}
	return &Authenticator{byIssuer: byIssuer}, nil
}

// Authenticate routes the token to the member that owns its issuer and returns
// that member's verification result. A token whose issuer is absent, unknown,
// or unreadable is rejected with ErrInvalidToken without consulting any member.
func (a *Authenticator) Authenticate(ctx context.Context, raw string) (httpserver.VerifiedIdentity, error) {
	if a == nil || raw == "" || len(raw) > maxTokenBytes {
		return httpserver.VerifiedIdentity{}, ErrInvalidToken
	}
	issuer, ok := peekIssuer(raw)
	if !ok {
		return httpserver.VerifiedIdentity{}, ErrInvalidToken
	}
	verifier, ok := a.byIssuer[issuer]
	if !ok {
		return httpserver.VerifiedIdentity{}, ErrInvalidToken
	}
	return verifier.Authenticate(ctx, raw)
}

// issuerClaims is the minimal claim set read for routing. Only "iss" is used.
type issuerClaims struct {
	Issuer string `json:"iss"`
}

// peekIssuer decodes the JWT payload segment and reads its "iss" claim WITHOUT
// verifying the signature. The result is used solely to select a verifier; the
// selected verifier re-parses and fully verifies the token, so an attacker
// cannot gain acceptance by controlling the issuer claim here.
func peekIssuer(raw string) (string, bool) {
	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		return "", false
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return "", false
	}
	var claims issuerClaims
	if json.Unmarshal(payload, &claims) != nil {
		return "", false
	}
	if strings.TrimSpace(claims.Issuer) == "" {
		return "", false
	}
	return claims.Issuer, true
}
