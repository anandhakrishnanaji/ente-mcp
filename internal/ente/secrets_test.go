package ente

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSecretsRoundTrip(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("ENTE_MCP_DEVICE_KEY_FILE", filepath.Join(dir, "device.key")) // no keyring in tests
	path := filepath.Join(dir, "cfg", "secrets.json")

	c := New("https://museum.test")
	c.token = "tok"
	s := &Session{UserID: 9, MasterKey: rnd(), SecretKey: rnd(), PublicKey: rnd()}
	if err := c.SaveSecrets(path, s); err != nil {
		t.Fatal(err)
	}

	raw, _ := os.ReadFile(path)
	if bytes.Contains(raw, []byte("museum.test")) || bytes.Contains(raw, []byte(b64(s.MasterKey))) {
		t.Fatal("secrets file is not encrypted")
	}
	if st, _ := os.Stat(path); st.Mode().Perm() != 0o600 {
		t.Fatalf("mode %o", st.Mode().Perm())
	}

	c2, s2, err := LoadSecrets(path)
	if err != nil {
		t.Fatal(err)
	}
	if c2.base != c.base || c2.token != "tok" || s2.UserID != 9 || !bytes.Equal(s2.MasterKey, s.MasterKey) {
		t.Fatal("round trip mismatch")
	}

	// A copied file with a different device key must not open.
	t.Setenv("ENTE_MCP_DEVICE_KEY_FILE", filepath.Join(dir, "other.key"))
	os.WriteFile(filepath.Join(dir, "other.key"), rnd(), 0o600)
	if _, _, err := LoadSecrets(path); err == nil || !strings.Contains(err.Error(), "cannot decrypt") {
		t.Fatalf("want decrypt failure, got %v", err)
	}

	os.Chmod(path, 0o644)
	if _, _, err := LoadSecrets(path); err == nil || !strings.Contains(err.Error(), "mode 644") {
		t.Fatalf("want mode refusal, got %v", err)
	}
}
