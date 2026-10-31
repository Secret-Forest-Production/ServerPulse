package auth

import (
	"strings"
	"testing"
	"time"
)

func TestNewTokenAndVerify(t *testing.T) {
	tok, err := NewToken()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(tok, TokenPrefix) || len(tok) < 40 {
		t.Fatalf("unexpected token %q", tok)
	}
	other, _ := NewToken()
	if tok == other {
		t.Fatal("tokens should be random")
	}

	cluster, _ := NewToken()
	v, err := NewVerifier([]TokenConfig{{Name: "laptop", SHA256: Hash(tok), Scope: "read"}}, Hash(cluster))
	if err != nil {
		t.Fatal(err)
	}
	if id, ok := v.Verify(tok); !ok || id.Name != "laptop" || id.Scope != ScopeRead {
		t.Fatalf("verify = %+v, %v", id, ok)
	}
	if id, ok := v.Verify(cluster); !ok || !id.Cluster || id.Scope != ScopeAdmin {
		t.Fatalf("cluster verify = %+v, %v", id, ok)
	}
	if _, ok := v.Verify(other); ok {
		t.Fatal("unknown token accepted")
	}
}

func TestNewVerifierRejectsBadConfig(t *testing.T) {
	if _, err := NewVerifier([]TokenConfig{{Name: "a", SHA256: "xyz", Scope: "read"}}, ""); err == nil {
		t.Error("expected invalid hash error")
	}
	if _, err := NewVerifier([]TokenConfig{{Name: "a", SHA256: Hash("x"), Scope: "root"}}, ""); err == nil {
		t.Error("expected invalid scope error")
	}
}

func TestLimiter(t *testing.T) {
	now := time.Unix(0, 0)
	l := NewLimiter(3, time.Minute, 5*time.Minute)
	l.now = func() time.Time { return now }

	l.Fail("a")
	l.Fail("a")
	if l.Blocked("a") {
		t.Fatal("blocked too early")
	}
	l.Fail("a")
	if !l.Blocked("a") || l.Blocked("b") {
		t.Fatal("expected only a to be blocked")
	}
	now = now.Add(5*time.Minute + time.Second)
	if l.Blocked("a") {
		t.Fatal("block should expire")
	}

	// Failures outside the window do not accumulate.
	l.Fail("c")
	l.Fail("c")
	now = now.Add(2 * time.Minute)
	l.Fail("c")
	if l.Blocked("c") {
		t.Fatal("old failures should have expired")
	}
}
