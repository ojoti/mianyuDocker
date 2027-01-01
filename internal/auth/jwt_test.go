package auth

import (
	"testing"
	"time"
)

func TestIssueAndVerify(t *testing.T) {
	service := NewTokenService("01234567890123456789012345678901")
	now := time.Unix(1_700_000_000, 0)
	token, _, err := service.Issue("client", "tenant", "project", []string{"environment:read"}, now)
	if err != nil {
		t.Fatal(err)
	}
	claims, err := service.Verify(token, now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if claims.Subject != "client" || !claims.HasScope("environment:read") {
		t.Fatalf("unexpected claims: %#v", claims)
	}
}

func TestExpiredToken(t *testing.T) {
	service := NewTokenService("01234567890123456789012345678901")
	now := time.Unix(1_700_000_000, 0)
	token, _, err := service.Issue("client", "tenant", "project", []string{"environment:read"}, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.Verify(token, now.Add(2*time.Hour)); err == nil {
		t.Fatal("expired token accepted")
	}
}
