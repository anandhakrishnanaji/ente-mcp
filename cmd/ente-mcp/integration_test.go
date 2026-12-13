//go:build integration

// Integration test against the real museum, over real stdio.
// Needs a prior `ente-mcp login`. Run with: ./scripts/integration.sh
// Asserts shapes and counts only; prints no decrypted names or metadata.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestIntegration(t *testing.T) {
	bin := os.Getenv("ENTE_MCP_BIN")
	if bin == "" {
		t.Fatal("set ENTE_MCP_BIN to the built binary")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "integration"}, nil).
		Connect(ctx, &mcp.CommandTransport{Command: exec.Command(bin)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()

	callJSON := func(name string, args map[string]any, out any) *mcp.CallToolResult {
		t.Helper()
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if res.IsError {
			t.Fatalf("%s returned an error (text withheld)", name)
		}
		if out != nil {
			if err := json.Unmarshal([]byte(text(res)), out); err != nil {
				t.Fatalf("%s: bad JSON: %v", name, err)
			}
		}
		return res
	}

	var albums struct {
		Albums []struct {
			ID    int64 `json:"id"`
			Owned bool  `json:"owned"`
			Files int   `json:"file_count"`
		} `json:"albums"`
	}
	callJSON("ente_list_albums", nil, &albums)
	shared := 0
	for _, a := range albums.Albums {
		if !a.Owned {
			shared++
		}
	}
	t.Logf("albums: %d (%d shared)", len(albums.Albums), shared)
	if len(albums.Albums) == 0 {
		t.Fatal("no albums visible (check ENTE_MCP_ALBUMS / ENTE_MCP_EXCLUDE_ALBUMS)")
	}

	var pg Page
	callJSON("ente_list_files", map[string]any{"limit": 5}, &pg)
	t.Logf("files: %d total", pg.Total)
	if len(pg.Files) == 0 {
		t.Fatal("no files")
	}
	id := pg.Files[0].ID

	var info map[string]any
	callJSON("ente_get_file_info", map[string]any{"file_id": id}, &info)
	if info["taken_at"] == "" || info["type"] == nil {
		t.Error("get_file_info missing fields")
	}

	day := pg.Files[0].Taken[:10]
	var byDate Page
	callJSON("ente_search", map[string]any{"date_from": day, "date_to": day}, &byDate)
	if byDate.Total == 0 {
		t.Error("search by the newest file's date found nothing")
	}

	th := callJSON("ente_get_thumbnail", map[string]any{"file_id": id}, nil)
	img, ok := th.Content[0].(*mcp.ImageContent)
	if !ok {
		t.Fatal("get_thumbnail: no image content")
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(img.Data))
	if err != nil {
		t.Fatalf("thumbnail is not a decodable image (%s): %v", img.MIMEType, err)
	}
	t.Logf("thumbnail: %s %dx%d", format, cfg.Width, cfg.Height)

	dir := t.TempDir() // removed after the test, so no decrypted file is left behind
	var dl struct {
		Saved []string `json:"saved"`
	}
	callJSON("ente_download_file", map[string]any{"file_id": id, "dest_path": dir}, &dl)
	for _, p := range dl.Saved {
		st, err := os.Stat(p)
		if err != nil || st.Size() == 0 {
			t.Errorf("download: missing or empty output")
		}
	}
	t.Logf("download: %d file(s) written and removed", len(dl.Saved))
}
