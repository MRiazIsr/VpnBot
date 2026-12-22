package service

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"testing"

	"golang.org/x/crypto/ssh"
)

func testHostKeyLine(t *testing.T) (ssh.PublicKey, string) {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	return key, string(bytes.TrimSpace(ssh.MarshalAuthorizedKey(key)))
}

// Без закреплённого ключа vpnbot принимал любой сервер за RuVDS и отдавал
// ему конфиг с ключами Reality и UUID всех пользователей.
func TestRuVDSHostKey_MissingIsRejected(t *testing.T) {
	t.Setenv("RUVDS_HOST_KEY", "")
	if key, err := ruvdsHostKey(); err == nil {
		t.Fatalf("empty RUVDS_HOST_KEY must be an error, got key %v", key)
	}
}

func TestRuVDSHostKey_GarbageIsRejected(t *testing.T) {
	t.Setenv("RUVDS_HOST_KEY", "ssh-ed25519 not-base64")
	if _, err := ruvdsHostKey(); err == nil {
		t.Fatal("unparsable RUVDS_HOST_KEY must be an error")
	}
}

func TestRuVDSHostKey_ReturnsPinnedKey(t *testing.T) {
	want, line := testHostKeyLine(t)
	t.Setenv("RUVDS_HOST_KEY", "  "+line+" ruvds-comment \n")
	got, err := ruvdsHostKey()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got.Marshal(), want.Marshal()) {
		t.Fatal("parsed key differs from the configured one")
	}
}
