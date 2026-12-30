package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/anandhakrishnanaji/ente-mcp/internal/ente"
	"github.com/anandhakrishnanaji/ente-mcp/internal/index"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// clipBlob encrypts ML data the way Ente clients do (gzipped JSON under the file key).
func (fm *fakeMuseum) clipBlob(id int64, vec []float32) string {
	j, _ := json.Marshal(map[string]any{"face": map[string]any{"version": 1}, "clip": map[string]any{"version": 1, "client": "test", "embedding": vec}})
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	zw.Write(j)
	zw.Close()
	data, header := stream(buf.Bytes(), fm.fileKeys[id])
	return fmt.Sprintf(`{"fileID":%d,"type":"mldata","encryptedData":%q,"decryptionHeader":%q}`, id, data, header)
}

// vec is a unit vector whose similarity to axis 0 is x.
func vec(x float32) []float32 {
	v := make([]float32, 512)
	v[0], v[1] = x, 1-x // only the first component matters to the query below
	return v
}

func TestSearchDescription(t *testing.T) {
	fm := newFakeMuseum(t)
	blobs := map[int64]string{}
	var asked [][]int64
	forbidden := int64(0)
	fm.mlData = func(ids []int64) (int, string) {
		asked = append(asked, ids)
		if slices.Contains(ids, forbidden) {
			return 403, `{}`
		}
		var data []string
		for _, id := range ids {
			if b, ok := blobs[id]; ok {
				data = append(data, b)
			}
		}
		return 200, `{"data":[` + strings.Join(data, ",") + `]}`
	}
	connect := func(access index.Access, embed func(string) ([]float32, error)) func(map[string]any) (Page, string) {
		idx := index.New(ente.New(fm.srv.URL), fm.sess)
		idx.Access = access
		s := mcp.NewServer(&mcp.Implementation{Name: "ente-mcp"}, nil)
		addTools(s, ente.New(fm.srv.URL), idx, embed)
		st, ct := mcp.NewInMemoryTransports()
		if _, err := s.Connect(context.Background(), st, nil); err != nil {
			t.Fatal(err)
		}
		cs, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(context.Background(), ct, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { cs.Close() })
		asked = nil
		return func(args map[string]any) (p Page, out string) {
			out = text(call(t, cs, "ente_search_description", args))
			json.Unmarshal([]byte(out), &p)
			return p, out
		}
	}
	embed := func(string) ([]float32, error) { return vec(1), nil }
	ids := func(p Page) (out []int64) {
		for _, f := range p.Files {
			out = append(out, f.ID)
		}
		return out
	}

	blobs[101], blobs[102], blobs[201] = fm.clipBlob(101, vec(0.25)), fm.clipBlob(102, vec(0.5)), fm.clipBlob(201, vec(0.9))

	// Best match first, hidden album never asked for, embeddings fetched once.
	search := connect(index.Access{}, embed)
	for range 2 {
		p, out := search(map[string]any{"description": "beach"})
		if fmt.Sprint(ids(p)) != "[102 101]" || p.Files[0].Score != 0.5 || p.NotIndexed != 0 {
			t.Fatalf("search: %s", out)
		}
	}
	if len(asked) != 1 || slices.Contains(asked[0], 201) {
		t.Errorf("asked for %v; want one request without hidden file 201", asked)
	}
	if p, out := search(map[string]any{"description": "beach", "date_from": "2020-09-13", "date_to": "2020-09-13"}); fmt.Sprint(ids(p)) != "[102]" {
		t.Errorf("date filter: %s", out)
	}
	if p, out := search(map[string]any{"description": "beach", "limit": 1, "cursor": "1"}); fmt.Sprint(ids(p)) != "[101]" || p.Total != 2 {
		t.Errorf("paging: %s", out)
	}
	if _, out := search(map[string]any{"description": " "}); !strings.HasPrefix(out, "VALIDATION:") {
		t.Errorf("empty description: %s", out)
	}

	// Hidden files are searched only when the user exposed them.
	if p, out := connect(index.Access{IncludeHidden: true}, embed)(map[string]any{"description": "beach"}); fmt.Sprint(ids(p)) != "[201 102 101]" {
		t.Errorf("include hidden: %s", out)
	}

	// Below the threshold is no match; missing or unreadable data is reported, not hidden.
	blobs[101] = fm.clipBlob(101, vec(0.1))
	blobs[102] = strings.Replace(fm.clipBlob(201, vec(0.9)), `"fileID":201`, `"fileID":102`, 1) // wrong key
	if p, out := connect(index.Access{}, embed)(map[string]any{"description": "beach"}); len(p.Files) != 0 || p.NotIndexed != 1 {
		t.Errorf("no match: %s", out)
	}

	// One inaccessible file must not fail the others or look like an expired login.
	forbidden, blobs[101] = 102, fm.clipBlob(101, vec(0.25))
	if p, out := connect(index.Access{}, embed)(map[string]any{"description": "beach"}); fmt.Sprint(ids(p)) != "[101]" || p.NotIndexed != 1 {
		t.Errorf("forbidden file: %s", out)
	}

	broken := func(string) ([]float32, error) { return nil, errors.New("no such file") }
	if _, out := connect(index.Access{}, broken)(map[string]any{"description": "beach"}); !strings.HasPrefix(out, "VALIDATION:") || !strings.Contains(out, "ENTE_MCP_CLIP_DIR") {
		t.Errorf("missing model: %s", out)
	}
}
