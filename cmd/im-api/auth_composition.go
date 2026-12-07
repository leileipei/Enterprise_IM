package main

import (
	"errors"

	"github.com/leileipei/Enterprise_IM/internal/compositeauth"
	"github.com/leileipei/Enterprise_IM/internal/httpserver"
)

// buildAuthenticator selects the httpserver.Authenticator for a deployment from
// which identity providers are enabled:
//
//   - both OIDC and local on: a composite that routes each token by issuer
//     (their issuers must differ, and both concrete authenticators must be set);
//   - only OIDC on: the OIDC authenticator;
//   - only local on: the local authenticator;
//   - both off: nil, meaning no authenticated surface is assembled.
//
// oidcAuth and localAuth are the provider authenticators as interfaces; pass an
// untyped nil for a disabled provider so the nil checks below see nil (a typed
// nil pointer would not). A mismatch between the enabled flags and the supplied
// authenticators is rejected rather than silently mis-wired.
func buildAuthenticator(oidcEnabled, localEnabled bool, oidcIssuer string, oidcAuth httpserver.Authenticator, localIssuer string, localAuth httpserver.Authenticator) (httpserver.Authenticator, error) {
	switch {
	case oidcEnabled && localEnabled:
		if oidcIssuer == "" || localIssuer == "" {
			return nil, errors.New("oidc and local issuers are required when both providers are enabled")
		}
		if oidcIssuer == localIssuer {
			return nil, errors.New("oidc and local issuers must differ")
		}
		if oidcAuth == nil || localAuth == nil {
			return nil, errors.New("oidc and local authenticators are required when both providers are enabled")
		}
		return compositeauth.New(
			compositeauth.Member{Issuer: oidcIssuer, Authenticator: oidcAuth},
			compositeauth.Member{Issuer: localIssuer, Authenticator: localAuth},
		)
	case oidcEnabled:
		if oidcAuth == nil {
			return nil, errors.New("oidc authenticator is required when oidc is enabled")
		}
		return oidcAuth, nil
	case localEnabled:
		if localAuth == nil {
			return nil, errors.New("local authenticator is required when local auth is enabled")
		}
		return localAuth, nil
	default:
		return nil, nil
	}
}
