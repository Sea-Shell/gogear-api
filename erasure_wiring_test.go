package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// The deleting handlers capture into the registry that newRouter installs
// (ADR-005 D-7). A router without it makes them panic, which the recovery
// middleware answers with 500; a wired router reaches the handler's own
// answer. The user does not exist, so the handler answers 404 after the
// registry lookup and before any write.
func TestNewRouter_InstallsTheErasureEvidenceRegistry(t *testing.T) {
	r, _, cfg := wiredRouter(t)
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.RegisteredClaims{
		Subject:   "424242",
		Audience:  jwt.ClaimStrings{cfg.Auth.JWTAudience},
		ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
	}).SignedString([]byte(cfg.Auth.JWTSecret))
	if err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodDelete, "/api/v1/users/424242/delete", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusNotFound {
		t.Fatalf("DELETE own missing account = %d %s, want 404 from the handler (500 means the registry is not installed)", w.Code, w.Body.String())
	}
}
