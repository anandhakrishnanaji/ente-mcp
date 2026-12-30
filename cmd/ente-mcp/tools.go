package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"math"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/anandhakrishnanaji/ente-mcp/internal/ente"
	"github.com/anandhakrishnanaji/ente-mcp/internal/index"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Read-only by design: there are no write or delete tools.

var fileTypes = map[int]string{0: "image", 1: "video", 2: "live_photo"}

type FileSummary struct {
	ID     int64   `json:"id"`
	Title  string  `json:"title"`
	Taken  string  `json:"taken_at"`
	Type   string  `json:"type"`
	Albums []int64 `json:"album_ids"`
	Score  float64 `json:"score,omitempty"`
}

type Page struct {
	Files      []FileSummary `json:"files"`
	Total      int           `json:"total_matches"`
	NextCursor string        `json:"next_cursor,omitempty"`
	NotIndexed int           `json:"not_indexed,omitempty" jsonschema:"files in range that Ente has not analysed yet, so they could not be searched by description"`
}

type listIn struct {
	AlbumID  int64  `json:"album_id,omitempty" jsonschema:"only files in this album"`
	DateFrom string `json:"date_from,omitempty" jsonschema:"YYYY-MM-DD (local time), inclusive"`
	DateTo   string `json:"date_to,omitempty" jsonschema:"YYYY-MM-DD (local time), inclusive"`
	Limit    int    `json:"limit,omitempty" jsonschema:"max results, default 50, max 200"`
	Cursor   string `json:"cursor,omitempty" jsonschema:"next_cursor from a previous call"`
}

type searchIn struct {
	Query    string  `json:"query,omitempty" jsonschema:"case-insensitive text matched against file name, caption and album name"`
	AlbumID  int64   `json:"album_id,omitempty" jsonschema:"only files in this album"`
	DateFrom string  `json:"date_from,omitempty" jsonschema:"YYYY-MM-DD (local time), inclusive"`
	DateTo   string  `json:"date_to,omitempty" jsonschema:"YYYY-MM-DD (local time), inclusive"`
	NearLat  float64 `json:"near_lat,omitempty" jsonschema:"latitude of a place; use with near_lng to search by location"`
	NearLng  float64 `json:"near_lng,omitempty" jsonschema:"longitude of a place"`
	RadiusKm float64 `json:"radius_km,omitempty" jsonschema:"radius around near_lat/near_lng, default 5"`
	Limit    int     `json:"limit,omitempty" jsonschema:"max results, default 50, max 200"`
	Cursor   string  `json:"cursor,omitempty" jsonschema:"next_cursor from a previous call"`
}

type describeIn struct {
	Description string `json:"description" jsonschema:"what is visible in the picture, as a short English phrase, e.g. a waterfall in a forest"`
	searchIn
}

type fileIn struct {
	FileID int64 `json:"file_id" jsonschema:"file id from list_files or search"`
}

type downloadIn struct {
	FileID   int64  `json:"file_id" jsonschema:"file id from list_files or search"`
	DestPath string `json:"dest_path,omitempty" jsonschema:"directory to save into; default $ENTE_MCP_DOWNLOAD_DIR or ~/Downloads/ente-mcp. Existing files are never overwritten."`
}

// addTools registers the tools. embed turns a phrase into a CLIP embedding; nil
// leaves out search by description.
func addTools(s *mcp.Server, c *ente.Client, idx *index.Index, embed func(string) ([]float32, error)) {
	refresh := func(ctx context.Context) error { return idx.Refresh(ctx, false) }

	tool(s, "ente_list_albums", "List visible Ente albums (owned and shared with this account) with file counts.",
		func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, map[string]any, error) {
			if err := refresh(ctx); err != nil {
				return nil, nil, err
			}
			return nil, map[string]any{"albums": idx.Albums()}, nil
		})

	tool(s, "ente_list_files", "List files newest first, optionally by album and date range. Paginated.",
		func(ctx context.Context, _ *mcp.CallToolRequest, in listIn) (*mcp.CallToolResult, Page, error) {
			if err := refresh(ctx); err != nil {
				return nil, Page{}, err
			}
			f, err := dateFilter(in.DateFrom, in.DateTo)
			if err != nil {
				return nil, Page{}, err
			}
			f.AlbumID = in.AlbumID
			return page(idx.Find(f), in.Limit, in.Cursor)
		})

	tool(s, "ente_search", "Search files by text (file name, caption, album name), date range and/or location "+
		"(near_lat/near_lng/radius_km; look up the coordinates of a named place yourself). Newest first. Paginated.",
		func(ctx context.Context, _ *mcp.CallToolRequest, in searchIn) (*mcp.CallToolResult, Page, error) {
			if err := refresh(ctx); err != nil {
				return nil, Page{}, err
			}
			f, err := in.filter()
			if err != nil {
				return nil, Page{}, err
			}
			if f.Text == "" && f.Near == nil && f.From.IsZero() && f.To.IsZero() {
				return nil, Page{}, errors.New("VALIDATION: give at least one of query, date_from/date_to or near_lat/near_lng")
			}
			return page(idx.Find(f), in.Limit, in.Cursor)
		})

	if embed != nil {
		tool(s, "ente_search_description", "Search photos by what they show (\"waterfall\", \"beach at sunset\"), using the image "+
			"analysis Ente's apps already did. Can be narrowed with the same filters as ente_search. Best match first, "+
			"with a similarity score; matches are approximate, so check thumbnails. Paginated.",
			func(ctx context.Context, _ *mcp.CallToolRequest, in describeIn) (*mcp.CallToolResult, Page, error) {
				if strings.TrimSpace(in.Description) == "" {
					return nil, Page{}, errors.New("VALIDATION: description is empty")
				}
				f, err := in.filter()
				if err != nil {
					return nil, Page{}, err
				}
				if err := refresh(ctx); err != nil {
					return nil, Page{}, err
				}
				query, err := embed(in.Description)
				if err != nil {
					return nil, Page{}, fmt.Errorf("VALIDATION: the search model in ENTE_MCP_CLIP_DIR can't be loaded; see INSTALL.md, then restart ente-mcp (%w)", err)
				}
				items, notIndexed, err := idx.FindSimilar(ctx, f, query)
				if err != nil {
					return nil, Page{}, err
				}
				res, p, err := page(items, in.Limit, in.Cursor)
				p.NotIndexed = notIndexed
				return res, p, err
			})
	}

	tool(s, "ente_get_file_info", "Details of one file: taken-at date, GPS, size, type, albums, and all decrypted metadata fields.",
		func(ctx context.Context, _ *mcp.CallToolRequest, in fileIn) (*mcp.CallToolResult, map[string]any, error) {
			if err := refresh(ctx); err != nil {
				return nil, nil, err
			}
			it, _, _, albums, ok := idx.Get(in.FileID)
			if !ok {
				return nil, nil, notFound(in.FileID)
			}
			out := map[string]any{
				"id": it.ID, "title": it.Title, "caption": it.Caption, "taken_at": it.Taken.Format(time.RFC3339),
				"type": fileTypes[it.FileType], "encrypted_size_bytes": it.Size, "albums": albums,
				"metadata": it.Meta, "public_metadata": it.Pub,
			}
			if it.Lat != nil {
				out["latitude"], out["longitude"] = *it.Lat, *it.Lng
			}
			return nil, out, nil
		})

	tool(s, "ente_get_thumbnail", "Return a file's thumbnail as an image so you can see it.",
		func(ctx context.Context, _ *mcp.CallToolRequest, in fileIn) (*mcp.CallToolResult, any, error) {
			if err := refresh(ctx); err != nil {
				return nil, nil, err
			}
			it, f, key, _, ok := idx.Get(in.FileID)
			if !ok {
				return nil, nil, notFound(in.FileID)
			}
			enc, err := c.EncryptedThumbnail(ctx, f.ID)
			if err != nil {
				return nil, nil, err
			}
			img, err := ente.DecryptThumbnail(f, key, enc)
			if err != nil {
				return nil, nil, fmt.Errorf("file %d: thumbnail decrypt failed", f.ID)
			}
			return &mcp.CallToolResult{Content: []mcp.Content{
				&mcp.ImageContent{Data: img, MIMEType: http.DetectContentType(img)},
				&mcp.TextContent{Text: fmt.Sprintf("%s (id %d, %s)", it.Title, it.ID, it.Taken.Format("2006-01-02"))},
			}}, nil, nil
		})

	tool(s, "ente_download_file", "Download and decrypt the original file to a local directory. "+
		"Live photos are saved as an image and a video. Returns the saved paths.",
		func(ctx context.Context, _ *mcp.CallToolRequest, in downloadIn) (*mcp.CallToolResult, map[string]any, error) {
			if err := refresh(ctx); err != nil {
				return nil, nil, err
			}
			it, f, key, _, ok := idx.Get(in.FileID)
			if !ok {
				return nil, nil, notFound(in.FileID)
			}
			paths, err := download(ctx, c, it, f, key, in.DestPath)
			if err != nil {
				return nil, nil, err
			}
			return nil, map[string]any{"saved": paths}, nil
		})

	tool(s, "ente_status", "Server reachability, logged-in account and index sync state. Use when other tools are slow or failing.",
		func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, map[string]any, error) {
			out := map[string]any{"server": c.API(), "user_id": idx.UserID(), "version": version, "index": idx.Status()}
			if err := c.Ping(ctx); err != nil {
				out["reachable"], out["ping_error"] = false, classify(err).Error()
			} else {
				out["reachable"] = true
			}
			return nil, out, nil
		})

	tool(s, "ente_stats", "Library overview: file counts by year and type, how many have a location, oldest and newest dates.",
		func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, index.Stats, error) {
			if err := refresh(ctx); err != nil {
				return nil, index.Stats{}, err
			}
			return nil, idx.Stats(func(t int) string { return fileTypes[t] }), nil
		})
}

// tool registers a handler whose errors are classified into the codes below.
func tool[In, Out any](s *mcp.Server, name, desc string, h mcp.ToolHandlerFor[In, Out]) {
	mcp.AddTool(s, &mcp.Tool{Name: name, Description: desc},
		func(ctx context.Context, r *mcp.CallToolRequest, in In) (*mcp.CallToolResult, Out, error) {
			res, out, err := h(ctx, r, in)
			return res, out, classify(err)
		})
}

// classify prefixes errors with a stable code the model can act on:
// AUTH_FAILED, NOT_FOUND, RATE_LIMIT, UPSTREAM_ERROR, TIMEOUT, VALIDATION.
func classify(err error) error {
	var ae *ente.APIError
	var ne net.Error
	switch {
	case err == nil:
		return nil
	case errors.As(err, &ae) && (ae.Status == 401 || ae.Status == 403):
		return fmt.Errorf("AUTH_FAILED: Ente session expired or revoked; the user must run `ente-mcp login` (%w)", err)
	case errors.As(err, &ae) && ae.Status == 404:
		return fmt.Errorf("NOT_FOUND: %w", err)
	case errors.As(err, &ae) && ae.Status == 429:
		return fmt.Errorf("RATE_LIMIT: try again shortly (%w)", err)
	case errors.As(err, &ae) && ae.Status >= 500, errors.As(err, &ne) && !ne.Timeout():
		return fmt.Errorf("UPSTREAM_ERROR: %w", err)
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &ne) && ne.Timeout():
		return fmt.Errorf("TIMEOUT: %w", err)
	}
	return err
}

func notFound(id int64) error {
	return fmt.Errorf("NOT_FOUND: file %d is not in the visible library (wrong id, removed, or in an excluded/hidden album)", id)
}

func (in searchIn) filter() (index.Filter, error) {
	f, err := dateFilter(in.DateFrom, in.DateTo)
	if err != nil {
		return f, err
	}
	f.AlbumID, f.Text = in.AlbumID, in.Query
	if in.NearLat != 0 || in.NearLng != 0 {
		f.Near, f.RadiusKm = &[2]float64{in.NearLat, in.NearLng}, in.RadiusKm
		if f.RadiusKm <= 0 {
			f.RadiusKm = 5
		}
	}
	return f, nil
}

func dateFilter(from, to string) (index.Filter, error) {
	var f index.Filter
	var err error
	if from != "" {
		if f.From, err = time.ParseInLocation("2006-01-02", from, time.Local); err != nil {
			return f, errors.New("VALIDATION: date_from: want YYYY-MM-DD")
		}
	}
	if to != "" {
		if f.To, err = time.ParseInLocation("2006-01-02", to, time.Local); err != nil {
			return f, errors.New("VALIDATION: date_to: want YYYY-MM-DD")
		}
		f.To = f.To.AddDate(0, 0, 1) // inclusive day
	}
	return f, nil
}

func page(items []index.Item, limit int, cursor string) (*mcp.CallToolResult, Page, error) {
	if limit <= 0 {
		limit = 50
	}
	limit = min(limit, 200)
	off := 0
	if cursor != "" {
		n, err := strconv.Atoi(cursor)
		if err != nil || n < 0 {
			return nil, Page{}, errors.New("VALIDATION: invalid cursor")
		}
		off = min(n, len(items))
	}
	end := min(off+limit, len(items))
	p := Page{Files: []FileSummary{}, Total: len(items)}
	for _, it := range items[off:end] {
		albums := make([]int64, 0, len(it.Albums))
		for a := range it.Albums {
			albums = append(albums, a)
		}
		p.Files = append(p.Files, FileSummary{it.ID, it.Title, it.Taken.Format(time.RFC3339), fileTypes[it.FileType], albums, math.Round(it.Score*1000) / 1000})
	}
	if end < len(items) {
		p.NextCursor = strconv.Itoa(end)
	}
	return nil, p, nil
}

func download(ctx context.Context, c *ente.Client, it index.Item, f ente.File, key []byte, dest string) ([]string, error) {
	if dest == "" {
		dest = os.Getenv("ENTE_MCP_DOWNLOAD_DIR")
	}
	if dest == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, err
		}
		dest = filepath.Join(home, "Downloads", "ente-mcp")
	}
	if err := os.MkdirAll(dest, 0o700); err != nil {
		return nil, err
	}
	tmp := filepath.Join(dest, fmt.Sprintf(".ente-%d-%s", f.ID, rand.Text()))
	dec := tmp + ".dec"
	defer os.Remove(dec)
	if err := c.DownloadDecrypted(ctx, f, key, tmp+".enc", dec); err != nil {
		return nil, err
	}

	// Filename from the decrypted title, as the CLI does (cli/pkg/remote_to_disk_file.go:155).
	ext := filepath.Ext(it.Title)
	base := strings.TrimSuffix(filepath.Base(filepath.Clean("/"+it.Title)), ext)
	if base == "" || base == "." || base == "/" {
		base = "file-" + strconv.FormatInt(f.ID, 10)
	}
	if it.FileType != 2 {
		p, err := moveUnique(dec, dest, base, ext)
		if err != nil {
			return nil, err
		}
		return []string{p}, nil
	}
	img, vid, err := ente.UnpackLive(dec)
	if err != nil {
		return nil, err
	}
	defer os.Remove(img)
	defer os.Remove(vid)
	var out []string
	for _, comp := range []string{img, vid} {
		p, err := moveUnique(comp, dest, base, filepath.Ext(comp))
		if err != nil {
			return out, err
		}
		out = append(out, p)
	}
	return out, nil
}

// moveUnique renames src into dir as base+ext, adding -1, -2, … rather than overwriting.
func moveUnique(src, dir, base, ext string) (string, error) {
	for i := 0; i < 1000; i++ {
		name := base + ext
		if i > 0 {
			name = fmt.Sprintf("%s-%d%s", base, i, ext)
		}
		p := filepath.Join(dir, name)
		// Link fails if p exists, so nothing is ever overwritten.
		if err := os.Link(src, p); err == nil {
			return p, os.Remove(src)
		} else if !errors.Is(err, os.ErrExist) {
			return "", err
		}
	}
	return "", errors.New("too many files with the same name")
}
