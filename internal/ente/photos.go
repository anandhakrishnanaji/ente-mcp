package ente

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"strconv"

	"github.com/anandhakrishnanaji/ente-mcp/internal/crypto"
)

// Wire types: cli/internal/api/collection_type.go, file_type.go.
type Collection struct {
	ID    int64 `json:"id"`
	Owner struct {
		ID int64 `json:"id"`
	} `json:"owner"`
	EncryptedKey        string `json:"encryptedKey"`
	KeyDecryptionNonce  string `json:"keyDecryptionNonce"`
	Name                string `json:"name"`
	EncryptedName       string `json:"encryptedName"`
	NameDecryptionNonce string `json:"nameDecryptionNonce"`
	Type                string `json:"type"`
	UpdationTime        int64  `json:"updationTime"`
	IsDeleted           bool   `json:"isDeleted"`
	MagicMetadata       *Magic `json:"magicMetadata"`
}

// CollectionHidden reports Ente's "hidden" state: private magic metadata
// visibility == 2 (cli/pkg/model/remote.go:50 IsHidden, cli/pkg/mapper/photo.go:42).
func CollectionHidden(col Collection, key []byte) (bool, error) {
	if col.MagicMetadata == nil {
		return false, nil
	}
	m, err := decryptJSON(col.MagicMetadata.Data, col.MagicMetadata.Header, key)
	if err != nil {
		return false, fmt.Errorf("collection %d: magic metadata decrypt failed", col.ID)
	}
	v, _ := m["visibility"].(float64)
	return v == 2, nil
}

type Attr struct {
	EncryptedData    string `json:"encryptedData"`
	DecryptionHeader string `json:"decryptionHeader"`
}

type Magic struct {
	Data   string `json:"data"`
	Header string `json:"header"`
}

type File struct {
	ID                 int64  `json:"id"`
	OwnerID            int64  `json:"ownerID"`
	CollectionID       int64  `json:"collectionID"`
	EncryptedKey       string `json:"encryptedKey"`
	KeyDecryptionNonce string `json:"keyDecryptionNonce"`
	File               Attr   `json:"file"`
	Thumbnail          Attr   `json:"thumbnail"`
	Metadata           Attr   `json:"metadata"`
	PubMagicMetadata   *Magic `json:"pubMagicMetadata"`
	IsDeleted          bool   `json:"isDeleted"`
	UpdationTime       int64  `json:"updationTime"`
	Info               *struct {
		FileSize int64 `json:"fileSize"`
	} `json:"info"`
}

// FileSize is the encrypted body size from the server, 0 if unknown.
func (f File) FileSize() int64 {
	if f.Info == nil {
		return 0
	}
	return f.Info.FileSize
}

// Removed ports cli/internal/api/file_type.go:20 IsRemovedFromAlbum.
func (f File) Removed() bool { return f.IsDeleted || f.File.EncryptedData == "-" }

// Collections: cli/internal/api/collection.go:8.
func (c *Client) Collections(ctx context.Context, sinceTime int64) ([]Collection, error) {
	var res struct {
		Collections []Collection `json:"collections"`
	}
	err := c.call(ctx, "GET", "/collections/v2", url.Values{"sinceTime": {strconv.FormatInt(sinceTime, 10)}}, nil, &res)
	return res.Collections, err
}

// Diff pages /collections/v2/diff from sinceTime until hasMore is false
// (cli/pkg/remote_sync.go:92). Removed entries are kept; check File.Removed.
func (c *Client) Diff(ctx context.Context, collectionID, since int64) ([]File, error) {
	var out []File
	for {
		var res struct {
			Diff    []File `json:"diff"`
			HasMore bool   `json:"hasMore"`
		}
		q := url.Values{"collectionID": {strconv.FormatInt(collectionID, 10)}, "sinceTime": {strconv.FormatInt(since, 10)}}
		if err := c.call(ctx, "GET", "/collections/v2/diff", q, nil, &res); err != nil {
			return nil, err
		}
		for _, f := range res.Diff {
			since = max(since, f.UpdationTime)
		}
		out = append(out, res.Diff...)
		if !res.HasMore || len(res.Diff) == 0 {
			return out, nil
		}
	}
}

// EncryptedThumbnail fetches a thumbnail's encrypted bytes (see openContent).
func (c *Client) EncryptedThumbnail(ctx context.Context, fileID int64) ([]byte, error) {
	body, err := c.openContent(ctx, "thumbnail", fileID)
	if err != nil {
		return nil, err
	}
	defer body.Close()
	b, err := io.ReadAll(body)
	if err != nil {
		return nil, fmt.Errorf("thumbnail GET: %w", stripURL(err))
	}
	return b, nil
}

// CollectionKey ports cli/pkg/secrets/key_holder.go:49.
func (s *Session) CollectionKey(col Collection) ([]byte, error) {
	enc, err := base64.StdEncoding.DecodeString(col.EncryptedKey)
	if err != nil {
		return nil, err
	}
	if col.Owner.ID == s.UserID {
		nonce, err := base64.StdEncoding.DecodeString(col.KeyDecryptionNonce)
		if err != nil {
			return nil, err
		}
		k, err := crypto.SecretBoxOpen(enc, nonce, s.MasterKey)
		if err != nil {
			return nil, fmt.Errorf("collection %d: owned key decrypt failed", col.ID)
		}
		return k, nil
	}
	k, err := crypto.SealedBoxOpen(enc, s.PublicKey, s.SecretKey)
	if err != nil {
		return nil, fmt.Errorf("collection %d: shared key decrypt failed", col.ID)
	}
	return k, nil
}

// CollectionName ports cli/pkg/mapper/photo.go:28-40.
func CollectionName(col Collection, key []byte) (string, error) {
	if col.EncryptedName == "" {
		return col.Name, nil // early-beta plaintext names
	}
	b, err := crypto.SecretBoxOpenBase64(col.EncryptedName, col.NameDecryptionNonce, key)
	if err != nil {
		return "", fmt.Errorf("collection %d: name decrypt failed", col.ID)
	}
	return string(b), nil
}

// FileKey ports cli/pkg/mapper/photo.go:80-83.
func FileKey(f File, collectionKey []byte) ([]byte, error) {
	enc, err1 := base64.StdEncoding.DecodeString(f.EncryptedKey)
	nonce, err2 := base64.StdEncoding.DecodeString(f.KeyDecryptionNonce)
	if err1 != nil || err2 != nil {
		return nil, fmt.Errorf("file %d: bad key encoding", f.ID)
	}
	k, err := crypto.SecretBoxOpen(enc, nonce, collectionKey)
	if err != nil {
		return nil, fmt.Errorf("file %d: key decrypt failed", f.ID)
	}
	return k, nil
}

// Metadata decrypts the file metadata and public magic metadata (cli/pkg/mapper/photo.go:100-130).
func Metadata(f File, fileKey []byte) (meta, pub map[string]any, err error) {
	if meta, err = decryptJSON(f.Metadata.EncryptedData, f.Metadata.DecryptionHeader, fileKey); err != nil {
		return nil, nil, fmt.Errorf("file %d: metadata: %w", f.ID, err)
	}
	if f.PubMagicMetadata != nil {
		if pub, err = decryptJSON(f.PubMagicMetadata.Data, f.PubMagicMetadata.Header, fileKey); err != nil {
			return nil, nil, fmt.Errorf("file %d: public magic metadata: %w", f.ID, err)
		}
	}
	return meta, pub, nil
}

func decryptJSON(data, header string, key []byte) (map[string]any, error) {
	_, plain, err := crypto.DecryptChaChaBase64(data, key, header)
	if err != nil {
		return nil, err
	}
	var m map[string]any
	return m, json.Unmarshal(plain, &m)
}

// DecryptThumbnail: one secretstream chunk with thumbnail.decryptionHeader
// (web/packages/gallery/services/download-core.ts:174-179).
func DecryptThumbnail(f File, fileKey, encrypted []byte) ([]byte, error) {
	header, err := base64.StdEncoding.DecodeString(f.Thumbnail.DecryptionHeader)
	if err != nil {
		return nil, err
	}
	return crypto.DecryptBlob(encrypted, fileKey, header)
}

// CreationTime ports cli/pkg/model/remote.go GetCreationTime (µs since epoch); 0 if absent.
func CreationTime(meta, pub map[string]any) int64 {
	if v, ok := pub["editedTime"].(float64); ok && v != 0 {
		return int64(v)
	}
	v, _ := meta["creationTime"].(float64)
	return int64(v)
}

// DownloadDecrypted fetches the encrypted body (see openContent) into encPath,
// then decrypts it to outPath with the CLI's chunked DecryptFile
// (cli/pkg/download.go). encPath is removed afterwards.
func (c *Client) DownloadDecrypted(ctx context.Context, f File, fileKey []byte, encPath, outPath string) error {
	defer os.Remove(encPath)
	if err := c.contentToFile(ctx, "file", f.ID, encPath); err != nil {
		return err
	}
	header, err := base64.StdEncoding.DecodeString(f.File.DecryptionHeader)
	if err != nil {
		return err
	}
	if err := crypto.DecryptFile(encPath, outPath, fileKey, header); err != nil {
		os.Remove(outPath)
		return fmt.Errorf("file %d: decrypt failed", f.ID)
	}
	return nil
}
