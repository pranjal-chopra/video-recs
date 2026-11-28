package auth

import (
	"testing"
	"time"
)

func TestPasswordHashAndVerify(t *testing.T) {
	h := NewHasher(2)
	enc, err := h.Hash("correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	ok, err := h.Verify("correct horse battery", enc)
	if err != nil || !ok {
		t.Fatalf("expected match, got ok=%v err=%v", ok, err)
	}
	ok, _ = h.Verify("wrong password", enc)
	if ok {
		t.Fatal("wrong password must not verify")
	}
}

func TestAccessTokenRoundTrip(t *testing.T) {
	m := NewTokenManager("0123456789abcdef0123456789abcdef", time.Minute)
	tok, err := m.NewAccessToken("user-1")
	if err != nil {
		t.Fatal(err)
	}
	c, err := m.ParseAccessToken(tok)
	if err != nil || c.UserID != "user-1" || c.JTI == "" {
		t.Fatalf("unexpected claims %+v err=%v", c, err)
	}
	other := NewTokenManager("ffffffffffffffffffffffffffffffff", time.Minute)
	if _, err := other.ParseAccessToken(tok); err == nil {
		t.Fatal("token signed with another secret must be rejected")
	}
	expired := NewTokenManager("0123456789abcdef0123456789abcdef", -time.Minute)
	old, _ := expired.NewAccessToken("user-1")
	if _, err := m.ParseAccessToken(old); err == nil {
		t.Fatal("expired token must be rejected")
	}
}
