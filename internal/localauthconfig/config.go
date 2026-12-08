// Package localauthconfig loads the configuration for the system-owned local
// identity provider: the token issuer/audience/lifetime, the signing key, and
// the login rate limit. It is the deployment-facing half of local
// authentication; the pure token primitives live in internal/localauthtoken
// and the credential checks in internal/localauth.
//
// The package is fail-closed by construction: local authentication is off
// unless IM_LOCAL_AUTH_ENABLED is explicitly "true", and when on it refuses to
// start unless every required value is present and well-formed. A configuration
// error is returned to the caller (which turns it into a startup failure) rather
// than silently disabling the feature.
package localauthconfig

import (
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Defaults applied when the corresponding optional variable is unset. They are
// deliberately conservative; the security-critical values (issuer, audience,
// key id, key path) have no default and must be provided explicitly.
const (
	DefaultTokenTTL           = time.Hour
	DefaultLoginRatePerSecond = 10.0
	DefaultLoginBurst         = 20
)

const (
	maxTokenTTL = 24 * time.Hour
)

// Config is a fully parsed, validated local authentication configuration. The
// zero value is disabled.
type Config struct {
	Enabled bool

	// Issuer and Audience are the RS256 token issuer and audience. They are
	// operator-provided and enforced on verification; they must not collide with
	// an external OIDC issuer when both providers run together.
	Issuer   string
	Audience string

	// TTL is the access-token lifetime.
	TTL time.Duration

	// KeyID identifies the signing key in the token header (the "kid"), and
	// PrivateKeyPath is the absolute path to the PEM-encoded private key used to
	// sign local tokens. The key is read from disk, never from the environment,
	// so it stays out of process listings and crash dumps.
	KeyID          string
	PrivateKeyPath string

	// LoginRatePerSecond and LoginBurst bound the aggregate login rate; they are
	// handed to the login endpoint's token-bucket limiter.
	LoginRatePerSecond float64
	LoginBurst         int
}

// ConfigFromEnv parses and validates the IM_LOCAL_AUTH_* environment. An unset
// or "false" flag yields a disabled Config with no error. Any other value, or a
// malformed or incomplete enabled configuration, is an error.
func ConfigFromEnv(getenv func(string) string) (Config, error) {
	var c Config
	switch getenv("IM_LOCAL_AUTH_ENABLED") {
	case "", "false":
		return Config{}, nil
	case "true":
	default:
		return Config{}, errors.New("IM_LOCAL_AUTH_ENABLED must be true or false")
	}
	c.Enabled = true

	c.Issuer = getenv("IM_LOCAL_AUTH_ISSUER")
	if strings.TrimSpace(c.Issuer) != c.Issuer || c.Issuer == "" {
		return Config{}, errors.New("IM_LOCAL_AUTH_ISSUER must be a non-blank value without surrounding whitespace")
	}
	c.Audience = getenv("IM_LOCAL_AUTH_AUDIENCE")
	if strings.TrimSpace(c.Audience) != c.Audience || c.Audience == "" {
		return Config{}, errors.New("IM_LOCAL_AUTH_AUDIENCE must be a non-blank value without surrounding whitespace")
	}

	c.TTL = DefaultTokenTTL
	if raw := getenv("IM_LOCAL_AUTH_TOKEN_TTL"); raw != "" {
		ttl, err := time.ParseDuration(raw)
		if err != nil || ttl <= 0 || ttl > maxTokenTTL {
			return Config{}, fmt.Errorf("IM_LOCAL_AUTH_TOKEN_TTL must be a positive duration up to %s", maxTokenTTL)
		}
		c.TTL = ttl
	}

	c.KeyID = getenv("IM_LOCAL_AUTH_KEY_ID")
	if strings.TrimSpace(c.KeyID) != c.KeyID || c.KeyID == "" {
		return Config{}, errors.New("IM_LOCAL_AUTH_KEY_ID must be a non-blank value without surrounding whitespace")
	}
	c.PrivateKeyPath = getenv("IM_LOCAL_AUTH_PRIVATE_KEY_PATH")
	if !filepath.IsAbs(c.PrivateKeyPath) {
		return Config{}, errors.New("IM_LOCAL_AUTH_PRIVATE_KEY_PATH must be an absolute path")
	}

	c.LoginRatePerSecond = DefaultLoginRatePerSecond
	if raw := getenv("IM_LOCAL_AUTH_LOGIN_RATE_PER_SECOND"); raw != "" {
		rate, err := strconv.ParseFloat(raw, 64)
		if err != nil || rate <= 0 || rate > 10000 {
			return Config{}, errors.New("IM_LOCAL_AUTH_LOGIN_RATE_PER_SECOND must be a number from 0 (exclusive) to 10000")
		}
		c.LoginRatePerSecond = rate
	}
	c.LoginBurst = DefaultLoginBurst
	if raw := getenv("IM_LOCAL_AUTH_LOGIN_BURST"); raw != "" {
		burst, err := strconv.Atoi(raw)
		if err != nil || burst <= 0 || burst > 100000 {
			return Config{}, errors.New("IM_LOCAL_AUTH_LOGIN_BURST must be an integer from 1 to 100000")
		}
		c.LoginBurst = burst
	}

	return c, nil
}

// Validate re-checks an already-parsed Config (for callers that build one in
// code rather than from the environment). It mirrors ConfigFromEnv's invariants.
func (c Config) Validate() error {
	if !c.Enabled {
		return nil
	}
	if strings.TrimSpace(c.Issuer) != c.Issuer || c.Issuer == "" {
		return errors.New("invalid local token issuer")
	}
	if strings.TrimSpace(c.Audience) != c.Audience || c.Audience == "" {
		return errors.New("invalid local token audience")
	}
	if c.TTL <= 0 || c.TTL > maxTokenTTL {
		return errors.New("invalid local token lifetime")
	}
	if strings.TrimSpace(c.KeyID) != c.KeyID || c.KeyID == "" {
		return errors.New("invalid local key id")
	}
	if !filepath.IsAbs(c.PrivateKeyPath) {
		return errors.New("invalid local private key path")
	}
	if c.LoginRatePerSecond <= 0 || c.LoginBurst <= 0 {
		return errors.New("invalid local login rate limit")
	}
	return nil
}
