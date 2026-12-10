// Package localauthtoken issues and verifies locally managed access tokens for
// system-owned accounts. It is the token layer of the local identity provider:
// Signer mints an RS256 JWT from a successful local authentication
// (localauth.AuthenticatedIdentity), and Authenticator verifies such a token and
// maps it to the httpserver identity the protected-route middleware consumes.
//
// Tokens are wired into the running server: cmd/im-api composes the local and
// OIDC authenticators, and the local login endpoint calls localauth.Login and
// then Signer.Issue.
//
// Verification here is stateless — signature, issuer, audience, and time claims
// — and deliberately does not query the database. The account lifecycle
// re-check happens one level down, at authorization: the management surface
// resolves its grant through access.Service.resolve, and the self-context route
// through policystore.Service.GetSelfContext, both of which require tenant,
// user, membership, organization and legal entity to be 'active' inside the
// request transaction. A frozen or departed account therefore loses access on
// its next request even though its outstanding token still verifies, and
// restoring the account restores access without re-issuing a token. Keeping the
// check inside the transaction rather than in the authenticator is what lets it
// observe a membership or grant that ends while the request waits.
//
// admin_realdb_lifecycle_test.go gates all of this at runtime. Do not read the
// stateless verification above as "a frozen account keeps working".
//
// Local and OIDC tokens are kept distinct by issuer: each Authenticator enforces
// its own configured issuer, so a token minted for one provider is rejected by
// the other. RS256 with a per-key id (kid) is used so keys can be rotated; the
// Authenticator holds a key ring keyed by kid.
package localauthtoken

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/leileipei/Enterprise_IM/internal/httpserver"
	"github.com/leileipei/Enterprise_IM/internal/localauth"
)

// ErrInvalidToken reports a token that must not be accepted: malformed,
// badly signed, wrong issuer or audience, expired, missing claims, or signed
// with a key outside the configured ring. It carries no adapter detail so it is
// safe to surface to a client as an authentication failure.
var ErrInvalidToken = errors.New("invalid local access token")

// maxTokenBytes bounds an incoming token before any parsing, mirroring the
// limit the bearer middleware and the OIDC adapter already apply.
const maxTokenBytes = 8192

// Config configures token issuance and verification. Issuer and Audience are
// operator-provided and are enforced on verification, never read from a token
// as trusted; TTL is the access-token lifetime. Now is injectable for
// deterministic issuance tests and defaults to UTC wall time.
type Config struct {
	Issuer   string
	Audience string
	TTL      time.Duration
	Now      func() time.Time
}

func (c Config) validate() error {
	if strings.TrimSpace(c.Issuer) != c.Issuer || c.Issuer == "" {
		return errors.New("invalid token issuer")
	}
	if strings.TrimSpace(c.Audience) != c.Audience || c.Audience == "" {
		return errors.New("invalid token audience")
	}
	if c.TTL <= 0 {
		return errors.New("invalid token lifetime")
	}
	return nil
}

func (c Config) currentTime() time.Time {
	if c.Now != nil {
		return c.Now().UTC()
	}
	return time.Now().UTC()
}

// localClaims is the local access-token claim set. Subject carries the user id
// and TenantID a custom claim; both are UUIDs the protected-route middleware
// re-validates. ExpiresAt/IssuedAt/ID come from RegisteredClaims.
type localClaims struct {
	jwt.RegisteredClaims
	TenantID string `json:"tenant_id"`
}

// Signer mints locally managed access tokens. It holds one RS256 private key
// identified by a non-empty kid; key rotation is expressed by issuing with a new
// key while verifiers temporarily trust both kids.
type Signer struct {
	config Config
	key    *rsa.PrivateKey
	kid    string
}

// NewSigner validates the configuration and key material. It fails closed: an
// empty kid, a nil key, or an invalid Config is a construction error, not a
// runtime fallback.
func NewSigner(config Config, key *rsa.PrivateKey, kid string) (*Signer, error) {
	if err := config.validate(); err != nil {
		return nil, err
	}
	if key == nil {
		return nil, errors.New("signing key is required")
	}
	if strings.TrimSpace(kid) != kid || kid == "" {
		return nil, errors.New("invalid key id")
	}
	return &Signer{config: config, key: key, kid: kid}, nil
}

// Issue mints a signed RS256 access token for an authenticated local identity
// and returns the compact token together with its expiry. The token carries the
// configured issuer and audience, the user id as subject, the tenant id as a
// custom claim, a random jti, and an issued-at/expiry pair derived from the
// configured lifetime. It never embeds the password or any credential material.
func (s *Signer) Issue(ctx context.Context, identity localauth.AuthenticatedIdentity) (string, time.Time, error) {
	if identity.TenantID == "" || identity.UserID == "" {
		return "", time.Time{}, ErrInvalidToken
	}
	jti, err := randomID()
	if err != nil {
		return "", time.Time{}, err
	}
	// JWT time claims are second-precision (NumericDate). Truncating the issuance
	// instant to a second keeps the returned expiry exactly equal to what the
	// token encodes, so a caller reporting expires_in matches the token.
	now := s.config.currentTime().Truncate(time.Second)
	expiresAt := now.Add(s.config.TTL)
	claims := localClaims{
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    s.config.Issuer,
			Subject:   identity.UserID,
			Audience:  jwt.ClaimStrings{s.config.Audience},
			ExpiresAt: jwt.NewNumericDate(expiresAt),
			IssuedAt:  jwt.NewNumericDate(now),
			ID:        jti,
		},
		TenantID: identity.TenantID,
	}
	token := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
	token.Header["kid"] = s.kid
	token.Header["typ"] = "JWT"
	signed, err := token.SignedString(s.key)
	if err != nil {
		return "", time.Time{}, err
	}
	return signed, expiresAt, nil
}

// Authenticator verifies locally managed access tokens and maps them to the
// httpserver identity. It holds a key ring keyed by kid so keys can be rotated;
// a token whose kid is absent from the ring is rejected. Verification is
// stateless and enforces RS256 only, the configured issuer and audience, a
// required expiry and issued-at, and a non-empty subject.
type Authenticator struct {
	config Config
	keys   map[string]*rsa.PublicKey
}

// NewAuthenticator validates the configuration and key ring. It fails closed on
// an empty ring, a nil key, or an empty kid.
func NewAuthenticator(config Config, keys map[string]*rsa.PublicKey) (*Authenticator, error) {
	if err := config.validate(); err != nil {
		return nil, err
	}
	if len(keys) == 0 {
		return nil, errors.New("verification keys are required")
	}
	ring := make(map[string]*rsa.PublicKey, len(keys))
	for kid, key := range keys {
		if strings.TrimSpace(kid) != kid || kid == "" {
			return nil, errors.New("invalid key id")
		}
		if key == nil {
			return nil, errors.New("verification key is required")
		}
		ring[kid] = key
	}
	return &Authenticator{config: config, keys: ring}, nil
}

// Authenticate implements httpserver.Authenticator. It accepts only a locally
// issued RS256 token whose issuer and audience match the configuration and
// whose kid resolves in the key ring; on success it maps the claims to a
// VerifiedIdentity. Every rejection is ErrInvalidToken, which the bearer
// middleware renders as 401.
func (a *Authenticator) Authenticate(ctx context.Context, raw string) (httpserver.VerifiedIdentity, error) {
	if a == nil || raw == "" || len(raw) > maxTokenBytes {
		return httpserver.VerifiedIdentity{}, ErrInvalidToken
	}
	claims := &localClaims{}
	token, err := jwt.ParseWithClaims(raw, claims, func(token *jwt.Token) (any, error) {
		if _, ok := token.Method.(*jwt.SigningMethodRSA); !ok {
			return nil, ErrInvalidToken
		}
		kid, ok := token.Header["kid"].(string)
		if !ok || kid == "" {
			return nil, ErrInvalidToken
		}
		key, ok := a.keys[kid]
		if !ok {
			return nil, ErrInvalidToken
		}
		return key, nil
	},
		jwt.WithValidMethods([]string{jwt.SigningMethodRS256.Alg()}),
		jwt.WithIssuer(a.config.Issuer),
		jwt.WithAudience(a.config.Audience),
		jwt.WithExpirationRequired(),
		jwt.WithIssuedAt(),
	)
	if err != nil {
		return httpserver.VerifiedIdentity{}, ErrInvalidToken
	}
	if token == nil || !token.Valid || claims.Subject == "" {
		return httpserver.VerifiedIdentity{}, ErrInvalidToken
	}
	return httpserver.VerifiedIdentity{
		TenantID:  claims.TenantID,
		UserID:    claims.Subject,
		ExpiresAt: claims.ExpiresAt.Time.UTC(),
		Issuer:    a.config.Issuer,
		Subject:   claims.Subject,
	}, nil
}

func randomID() (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate token id: %w", err)
	}
	return hex.EncodeToString(buf), nil
}
