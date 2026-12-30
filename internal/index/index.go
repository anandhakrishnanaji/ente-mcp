// Package index keeps decrypted Ente metadata in memory and refreshes it
// incrementally via the collections/diff sinceTime cursors (cli/pkg/remote_sync.go).
package index

import (
	"context"
	"fmt"
	"maps"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/anandhakrishnanaji/ente-mcp/internal/ente"
)

type Album struct {
	ID         int64
	Name       string
	Type       string
	Owned      bool
	key        []byte
	updated    int64 // collection.updationTime
	filesSince int64 // diff cursor
}

type Item struct {
	ID       int64
	Title    string
	Caption  string
	Taken    time.Time
	FileType int // 0 image, 1 video, 2 live photo
	Lat, Lng *float64
	Size     int64
	Meta     map[string]any // decrypted metadata
	Pub      map[string]any // decrypted public magic metadata
	Albums   map[int64]bool
	Score    float64 // similarity to the description, set by FindSimilar only
	file     ente.File
	key      []byte
	clip     []float32 // CLIP image embedding, nil until fetched
	clipAt   time.Time // when clip was last asked for
}

type Index struct {
	mu       sync.Mutex
	c        *ente.Client
	s        *ente.Session
	albums   map[int64]*Album
	items    map[int64]*Item
	colSince int64
	lastSync time.Time
	MaxStale time.Duration
	Access   Access

	stMu  sync.Mutex
	state Status
}

// Access limits which albums the index ever decrypts files from. Excluded
// albums never reach the tools. The account key can still open them, so this
// limits what Claude sees, not what a leaked key exposes.
type Access struct {
	Only          []string // album ids or names (case-insensitive); empty = all
	Exclude       []string // album ids or names
	IncludeHidden bool     // Ente hidden albums are excluded unless set
}

func (a Access) allows(id int64, name string, hidden bool) bool {
	match := func(list []string) bool {
		for _, s := range list {
			if s == strconv.FormatInt(id, 10) || strings.EqualFold(s, name) {
				return true
			}
		}
		return false
	}
	return (a.IncludeHidden || !hidden) && (len(a.Only) == 0 || match(a.Only)) && !match(a.Exclude)
}

func New(c *ente.Client, s *ente.Session) *Index {
	return &Index{c: c, s: s, albums: map[int64]*Album{}, items: map[int64]*Item{}, MaxStale: time.Minute}
}

// Refresh syncs if the last sync is older than MaxStale (or force).
func (x *Index) Refresh(ctx context.Context, force bool) error {
	x.mu.Lock()
	defer x.mu.Unlock()
	if !force && time.Since(x.lastSync) < x.MaxStale {
		return nil
	}
	x.setState(func(st *Status) { st.Syncing = true })
	err := x.sync(ctx)
	if err == nil {
		x.lastSync = time.Now()
	}
	albums, files := len(x.albums), len(x.items)
	x.setState(func(st *Status) {
		st.Syncing, st.Albums, st.Files = false, albums, files
		if err != nil {
			st.LastError = err.Error()
		} else {
			st.LastError, st.LastSync = "", x.lastSync.Format(time.RFC3339)
		}
	})
	return err
}

// Status is readable while a sync holds the main lock.
type Status struct {
	Syncing   bool   `json:"syncing"`
	LastSync  string `json:"last_sync,omitempty"`
	LastError string `json:"last_error,omitempty"`
	Albums    int    `json:"albums_indexed"`
	Files     int    `json:"files_indexed"`
}

func (x *Index) setState(f func(*Status)) {
	x.stMu.Lock()
	defer x.stMu.Unlock()
	f(&x.state)
}

func (x *Index) UserID() int64 { return x.s.UserID }

func (x *Index) Status() Status {
	x.stMu.Lock()
	defer x.stMu.Unlock()
	return x.state
}

type Stats struct {
	Files   int            `json:"files"`
	ByType  map[string]int `json:"by_type"`
	ByYear  map[string]int `json:"by_year"`
	WithGPS int            `json:"with_location"`
	Oldest  string         `json:"oldest,omitempty"`
	Newest  string         `json:"newest,omitempty"`
}

// Stats summarises the visible library (callers must Refresh first).
func (x *Index) Stats(typeName func(int) string) Stats {
	x.mu.Lock()
	defer x.mu.Unlock()
	st := Stats{ByType: map[string]int{}, ByYear: map[string]int{}}
	var oldest, newest time.Time
	for _, it := range x.items {
		st.Files++
		st.ByType[typeName(it.FileType)]++
		st.ByYear[strconv.Itoa(it.Taken.Year())]++
		if it.Lat != nil {
			st.WithGPS++
		}
		if oldest.IsZero() || it.Taken.Before(oldest) {
			oldest = it.Taken
		}
		if it.Taken.After(newest) {
			newest = it.Taken
		}
	}
	if st.Files > 0 {
		st.Oldest, st.Newest = oldest.Format("2006-01-02"), newest.Format("2006-01-02")
	}
	return st
}

func (x *Index) sync(ctx context.Context) error {
	cols, err := x.c.Collections(ctx, x.colSince)
	if err != nil {
		return fmt.Errorf("collections: %w", err)
	}
	for _, col := range cols {
		x.colSince = max(x.colSince, col.UpdationTime)
		if col.IsDeleted {
			x.dropAlbum(col.ID)
			continue
		}
		key, err := x.s.CollectionKey(col)
		if err != nil {
			return err
		}
		name, err := ente.CollectionName(col, key)
		if err != nil {
			return err
		}
		hidden, err := ente.CollectionHidden(col, key)
		if err != nil {
			return err
		}
		if !x.Access.allows(col.ID, name, hidden) {
			x.dropAlbum(col.ID) // also covers an album that became hidden or excluded
			continue
		}
		a := x.albums[col.ID]
		if a == nil {
			a = &Album{ID: col.ID, key: key, Owned: col.Owner.ID == x.s.UserID}
			x.albums[col.ID] = a
		}
		a.Name, a.Type, a.updated = name, col.Type, col.UpdationTime
	}
	for _, a := range x.albums {
		if a.filesSince >= a.updated {
			continue
		}
		if err := x.syncFiles(ctx, a); err != nil {
			return err
		}
	}
	return nil
}

func (x *Index) syncFiles(ctx context.Context, a *Album) error {
	diff, err := x.c.Diff(ctx, a.ID, a.filesSince)
	if err != nil {
		return fmt.Errorf("album %d files: %w", a.ID, err)
	}
	for _, f := range diff {
		a.filesSince = max(a.filesSince, f.UpdationTime)
		if f.Removed() {
			x.unlink(f.ID, a.ID)
			continue
		}
		key, err := ente.FileKey(f, a.key)
		if err != nil {
			return err
		}
		meta, pub, err := ente.Metadata(f, key)
		if err != nil {
			return err
		}
		it := x.items[f.ID]
		if it == nil {
			it = &Item{ID: f.ID, Albums: map[int64]bool{}}
			x.items[f.ID] = it
		}
		it.Albums[a.ID] = true
		it.file, it.key, it.Meta, it.Pub = f, key, meta, pub
		fill(it, f)
	}
	a.filesSince = max(a.filesSince, a.updated) // CLI: done once hasMore is false
	return nil
}

// fill ports the getters in cli/pkg/model/remote.go (title, caption, time, location).
func fill(it *Item, f ente.File) {
	it.Title, _ = it.Meta["title"].(string)
	if t, ok := it.Pub["editedName"].(string); ok && t != "" {
		it.Title = t
	}
	it.Caption, _ = it.Pub["caption"].(string)
	it.Taken = time.UnixMicro(ente.CreationTime(it.Meta, it.Pub))
	ft, _ := it.Meta["fileType"].(float64)
	it.FileType = int(ft)
	it.Lat, it.Lng = nil, nil
	if lat, ok := it.Pub["lat"].(float64); ok {
		if lng, ok := it.Pub["long"].(float64); ok && (lat != 0 || lng != 0) {
			it.Lat, it.Lng = &lat, &lng
		}
	}
	if it.Lat == nil {
		lat, ok1 := it.Meta["latitude"].(float64)
		lng, ok2 := it.Meta["longitude"].(float64)
		if ok1 && ok2 && (lat != 0 || lng != 0) {
			it.Lat, it.Lng = &lat, &lng
		}
	}
	it.Size = f.FileSize()
}

func (x *Index) unlink(fileID, albumID int64) {
	if it := x.items[fileID]; it != nil {
		delete(it.Albums, albumID)
		if len(it.Albums) == 0 {
			delete(x.items, fileID)
		}
	}
}

func (x *Index) dropAlbum(id int64) {
	for fid := range x.items {
		x.unlink(fid, id)
	}
	delete(x.albums, id)
}

// ---- queries (callers must Refresh first) ----

type AlbumInfo struct {
	ID    int64  `json:"id"`
	Name  string `json:"name"`
	Type  string `json:"type"`
	Owned bool   `json:"owned"`
	Files int    `json:"file_count"`
}

func (x *Index) Albums() []AlbumInfo {
	x.mu.Lock()
	defer x.mu.Unlock()
	counts := map[int64]int{}
	for _, it := range x.items {
		for a := range it.Albums {
			counts[a]++
		}
	}
	out := make([]AlbumInfo, 0, len(x.albums))
	for _, a := range x.albums {
		out = append(out, AlbumInfo{a.ID, a.Name, a.Type, a.Owned, counts[a.ID]})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

type Filter struct {
	AlbumID  int64
	From, To time.Time // zero = open
	Text     string    // case-insensitive substring of title, caption or album name
	Near     *[2]float64
	RadiusKm float64
}

// Find returns copies of matching items, newest first.
func (x *Index) Find(f Filter) []Item {
	x.mu.Lock()
	defer x.mu.Unlock()
	var out []Item
	for _, it := range x.find(f) {
		out = append(out, it.copy())
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].Taken.Equal(out[j].Taken) {
			return out[i].Taken.After(out[j].Taken)
		}
		return out[i].ID > out[j].ID
	})
	return out
}

const (
	minSimilarity = 0.175            // web/packages/new/photos/services/ml/clip.ts:37
	clipRetry     = 10 * time.Minute // new photos get their embedding some time after upload
)

// FindSimilar returns copies of the items matching f whose image is similar to
// the text embedding, best first, and how many items matching f have no
// embedding yet and so could not be searched.
//
// Embeddings are fetched on first use, only for items matching f. Those come
// from x.items, so excluded and hidden albums are never asked for.
//
// shortcut: embeddings live in memory only and are re-fetched after a restart
// (about 9 KB per file), cache them on disk, encrypted, past ~20,000 files.
func (x *Index) FindSimilar(ctx context.Context, f Filter, query []float32) (found []Item, notIndexed int, err error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	items := x.find(f)

	var ids []int64
	keys := map[int64][]byte{}
	for _, it := range items {
		if it.clip == nil && time.Since(it.clipAt) > clipRetry {
			ids = append(ids, it.ID)
			keys[it.ID] = it.key
		}
	}
	for batch := range slices.Chunk(ids, ente.MLDataBatch) {
		clips, err := x.c.ClipEmbeddings(ctx, batch, keys)
		if err != nil {
			return nil, 0, fmt.Errorf("embeddings: %w", err) // finished batches are kept
		}
		for _, id := range batch {
			x.items[id].clip, x.items[id].clipAt = clips[id], time.Now()
		}
	}

	for _, it := range items {
		if it.clip == nil {
			notIndexed++
			continue
		}
		// Both sides are normalised, so the dot product is the cosine similarity.
		var dot float32
		for i, v := range query {
			dot += v * it.clip[i]
		}
		if dot >= minSimilarity {
			c := it.copy()
			c.Score = float64(dot)
			found = append(found, c)
		}
	}
	sort.Slice(found, func(i, j int) bool {
		if found[i].Score != found[j].Score {
			return found[i].Score > found[j].Score
		}
		return found[i].ID > found[j].ID
	})
	return found, notIndexed, nil
}

// find returns the matching items in no particular order; x.mu must be held.
func (x *Index) find(f Filter) []*Item {
	text := strings.ToLower(strings.TrimSpace(f.Text))
	var out []*Item
	for _, it := range x.items {
		if f.AlbumID != 0 && !it.Albums[f.AlbumID] {
			continue
		}
		if !f.From.IsZero() && it.Taken.Before(f.From) || !f.To.IsZero() && !it.Taken.Before(f.To) {
			continue
		}
		if f.Near != nil && (it.Lat == nil || haversineKm(f.Near[0], f.Near[1], *it.Lat, *it.Lng) > f.RadiusKm) {
			continue
		}
		if text != "" && !x.matches(it, text) {
			continue
		}
		out = append(out, it)
	}
	return out
}

func (x *Index) matches(it *Item, text string) bool {
	if strings.Contains(strings.ToLower(it.Title), text) || strings.Contains(strings.ToLower(it.Caption), text) {
		return true
	}
	for a := range it.Albums {
		if al := x.albums[a]; al != nil && strings.Contains(strings.ToLower(al.Name), text) {
			return true
		}
	}
	return false
}

// Get returns a copy of the item, its file record, file key and album names.
func (x *Index) Get(id int64) (Item, ente.File, []byte, []string, bool) {
	x.mu.Lock()
	defer x.mu.Unlock()
	it := x.items[id]
	if it == nil {
		return Item{}, ente.File{}, nil, nil, false
	}
	var names []string
	for a := range it.Albums {
		if al := x.albums[a]; al != nil {
			names = append(names, al.Name)
		}
	}
	sort.Strings(names)
	return it.copy(), it.file, it.key, names, true
}

// copy is taken under the lock so callers never race a concurrent sync.
// Meta/Pub maps are replaced, never mutated, on update, so sharing them is safe.
func (it *Item) copy() Item {
	c := *it
	c.Albums = maps.Clone(it.Albums)
	return c
}

func haversineKm(lat1, lng1, lat2, lng2 float64) float64 {
	const r = 6371.0
	rad := math.Pi / 180
	dLat, dLng := (lat2-lat1)*rad, (lng2-lng1)*rad
	a := math.Sin(dLat/2)*math.Sin(dLat/2) + math.Cos(lat1*rad)*math.Cos(lat2*rad)*math.Sin(dLng/2)*math.Sin(dLng/2)
	return 2 * r * math.Asin(math.Sqrt(a))
}
