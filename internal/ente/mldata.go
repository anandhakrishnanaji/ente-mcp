package ente

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/anandhakrishnanaji/ente-mcp/internal/crypto"
)

const (
	MLDataBatch  = 200             // server/ente/filedata/filedata.go:44
	maxMLData    = 4 * 1024 * 1024 // web/packages/new/photos/services/ml/ml-data.ts:11
	clipVersion  = 1               // rust/crates/photos/src/ml_db/queries/clip.rs:11
	clipEmbedLen = 512             // rust/crates/photos/src/ml_db/queries/clip.rs:13
)

type mlData struct {
	FileID int64 `json:"fileID"`
	Attr
}

// ClipEmbeddings fetches the CLIP image embeddings Ente's apps stored for the
// given files (at most MLDataBatch). keys maps each file id to its file key.
// Files without a usable embedding are left out of the result.
// Ports rust/crates/photos/src/ml_data.rs:158 (request) and :361 (open_json).
func (c *Client) ClipEmbeddings(ctx context.Context, ids []int64, keys map[int64][]byte) (map[int64][]float32, error) {
	var res struct {
		Data []mlData `json:"data"`
	}
	// A POST, but read-only: the id list doesn't fit a query string.
	err := c.call(ctx, "POST", "/files/data/fetch", nil, map[string]any{"type": "mldata", "fileIDs": ids}, &res)
	if isStatus(err, http.StatusForbidden) {
		// One file that is gone or no longer shared fails the whole batch
		// (server/pkg/controller/access/file.go:45), so halve it to isolate that file.
		if len(ids) == 1 {
			return nil, nil
		}
		a, err := c.ClipEmbeddings(ctx, ids[:len(ids)/2], keys)
		if err != nil {
			return nil, err
		}
		b, err := c.ClipEmbeddings(ctx, ids[len(ids)/2:], keys)
		if err != nil {
			return nil, err
		}
		out := map[int64][]float32{}
		for _, m := range []map[int64][]float32{a, b} {
			for id, v := range m {
				out[id] = v
			}
		}
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	out := make(map[int64][]float32, len(res.Data))
	for _, d := range res.Data {
		key := keys[d.FileID]
		if key == nil {
			continue
		}
		// Like Ente's clients, treat unreadable data as not indexed.
		if v, err := openClip(d, key); err == nil && v != nil {
			out[d.FileID] = v
		}
	}
	return out, nil
}

func openClip(d mlData, key []byte) ([]float32, error) {
	data, err1 := base64.StdEncoding.DecodeString(d.EncryptedData)
	header, err2 := base64.StdEncoding.DecodeString(d.DecryptionHeader)
	if err := errors.Join(err1, err2); err != nil {
		return nil, err
	}
	plain, err := crypto.DecryptBlob(data, key, header)
	if err != nil {
		return nil, err
	}
	zr, err := gzip.NewReader(bytes.NewReader(plain))
	if err != nil {
		return nil, err
	}
	b, err := io.ReadAll(io.LimitReader(zr, maxMLData+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxMLData {
		return nil, errors.New("ML data too large")
	}
	var m struct {
		Clip struct {
			Version   float64   `json:"version"`
			Embedding []float32 `json:"embedding"`
		} `json:"clip"`
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, err
	}
	if m.Clip.Version < clipVersion || len(m.Clip.Embedding) != clipEmbedLen {
		return nil, nil
	}
	return m.Clip.Embedding, nil
}
