package httpserver_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/leileipei/Enterprise_IM/internal/httpserver"
)

func TestHandlerWithLocalLoginRejectsNilDependencies(t *testing.T) {
	base := http.NotFoundHandler()
	if _, err := httpserver.HandlerWithLocalLogin(nil, base); err == nil {
		t.Fatal("nil base accepted")
	}
	if _, err := httpserver.HandlerWithLocalLogin(base, nil); err == nil {
		t.Fatal("nil login accepted")
	}
}

func TestHandlerWithLocalLoginRoutesLoginAndPassesThrough(t *testing.T) {
	var servedLogin, servedBase int
	base := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		servedBase++
		w.WriteHeader(http.StatusTeapot)
	})
	login := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		servedLogin++
		w.WriteHeader(http.StatusOK)
	})
	h, err := httpserver.HandlerWithLocalLogin(base, login)
	if err != nil {
		t.Fatal(err)
	}

	// the login path reaches the login handler
	req := httptest.NewRequest(http.MethodPost, httpserver.LocalLoginPath, nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK || servedLogin != 1 || servedBase != 0 {
		t.Fatalf("login path: code=%d login=%d base=%d", w.Code, servedLogin, servedBase)
	}

	// any other path passes through to base
	req = httptest.NewRequest(http.MethodGet, "/api/v1/me", nil)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusTeapot || servedLogin != 1 || servedBase != 1 {
		t.Fatalf("passthrough: code=%d login=%d base=%d", w.Code, servedLogin, servedBase)
	}
}
