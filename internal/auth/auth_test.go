package auth

import "testing"

func TestPasswordHashAndVerify(t *testing.T) {
	pw := "Str0ng!Passw0rd"
	hash, err := HashPassword(pw)
	if err != nil {
		t.Fatalf("hash: %v", err)
	}
	if !VerifyPassword(pw, hash) {
		t.Fatal("expected valid password to verify")
	}
	if VerifyPassword("WrongPassword", hash) {
		t.Fatal("expected wrong password to fail verification")
	}
}

func TestJWTRoundTrip(t *testing.T) {
	mgr := NewManager("test-secret", 24)
	tok, err := mgr.IssueToken("11111111-1111-4111-8111-111111111111", "CANDIDATE", "CAND-ABCDEF")
	if err != nil {
		t.Fatalf("issue: %v", err)
	}
	claims, err := mgr.ParseToken(tok)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if claims.Subject != "11111111-1111-4111-8111-111111111111" || claims.Role != "CANDIDATE" || claims.PublicHandle != "CAND-ABCDEF" {
		t.Fatalf("unexpected claims: %+v", claims)
	}

	other := NewManager("wrong-secret", 24)
	if _, err := other.ParseToken(tok); err == nil {
		t.Fatal("expected verification failure with wrong secret")
	}
}
