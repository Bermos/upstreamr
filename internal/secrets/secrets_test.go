package secrets

import (
	"bytes"
	"testing"
)

func TestRoundTrip(t *testing.T) {
	dir := t.TempDir()
	b, created, err := LoadOrCreate("", dir)
	if err != nil || !created {
		t.Fatalf("create: %v %v", created, err)
	}
	ct, err := b.Seal([]byte("gho_secret"))
	if err != nil {
		t.Fatal(err)
	}
	b2, created, err := LoadOrCreate("", dir)
	if err != nil || created {
		t.Fatalf("reload: %v %v", created, err)
	}
	pt, err := b2.Open(ct)
	if err != nil || !bytes.Equal(pt, []byte("gho_secret")) {
		t.Fatalf("open: %q %v", pt, err)
	}
	ct[len(ct)-1] ^= 1
	if _, err := b2.Open(ct); err == nil {
		t.Fatal("tampered ciphertext must fail")
	}
}

func TestHash(t *testing.T) {
	tok := RandomToken("upr_")
	if len(tok) < 40 || Hash(tok) == Hash(tok+"x") {
		t.Fatal("token/hash")
	}
}
