package ente

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"

	"github.com/anandhakrishnanaji/ente-mcp/internal/crypto"

	"github.com/kong/go-srp"
)

// Wire types: cli/internal/api/login_type.go.
type srpAttributes struct {
	SRPUserID         string `json:"srpUserID"`
	SRPSalt           string `json:"srpSalt"`
	MemLimit          int    `json:"memLimit"`
	OpsLimit          int    `json:"opsLimit"`
	KekSalt           string `json:"kekSalt"`
	IsEmailMFAEnabled bool   `json:"isEmailMFAEnabled"`
}

type keyAttributes struct {
	KEKSalt                  string `json:"kekSalt"`
	EncryptedKey             string `json:"encryptedKey"`
	KeyDecryptionNonce       string `json:"keyDecryptionNonce"`
	PublicKey                string `json:"publicKey"`
	EncryptedSecretKey       string `json:"encryptedSecretKey"`
	SecretKeyDecryptionNonce string `json:"secretKeyDecryptionNonce"`
	MemLimit                 int    `json:"memLimit"`
	OpsLimit                 int    `json:"opsLimit"`
}

type authResponse struct {
	ID                 int64          `json:"id"`
	KeyAttributes      *keyAttributes `json:"keyAttributes"`
	EncryptedToken     string         `json:"encryptedToken"`
	AccountsURL        string         `json:"accountsUrl"`
	TwoFactorSessionID string         `json:"twoFactorSessionID"`
	PasskeySessionID   string         `json:"passkeySessionID"`
}

// Prompts supplies interactive input. Nothing returned here is ever logged.
type Prompts struct {
	Password func() (string, error)
	Code     func(label string) (string, error) // email OTP / TOTP
	Wait     func(msg string) error             // passkey: show msg, wait for the user
}

// Session holds decrypted account keys in memory only.
type Session struct {
	UserID    int64
	MasterKey []byte
	SecretKey []byte
	PublicKey []byte
}

// Login ports cli/pkg/account.go:21 AddAccount + cli/pkg/sign_in.go.
func (c *Client) Login(ctx context.Context, email string, p Prompts) (*Session, error) {
	var attrs struct {
		A *srpAttributes `json:"attributes"`
	}
	err := c.call(ctx, "GET", "/users/srp/attributes", url.Values{"email": {email}}, nil, &attrs)
	noSRP := isStatus(err, 404) // CLI: 404 → email verification
	if err != nil && !noSRP {
		return nil, err
	}

	var resp *authResponse
	var kek []byte
	if noSRP || attrs.A.IsEmailMFAEnabled {
		resp, err = c.emailOTP(ctx, email, p)
	} else {
		resp, kek, err = c.srpLogin(ctx, attrs.A, p)
	}
	if err != nil {
		return nil, err
	}
	if resp.TwoFactorSessionID != "" {
		code, err := p.Code("TOTP code")
		if err != nil {
			return nil, err
		}
		sid := resp.TwoFactorSessionID
		resp = &authResponse{}
		if err := c.call(ctx, "POST", "/users/two-factor/verify", nil,
			map[string]any{"sessionID": sid, "code": code}, resp); err != nil {
			return nil, err
		}
	}
	if resp.PasskeySessionID != "" {
		if resp.AccountsURL == "" {
			return nil, errors.New("accountsUrl is required when passkeySessionID is present")
		}
		u := fmt.Sprintf("%s/passkeys/verify?passkeySessionID=%s&redirect=ente-cli://passkey&clientPackage=%s",
			resp.AccountsURL, resp.PasskeySessionID, clientPkg)
		if err := p.Wait("Open this URL to verify your passkey, then press Enter:\n" + u); err != nil {
			return nil, err
		}
		sid := resp.PasskeySessionID
		resp = &authResponse{}
		if err := c.call(ctx, "GET", "/users/two-factor/passkeys/get-token", url.Values{"sessionID": {sid}}, nil, resp); err != nil {
			return nil, err
		}
	}
	if resp.EncryptedToken == "" || resp.KeyAttributes == nil {
		return nil, errors.New("missing key attributes or token (create the account in an Ente app first)")
	}
	return c.decryptSecrets(resp, kek, p)
}

// srpLogin ports cli/pkg/sign_in.go:17 signInViaPassword.
func (c *Client) srpLogin(ctx context.Context, a *srpAttributes, p Prompts) (*authResponse, []byte, error) {
	password, err := p.Password()
	if err != nil {
		return nil, nil, err
	}
	kek, err := crypto.DeriveArgonKey(password, a.KekSalt, a.MemLimit, a.OpsLimit)
	if err != nil {
		return nil, nil, err
	}
	loginKey := crypto.DeriveLoginKey(kek)
	salt, err := base64.StdEncoding.DecodeString(a.SRPSalt)
	if err != nil {
		return nil, nil, fmt.Errorf("bad srpSalt: %w", err)
	}
	cl := srp.NewClient(srp.GetParams(4096), salt, []byte(a.SRPUserID), loginKey, srp.GenKey())

	var sess struct {
		SessionID string `json:"sessionID"`
		SRPB      string `json:"srpB"`
	}
	if err := c.call(ctx, "POST", "/users/srp/create-session", nil,
		map[string]any{"srpUserID": a.SRPUserID, "srpA": base64.StdEncoding.EncodeToString(cl.ComputeA())}, &sess); err != nil {
		return nil, nil, err
	}
	b, err := base64.StdEncoding.DecodeString(sess.SRPB)
	if err != nil {
		return nil, nil, fmt.Errorf("bad srpB: %w", err)
	}
	cl.SetB(b)
	var resp authResponse
	if err := c.call(ctx, "POST", "/users/srp/verify-session", nil, map[string]any{
		"srpUserID": a.SRPUserID, "sessionID": sess.SessionID,
		"srpM1": base64.StdEncoding.EncodeToString(cl.ComputeM1()),
	}, &resp); err != nil {
		if isStatus(err, 401) {
			return nil, nil, errors.New("wrong password")
		}
		return nil, nil, err
	}
	return &resp, kek, nil
}

// emailOTP ports cli/pkg/sign_in.go:165 validateEmail.
func (c *Client) emailOTP(ctx context.Context, email string, p Prompts) (*authResponse, error) {
	if err := c.call(ctx, "POST", "/users/ott", nil, map[string]any{"email": email, "purpose": "login"}, nil); err != nil {
		return nil, err
	}
	code, err := p.Code("Email OTP")
	if err != nil {
		return nil, err
	}
	var resp authResponse
	if err := c.call(ctx, "POST", "/users/verify-email", nil, map[string]any{"email": email, "ott": code}, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// decryptSecrets ports cli/pkg/sign_in.go:54 decryptAccSecretInfo and stores the token on c.
func (c *Client) decryptSecrets(r *authResponse, kek []byte, p Prompts) (*Session, error) {
	ka := r.KeyAttributes
	if kek == nil {
		password, err := p.Password()
		if err != nil {
			return nil, err
		}
		if kek, err = crypto.DeriveArgonKey(password, ka.KEKSalt, ka.MemLimit, ka.OpsLimit); err != nil {
			return nil, err
		}
	}
	b64 := base64.StdEncoding.DecodeString
	encKey, err1 := b64(ka.EncryptedKey)
	keyNonce, err2 := b64(ka.KeyDecryptionNonce)
	encSecret, err3 := b64(ka.EncryptedSecretKey)
	secretNonce, err4 := b64(ka.SecretKeyDecryptionNonce)
	pub, err5 := b64(ka.PublicKey)
	encToken, err6 := b64(r.EncryptedToken)
	if err := errors.Join(err1, err2, err3, err4, err5, err6); err != nil {
		return nil, fmt.Errorf("bad key attributes: %w", err)
	}
	master, err := crypto.SecretBoxOpen(encKey, keyNonce, kek)
	if err != nil {
		return nil, errors.New("wrong password (cannot decrypt master key)")
	}
	secret, err := crypto.SecretBoxOpen(encSecret, secretNonce, master)
	if err != nil {
		return nil, errors.New("cannot decrypt secret key")
	}
	token, err := crypto.SealedBoxOpen(encToken, pub, secret)
	if err != nil {
		return nil, errors.New("cannot decrypt auth token")
	}
	// cli/internal/api/client.go:103 ValidateAuthToken
	if len(token) != len("auth-token")+32 || string(token[:10]) != "auth-token" {
		return nil, errors.New("invalid login token")
	}
	c.token = base64.URLEncoding.EncodeToString(token)
	return &Session{UserID: r.ID, MasterKey: master, SecretKey: secret, PublicKey: pub}, nil
}
