package httpserver

import (
	"errors"
	"net/http"
)

// LocalLoginPath is the single public endpoint the local login surface is
// mounted at. It is unauthenticated by design: it is how a client exchanges a
// tenant, employee number, and password for a local access token.
const LocalLoginPath = "/api/v1/auth/local/login"

// HandlerWithLocalLogin mounts the local login endpoint at LocalLoginPath and
// passes every other request through to base. It is assembled only when local
// authentication is explicitly enabled; when it is not assembled the path is
// simply not served (fail-closed). base, login must both be non-nil.
func HandlerWithLocalLogin(base http.Handler, login http.Handler) (http.Handler, error) {
	if base == nil || login == nil {
		return nil, errors.New("base handler and local login handler are required")
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == LocalLoginPath {
			login.ServeHTTP(w, r)
			return
		}
		base.ServeHTTP(w, r)
	}), nil
}
