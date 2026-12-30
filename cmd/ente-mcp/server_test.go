package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/anandhakrishnanaji/ente-mcp/internal/crypto"
	"github.com/anandhakrishnanaji/ente-mcp/internal/ente"
	"github.com/anandhakrishnanaji/ente-mcp/internal/index"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/crypto/nacl/box"
	"golang.org/x/crypto/nacl/secretbox"
)

var b64 = base64.StdEncoding.EncodeToString

func rnd() []byte { b := make([]byte, 32); rand.Read(b); return b }

func seal(msg, key []byte) (string, string) {
	var n [24]byte
	var k [32]byte
	rand.Read(n[:])
	copy(k[:], key)
	return b64(secretbox.Seal(nil, msg, &n, &k)), b64(n[:])
}

func stream(plain, key []byte) (string, string) {
	ct, hdr, err := crypto.EncryptChaCha20poly1305(plain, key)
	if err != nil {
		panic(err)
	}
	return b64(ct), b64(hdr)
}

// fakeMuseum serves one shared album with a photo and a live photo, encrypted
// the way Ente clients do, plus a "presigned" object store on /obj/.
type fakeMuseum struct {
	srv         *httptest.Server
	sess        *ente.Session
	cols        string
	diffs       map[string]string // collectionID → diff response
	objs        map[string][]byte // path → encrypted bytes
	tokenLeaked atomic.Bool
	diffCalls   atomic.Int32
	fileKeys    map[int64][]byte
	mlData      func(ids []int64) (status int, body string) // POST /files/data/fetch
}

func newFakeMuseum(t *testing.T) *fakeMuseum {
	pub, priv, _ := box.GenerateKey(rand.Reader)
	fm := &fakeMuseum{sess: &ente.Session{UserID: 1, MasterKey: rnd(), SecretKey: priv[:], PublicKey: pub[:]}, objs: map[string][]byte{}, fileKeys: map[int64][]byte{}}

	albumKey := rnd()
	sealedKey, _ := box.SealAnonymous(nil, albumKey, pub, rand.Reader)
	name, nameNonce := seal([]byte("Goa trip"), albumKey)
	// Album 20: owned by us and hidden (private magic metadata visibility 2).
	hiddenKey := rnd()
	hk, hn := seal(hiddenKey, fm.sess.MasterKey)
	hname, hnameNonce := seal([]byte("Private"), hiddenKey)
	hmd, hmh := stream([]byte(`{"visibility":2}`), hiddenKey)
	fm.cols = fmt.Sprintf(`{"collections":[`+
		`{"id":10,"owner":{"id":99},"encryptedKey":%q,"encryptedName":%q,"nameDecryptionNonce":%q,"type":"album","updationTime":500},`+
		`{"id":20,"owner":{"id":1},"encryptedKey":%q,"keyDecryptionNonce":%q,"encryptedName":%q,"nameDecryptionNonce":%q,"type":"album","updationTime":600,"magicMetadata":{"data":%q,"header":%q}}]}`,
		b64(sealedKey), name, nameNonce, hk, hn, hname, hnameNonce, hmd, hmh)
	albumKeys := map[int64][]byte{10: albumKey, 20: hiddenKey}

	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	for n, body := range map[string]string{"image.heic": "IMG", "video.mov": "VID"} {
		w, _ := zw.Create(n)
		w.Write([]byte(body))
	}
	zw.Close()

	type spec struct {
		album   int64
		id      int64
		meta    string
		pub     string
		body    []byte
		removed bool
	}
	files := []spec{
		{10, 101, `{"title":"beach.jpg","creationTime":1700000000000000,"fileType":0,"latitude":15.30,"longitude":74.12}`, `{"caption":"sunset"}`, []byte("\xff\xd8\xffJPEGBODY"), false},
		{10, 102, `{"title":"../../etc/live.heic","creationTime":1600000000000000,"fileType":2}`, ``, zipBuf.Bytes(), false},
		{10, 103, `{"title":"gone.jpg","creationTime":1,"fileType":0}`, ``, nil, true},
		{20, 201, `{"title":"secret.jpg","creationTime":1650000000000000,"fileType":0}`, ``, []byte("SECRET"), false},
	}
	diff := map[int64][]string{}
	for _, f := range files {
		if f.removed {
			diff[f.album] = append(diff[f.album], fmt.Sprintf(`{"id":%d,"isDeleted":true,"file":{"encryptedData":"-"},"updationTime":400}`, f.id))
			continue
		}
		fk := rnd()
		fm.fileKeys[f.id] = fk
		ek, en := seal(fk, albumKeys[f.album])
		md, mh := stream([]byte(f.meta), fk)
		pubJSON := "null"
		if f.pub != "" {
			pd, ph := stream([]byte(f.pub), fk)
			pubJSON = fmt.Sprintf(`{"data":%q,"header":%q}`, pd, ph)
		}
		thumbCT, thumbHdr, _ := crypto.EncryptChaCha20poly1305([]byte("\xff\xd8\xffTHUMB"), fk)
		bodyCT, bodyHdr, _ := crypto.EncryptChaCha20poly1305(f.body, fk)
		fm.objs[fmt.Sprintf("/obj/thumb/%d", f.id)] = thumbCT
		fm.objs[fmt.Sprintf("/obj/file/%d", f.id)] = bodyCT
		diff[f.album] = append(diff[f.album], fmt.Sprintf(`{"id":%d,"collectionID":%d,"encryptedKey":%q,"keyDecryptionNonce":%q,"file":{"decryptionHeader":%q},"thumbnail":{"decryptionHeader":%q},"metadata":{"encryptedData":%q,"decryptionHeader":%q},"pubMagicMetadata":%s,"updationTime":%d}`,
			f.id, f.album, ek, en, b64(bodyHdr), b64(thumbHdr), md, mh, pubJSON, 300+f.id-100))
	}
	fm.diffs = map[string]string{}
	for a, d := range diff {
		fm.diffs[fmt.Sprint(a)] = `{"diff":[` + strings.Join(d, ",") + `],"hasMore":false}`
	}

	fm.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch p := r.URL.Path; {
		case strings.HasPrefix(p, "/obj/"):
			if r.Header.Get("X-Auth-Token") != "" {
				fm.tokenLeaked.Store(true)
			}
			w.Write(fm.objs[p])
		case p == "/ping":
			w.Write([]byte(`{"message":"pong"}`))
		case p == "/collections/v2":
			if r.URL.Query().Get("sinceTime") != "0" {
				w.Write([]byte(`{"collections":[]}`))
				return
			}
			w.Write([]byte(fm.cols))
		case p == "/collections/v2/diff":
			fm.diffCalls.Add(1)
			w.Write([]byte(fm.diffs[r.URL.Query().Get("collectionID")]))
		case p == "/files/data/fetch" && fm.mlData != nil:
			var req struct {
				Type    string  `json:"type"`
				FileIDs []int64 `json:"fileIDs"`
			}
			if json.NewDecoder(r.Body).Decode(&req); r.Method != "POST" || req.Type != "mldata" {
				t.Errorf("bad ML data request: %s %+v", r.Method, req)
			}
			status, body := fm.mlData(req.FileIDs)
			w.WriteHeader(status)
			w.Write([]byte(body))
		case strings.HasPrefix(p, "/files/thumbnail/v3/"):
			fmt.Fprintf(w, `{"url":"%s/obj/thumb/%s"}`, fm.srv.URL, strings.TrimPrefix(p, "/files/thumbnail/v3/"))
		case strings.HasPrefix(p, "/files/download/v3/"):
			fmt.Fprintf(w, `{"url":"%s/obj/file/%s"}`, fm.srv.URL, strings.TrimPrefix(p, "/files/download/v3/"))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(fm.srv.Close)
	return fm
}

func call(t *testing.T, cs *mcp.ClientSession, name string, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return res
}

func text(r *mcp.CallToolResult) string {
	var b strings.Builder
	for _, c := range r.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			b.WriteString(tc.Text)
		}
	}
	return b.String()
}

func TestServerEndToEnd(t *testing.T) {
	fm := newFakeMuseum(t)
	idx := index.New(ente.New(fm.srv.URL), fm.sess)
	s := mcp.NewServer(&mcp.Implementation{Name: "ente-mcp"}, nil)
	addTools(s, ente.New(fm.srv.URL), idx, nil)
	st, ct := mcp.NewInMemoryTransports()
	ctx := context.Background()
	if _, err := s.Connect(ctx, st, nil); err != nil {
		t.Fatal(err)
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()

	// No write/delete tools exposed.
	tools, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tl := range tools.Tools {
		names = append(names, tl.Name)
	}
	if got := strings.Join(names, ","); got != "ente_download_file,ente_get_file_info,ente_get_thumbnail,ente_list_albums,ente_list_files,ente_search,ente_stats,ente_status" {
		t.Fatalf("tools = %s", got)
	}

	if out := text(call(t, cs, "ente_list_albums", nil)); !strings.Contains(out, `"name":"Goa trip"`) || !strings.Contains(out, `"owned":false`) || !strings.Contains(out, `"file_count":2`) {
		t.Fatalf("list_albums: %s", out)
	}

	var pg Page
	json.Unmarshal([]byte(text(call(t, cs, "ente_list_files", map[string]any{"limit": 1}))), &pg)
	if pg.Total != 2 || len(pg.Files) != 1 || pg.Files[0].ID != 101 || pg.NextCursor != "1" {
		t.Fatalf("list_files page 1: %+v", pg)
	}
	pg = Page{}
	json.Unmarshal([]byte(text(call(t, cs, "ente_list_files", map[string]any{"cursor": "1"}))), &pg)
	if len(pg.Files) != 1 || pg.Files[0].ID != 102 || pg.NextCursor != "" {
		t.Fatalf("list_files page 2: %+v", pg)
	}

	for _, tc := range []struct {
		args map[string]any
		want string
	}{
		{map[string]any{"query": "SUNSET"}, `"id":101`},                                    // caption, case-insensitive
		{map[string]any{"query": "goa"}, `"total_matches":2`},                              // album name
		{map[string]any{"near_lat": 15.29, "near_lng": 74.12, "radius_km": 5}, `"id":101`}, // location
		{map[string]any{"near_lat": 51.5, "near_lng": -0.12}, `"total_matches":0`},         // far away
		{map[string]any{"date_from": "2020-09-13", "date_to": "2020-09-13"}, `"id":102`},   // date (local tz)
	} {
		if out := text(call(t, cs, "ente_search", tc.args)); !strings.Contains(out, tc.want) {
			t.Errorf("search %v: want %s in %s", tc.args, tc.want, out)
		}
	}
	if r := call(t, cs, "ente_search", map[string]any{}); !r.IsError {
		t.Error("empty search should be an error")
	}

	if out := text(call(t, cs, "ente_get_file_info", map[string]any{"file_id": 101})); !strings.Contains(out, `"latitude":15.3`) || !strings.Contains(out, `"Goa trip"`) {
		t.Fatalf("get_file_info: %s", out)
	}
	if r := call(t, cs, "ente_get_file_info", map[string]any{"file_id": 103}); !r.IsError {
		t.Error("removed file must not be found")
	}
	if r := call(t, cs, "ente_get_file_info", map[string]any{"file_id": 201}); !r.IsError {
		t.Error("file in a hidden album must not be visible")
	}
	if out := text(call(t, cs, "ente_list_albums", nil)); strings.Contains(out, "Private") {
		t.Error("hidden album listed")
	}

	th := call(t, cs, "ente_get_thumbnail", map[string]any{"file_id": 101})
	img, ok := th.Content[0].(*mcp.ImageContent)
	if !ok || string(img.Data) != "\xff\xd8\xffTHUMB" || img.MIMEType != "image/jpeg" {
		t.Fatalf("get_thumbnail: %+v", th.Content)
	}

	dir := t.TempDir()
	for i, want := range []string{"beach.jpg", "beach-1.jpg"} { // second download must not overwrite
		call(t, cs, "ente_download_file", map[string]any{"file_id": 101, "dest_path": dir})
		if b, err := os.ReadFile(filepath.Join(dir, want)); err != nil || string(b) != "\xff\xd8\xffJPEGBODY" {
			t.Fatalf("download %d: %v %q", i, err, b)
		}
	}
	out := text(call(t, cs, "ente_download_file", map[string]any{"file_id": 102, "dest_path": dir}))
	for f, want := range map[string]string{"live.heic": "IMG", "live.mov": "VID"} { // path traversal in title stripped
		if b, err := os.ReadFile(filepath.Join(dir, f)); err != nil || string(b) != want {
			t.Fatalf("live photo %s: %v %q (%s)", f, err, b, out)
		}
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 4 {
		t.Errorf("leftover temp files: %v", ents)
	}

	if out := text(call(t, cs, "ente_stats", nil)); !strings.Contains(out, `"files":2`) || !strings.Contains(out, `"with_location":1`) || !strings.Contains(out, `"live_photo":1`) {
		t.Errorf("ente_stats: %s", out)
	}
	if out := text(call(t, cs, "ente_status", nil)); !strings.Contains(out, `"reachable":true`) || !strings.Contains(out, `"files_indexed":2`) || strings.Contains(out, "Goa") {
		t.Errorf("ente_status: %s", out)
	}
	if r := call(t, cs, "ente_get_file_info", map[string]any{"file_id": 999}); !strings.HasPrefix(text(r), "NOT_FOUND:") {
		t.Errorf("not found code: %s", text(r))
	}
	if r := call(t, cs, "ente_list_files", map[string]any{"date_from": "June"}); !strings.HasPrefix(text(r), "VALIDATION:") {
		t.Errorf("validation code: %s", text(r))
	}

	if fm.tokenLeaked.Load() {
		t.Error("auth token was sent to the object store")
	}
	if n := fm.diffCalls.Load(); n != 1 {
		t.Errorf("diff called %d times; want 1 (cached refresh, hidden album never fetched)", n)
	}
}

func TestAccessFilter(t *testing.T) {
	fm := newFakeMuseum(t)
	ids := func(a index.Access) []int64 {
		idx := index.New(ente.New(fm.srv.URL), fm.sess)
		idx.Access = a
		if err := idx.Refresh(context.Background(), true); err != nil {
			t.Fatal(err)
		}
		var out []int64
		for _, it := range idx.Find(index.Filter{}) {
			out = append(out, it.ID)
		}
		return out
	}
	for _, tc := range []struct {
		a    index.Access
		want string
	}{
		{index.Access{}, "[101 102]"},
		{index.Access{IncludeHidden: true}, "[101 201 102]"},
		{index.Access{IncludeHidden: true, Exclude: []string{"goa TRIP"}}, "[201]"}, // by name, case-insensitive
		{index.Access{Only: []string{"20"}}, "[]"},                                  // hidden still wins
		{index.Access{Only: []string{"20"}, IncludeHidden: true}, "[201]"},          // by id
	} {
		if got := fmt.Sprint(ids(tc.a)); got != tc.want {
			t.Errorf("%+v: got %s want %s", tc.a, got, tc.want)
		}
	}
}

func TestClassify(t *testing.T) {
	for status, want := range map[int]string{401: "AUTH_FAILED", 403: "AUTH_FAILED", 404: "NOT_FOUND", 429: "RATE_LIMIT", 502: "UPSTREAM_ERROR"} {
		err := classify(fmt.Errorf("wrapped: %w", &ente.APIError{Status: status}))
		if !strings.HasPrefix(err.Error(), want+":") {
			t.Errorf("%d: %v", status, err)
		}
	}
	if err := classify(&ente.APIError{Status: 401}); !strings.Contains(err.Error(), "ente-mcp login") {
		t.Error("auth error should tell the user to log in")
	}
	if err := classify(context.DeadlineExceeded); !strings.HasPrefix(err.Error(), "TIMEOUT:") {
		t.Error(err)
	}
}
