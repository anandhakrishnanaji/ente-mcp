package ente

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"testing"

	"github.com/anandhakrishnanaji/ente-mcp/internal/crypto"

	"golang.org/x/crypto/nacl/box"
	"golang.org/x/crypto/nacl/secretbox"
)

var b64 = base64.StdEncoding.EncodeToString

func seal(t *testing.T, msg, key []byte) (ct, nonce string) {
	var n [24]byte
	var k [32]byte
	rand.Read(n[:])
	copy(k[:], key)
	return b64(secretbox.Seal(nil, msg, &n, &k)), b64(n[:])
}

func rnd() []byte { b := make([]byte, 32); rand.Read(b); return b }

// Encrypts a fake account the way Ente clients do and checks our decrypt chain:
// account secrets → owned + shared collection key → name → file key → metadata → thumbnail.
func TestKeyChain(t *testing.T) {
	kek, master := rnd(), rnd()
	pub, priv, _ := box.GenerateKey(rand.Reader)

	encMaster, masterNonce := seal(t, master, kek)
	encSecret, secretNonce := seal(t, priv[:], master)
	token := append([]byte("auth-token"), rnd()...)
	encToken, _ := box.SealAnonymous(nil, token, pub, rand.Reader)

	c := New("http://unused")
	sess, err := c.decryptSecrets(&authResponse{ID: 7, EncryptedToken: b64(encToken), KeyAttributes: &keyAttributes{
		EncryptedKey: encMaster, KeyDecryptionNonce: masterNonce, PublicKey: b64(pub[:]),
		EncryptedSecretKey: encSecret, SecretKeyDecryptionNonce: secretNonce,
	}}, kek, Prompts{})
	if err != nil {
		t.Fatal(err)
	}
	if c.token != base64.URLEncoding.EncodeToString(token) {
		t.Fatal("token not set as base64url")
	}

	// owned collection
	collKey := rnd()
	ek, en := seal(t, collKey, master)
	name, nn := seal(t, []byte("Holiday"), collKey)
	owned := Collection{ID: 1, EncryptedKey: ek, KeyDecryptionNonce: en, EncryptedName: name, NameDecryptionNonce: nn}
	owned.Owner.ID = 7
	if k, err := sess.CollectionKey(owned); err != nil || !bytes.Equal(k, collKey) {
		t.Fatalf("owned key: %v", err)
	}
	if n, err := CollectionName(owned, collKey); err != nil || n != "Holiday" {
		t.Fatalf("name: %q %v", n, err)
	}

	// shared collection (sealed to our public key, no nonce)
	sharedKey := rnd()
	sk, _ := box.SealAnonymous(nil, sharedKey, pub, rand.Reader)
	shared := Collection{ID: 2, EncryptedKey: b64(sk)}
	shared.Owner.ID = 99
	if k, err := sess.CollectionKey(shared); err != nil || !bytes.Equal(k, sharedKey) {
		t.Fatalf("shared key: %v", err)
	}

	// file key, metadata, pub magic metadata, thumbnail
	fileKey := rnd()
	fk, fn := seal(t, fileKey, sharedKey)
	metaCT, metaHdr, _ := crypto.EncryptChaCha20poly1305([]byte(`{"title":"a.jpg","creationTime":1700000000000000,"fileType":0}`), fileKey)
	pubCT, pubHdr, _ := crypto.EncryptChaCha20poly1305([]byte(`{"editedTime":1800000000000000}`), fileKey)
	thumb := []byte("\xff\xd8\xff fake jpeg")
	thumbCT, thumbHdr, _ := crypto.EncryptChaCha20poly1305(thumb, fileKey)
	f := File{ID: 5, EncryptedKey: fk, KeyDecryptionNonce: fn,
		Metadata:         Attr{EncryptedData: b64(metaCT), DecryptionHeader: b64(metaHdr)},
		PubMagicMetadata: &Magic{Data: b64(pubCT), Header: b64(pubHdr)},
		Thumbnail:        Attr{DecryptionHeader: b64(thumbHdr)}}

	k, err := FileKey(f, sharedKey)
	if err != nil || !bytes.Equal(k, fileKey) {
		t.Fatalf("file key: %v", err)
	}
	meta, pubm, err := Metadata(f, k)
	if err != nil || meta["title"] != "a.jpg" {
		t.Fatalf("metadata: %v", err)
	}
	if CreationTime(meta, pubm) != 1800000000000000 || CreationTime(meta, nil) != 1700000000000000 {
		t.Fatal("creation time / editedTime override wrong")
	}
	got, err := DecryptThumbnail(f, k, thumbCT)
	if err != nil || !bytes.Equal(got, thumb) {
		t.Fatalf("thumbnail: %v", err)
	}
	if _, err := FileKey(f, collKey); err == nil {
		t.Fatal("wrong collection key must fail")
	}
}
