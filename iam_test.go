package voice

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	"github.com/golang-jwt/jwt/v5"
	"hanzo.ai/authz"
)

func b64u(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func TestGateEnforcesPurePQMLDSA65ByDefault(t *testing.T) {
	pqPub, pqPriv, err := mldsa65.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("mldsa65.GenerateKey: %v", err)
	}
	rsaPriv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("rsa.GenerateKey: %v", err)
	}
	ecPriv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("ecdsa.GenerateKey: %v", err)
	}

	jwksDoc := map[string]any{
		"keys": []map[string]any{
			{
				"kty": "MLDSA",
				"alg": authz.AlgMLDSA65,
				"kid": "k-pq",
				"use": "sig",
				"x":   b64u(pqPub.Bytes()),
			},
			{
				"kty": "RSA",
				"alg": "RS256",
				"kid": "k-rsa",
				"use": "sig",
				"n":   b64u(rsaPriv.N.Bytes()),
				"e":   b64u(big.NewInt(int64(rsaPriv.E)).Bytes()),
			},
			{
				"kty": "EC",
				"crv": "P-256",
				"alg": "ES256",
				"kid": "k-ec",
				"use": "sig",
				"x":   b64u(ecPriv.X.FillBytes(make([]byte, 32))),
				"y":   b64u(ecPriv.Y.FillBytes(make([]byte, 32))),
			},
		},
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(jwksDoc)
	}))
	t.Cleanup(srv.Close)

	const issuer = "https://hanzo.id"
	mint := func(method jwt.SigningMethod, kid string, key any) string {
		t.Helper()
		claims := &authz.Claims{
			Owner: "acme",
			Name:  "Alice",
			Orgs:  []authz.Membership{{Org: "acme", Role: authz.Member}},
		}
		claims.Issuer = issuer
		claims.Subject = "user-alice"
		claims.ExpiresAt = jwt.NewNumericDate(time.Now().Add(time.Hour))
		tok := jwt.NewWithClaims(method, claims)
		tok.Header["kid"] = kid
		signed, err := tok.SignedString(key)
		if err != nil {
			t.Fatalf("sign %s: %v", method.Alg(), err)
		}
		return signed
	}

	pqTok := mint(authz.SigningMethodMLDSA65, "k-pq", pqPriv)
	rsaTok := mint(jwt.SigningMethodRS256, "k-rsa", rsaPriv)
	ecTok := mint(jwt.SigningMethodES256, "k-ec", ecPriv)

	// Default gate verifies MLDSA65 and rejects RS256 / ES256 fail-closed.
	strictGate := NewGate(srv.URL, []string{issuer}, nil)
	who, err := strictGate.Read("Bearer "+pqTok, "")
	if err != nil {
		t.Fatalf("default gate rejected MLDSA65 token: %v", err)
	}
	if who.User != "user-alice" || who.Org != "acme" || who.Name != "Alice" {
		t.Fatalf("unexpected Who: %+v", who)
	}
	if _, err := strictGate.Read("Bearer "+rsaTok, ""); err == nil {
		t.Fatal("default gate accepted legacy RS256 token; expected fail-closed rejection")
	}
	if _, err := strictGate.Read("Bearer "+ecTok, ""); err == nil {
		t.Fatal("default gate accepted legacy ES256 token; expected fail-closed rejection")
	}

	// Explicit typed opt-out admits legacy classical tokens during migration.
	legacyGate := NewGate(srv.URL, []string{issuer}, nil, authz.WithLegacyClassicalCrypto())
	if _, err := legacyGate.Read("Bearer "+pqTok, ""); err != nil {
		t.Fatalf("legacy opt-out gate rejected MLDSA65 token: %v", err)
	}
	if _, err := legacyGate.Read("Bearer "+rsaTok, ""); err != nil {
		t.Fatalf("legacy opt-out gate rejected RS256 token: %v", err)
	}
	if _, err := legacyGate.Read("Bearer "+ecTok, ""); err != nil {
		t.Fatalf("legacy opt-out gate rejected ES256 token: %v", err)
	}
}
