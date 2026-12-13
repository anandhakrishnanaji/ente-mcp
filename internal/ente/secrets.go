package ente

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/zalando/go-keyring"
	"golang.org/x/crypto/nacl/secretbox"
)

// The secrets file is sealed (secretbox) under a 32-byte device key kept in
// the OS keyring, like the CLI (cli/pkg/secrets/secret.go). A copied secrets
// file is useless without the keyring. It does not stop malware running as
// you, which can read the keyring too.
const (
	keyringService = "ente-mcp"
	keyringUser    = "device-key"
)

type secretsPlain struct {
	API       string `json:"api"`
	UserID    int64  `json:"userID"`
	MasterKey []byte `json:"masterKey"`
	SecretKey []byte `json:"secretKey"`
	PublicKey []byte `json:"publicKey"`
	Token     string `json:"token"` // base64url, as sent in X-Auth-Token
}

type secretsSealed struct {
	Version int    `json:"v"`
	Nonce   []byte `json:"nonce"`
	Box     []byte `json:"box"`
}

// deviceKey returns the keyring device key, creating it if create is set.
// ENTE_MCP_DEVICE_KEY_FILE replaces the keyring on machines without one
// (keep that file somewhere other than the secrets file).
func deviceKey(create bool) ([]byte, error) {
	if path := os.Getenv("ENTE_MCP_DEVICE_KEY_FILE"); path != "" {
		return deviceKeyFile(path, create)
	}
	s, err := keyring.Get(keyringService, keyringUser)
	if errors.Is(err, keyring.ErrNotFound) && create {
		k := make([]byte, 32)
		rand.Read(k)
		if err := keyring.Set(keyringService, keyringUser, base64.StdEncoding.EncodeToString(k)); err != nil {
			return nil, fmt.Errorf("saving device key to OS keyring: %w (or set ENTE_MCP_DEVICE_KEY_FILE)", err)
		}
		return k, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading device key from OS keyring: %w (log in again, or set ENTE_MCP_DEVICE_KEY_FILE)", err)
	}
	k, err := base64.StdEncoding.DecodeString(s)
	if err != nil || len(k) != 32 {
		return nil, errors.New("device key in OS keyring is invalid; run `ente-mcp login` again")
	}
	return k, nil
}

func deviceKeyFile(path string, create bool) ([]byte, error) {
	if k, err := readPrivate(path); err == nil {
		if len(k) != 32 {
			return nil, fmt.Errorf("%s: device key must be 32 bytes", path)
		}
		return k, nil
	} else if !errors.Is(err, os.ErrNotExist) || !create {
		return nil, err
	}
	k := make([]byte, 32)
	rand.Read(k)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, err
	}
	if _, err := f.Write(k); err != nil {
		f.Close()
		return nil, err
	}
	return k, f.Close()
}

// readPrivate reads a file, refusing one readable by group or others.
func readPrivate(path string) ([]byte, error) {
	st, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if st.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("%s has mode %o; run: chmod 600 %s", path, st.Mode().Perm(), path)
	}
	return os.ReadFile(path)
}

// SaveSecrets seals the session under the device key and writes it with mode 600 (dir 700).
func (c *Client) SaveSecrets(path string, s *Session) error {
	dk, err := deviceKey(true)
	if err != nil {
		return err
	}
	plain, err := json.Marshal(secretsPlain{c.base, s.UserID, s.MasterKey, s.SecretKey, s.PublicKey, c.token})
	if err != nil {
		return err
	}
	var n [24]byte
	var k [32]byte
	rand.Read(n[:])
	copy(k[:], dk)
	b, err := json.Marshal(secretsSealed{2, n[:], secretbox.Seal(nil, plain, &n, &k)})
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	os.Remove(tmp)
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// LoadSecrets opens a secrets file written by SaveSecrets.
func LoadSecrets(path string) (*Client, *Session, error) {
	b, err := readPrivate(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, fmt.Errorf("no secrets at %s: run `ente-mcp login` first", path)
	}
	if err != nil {
		return nil, nil, err
	}
	var sealed secretsSealed
	if err := json.Unmarshal(b, &sealed); err != nil || sealed.Version != 2 || len(sealed.Nonce) != 24 {
		return nil, nil, fmt.Errorf("%s: unreadable or old-format secrets file; run `ente-mcp login` again", path)
	}
	dk, err := deviceKey(false)
	if err != nil {
		return nil, nil, err
	}
	var n [24]byte
	var k [32]byte
	copy(n[:], sealed.Nonce)
	copy(k[:], dk)
	plain, ok := secretbox.Open(nil, sealed.Box, &n, &k)
	if !ok {
		return nil, nil, fmt.Errorf("%s: cannot decrypt with this device key; run `ente-mcp login` again", path)
	}
	var f secretsPlain
	if err := json.Unmarshal(plain, &f); err != nil || f.Token == "" || len(f.SecretKey) != 32 || len(f.PublicKey) != 32 {
		return nil, nil, fmt.Errorf("%s: incomplete secrets; run `ente-mcp login` again", path)
	}
	c := New(f.API)
	c.token = f.Token
	return c, &Session{UserID: f.UserID, MasterKey: f.MasterKey, SecretKey: f.SecretKey, PublicKey: f.PublicKey}, nil
}
