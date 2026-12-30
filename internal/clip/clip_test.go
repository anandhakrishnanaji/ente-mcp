package clip

import (
	"fmt"
	"math"
	"os"
	"strings"
	"testing"
)

// Expected ids come from MobileCLIP's Python tokenizer on this synthetic vocabulary:
// mobile/apps/photos/integration_test/clip_text_tokenizer_parity_test.dart @ e84bd5f5.
func TestTokenize(t *testing.T) {
	tok, err := newTokenizer("#version: 0.2" + strings.Repeat("\na b", mergesEnd-1))
	if err != nil {
		t.Fatal(err)
	}
	// The repeated merge must still number the end tokens as the real vocabulary does.
	if tok.ids[sot] != vocabSize-2 || tok.ids[eot] != vocabSize-1 {
		t.Fatalf("start/end ids = %d, %d", tok.ids[sot], tok.ids[eot])
	}
	for text, want := range map[string]string{
		"hello world":                                     "[49406 71 68 75 75 334 86 78 81 75 323 49407",
		"can't won't i'd we're":                           "[49406 66 64 333 6 339 86 78 333 6 339 328 6 323 86 324 6 81 324 49407",
		"multiple    spaces\tand\nlines":                  "[49406 76 84 75 83 72 79 75 324 82 79 64 66 68 338 64 77 323 75 72 77 68 338 49407",
		"&amp;lt;html&amp;gt; entities &amp;amp; symbols": "[49406 283 71 83 76 331 285 68 77 83 72 83 72 68 338 261 82 88 76 65 78 75 338 49407",
		"numbers 1234567890 and punctuation !!! ???":      "[49406 77 84 76 65 68 81 338 272 273 274 275 276 277 278 279 280 271 64 77 323 79 84 77 66 83 84 64 83 72 78 333 0 0 256 30 30 286 49407",
		"İstanbul ſtyle Kelvin 1234":                      "[49406 328 136 485 82 83 64 77 65 84 331 129 123 83 88 75 324 74 68 75 85 72 333 272 273 274 275 49407",
	} {
		got := tok.tokenize(text)
		if s := fmt.Sprint(got); len(got) != tokenCount || !strings.HasPrefix(s, want+" 0") {
			t.Errorf("%q:\n got %s\nwant %s", text, s, want)
		}
	}
	long := tok.tokenize(strings.Repeat("long query ", 20))
	if len(long) != tokenCount || long[tokenCount-1] != vocabSize-1 {
		t.Errorf("long text must be cut and still end with the end token: %v", long)
	}
	if _, err := newTokenizer("#version: 0.2\na b"); err == nil {
		t.Error("truncated vocabulary accepted")
	}
}

func TestLoadRejectsWrongFiles(t *testing.T) {
	dir := t.TempDir()
	if _, err := Load(dir); err == nil {
		t.Error("missing files accepted")
	}
	os.WriteFile(dir+"/"+VocabFile, []byte("not the vocabulary"), 0o600)
	if _, err := Load(dir); err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Errorf("want a checksum error, got %v", err)
	}
	if _, err := build(nil, []byte("\x3a\x7f")); err == nil {
		t.Error("truncated model accepted")
	}
}

// The model can't be shipped with the repo, so this runs only where it was downloaded.
func TestEmbedMatchesEnte(t *testing.T) {
	dir := os.Getenv("ENTE_MCP_CLIP_DIR")
	if dir == "" {
		t.Skip("set ENTE_MCP_CLIP_DIR to the downloaded model to run this")
	}
	e, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	var dot, norm float64
	for i, v := range e.Embed("photo of setting sun") {
		dot += float64(v) * settingSun[i]
		norm += settingSun[i] * settingSun[i]
	}
	if cos := dot / math.Sqrt(norm); cos < 0.995 {
		t.Errorf("similarity to Ente's own embedding = %.4f", cos)
	}
}

// rust/crates/photos/src/discover/text_embeddings.rs:358 @ e84bd5f5 (AGPL-3.0), "photo of setting sun".
var settingSun = [Dims]float64{
	9, 1, 6, -4, 7, -1, -11, 7, 10, 5, 5, -7, 1, -8, 6, 126, 2, -7, 9, -4, 2, 3, -6, 9, 1, -7, 5, 2, -7, -14, 7, 0,
	-9, -5, -10, 7, -2, 2, -1, 4, 8, 4, -7, -3, 1, -6, 1, 4, 0, 2, 1, 10, -12, 0, -7, 6, 3, -2, -3, 6, -1, 2, -1, -11,
	5, 9, 10, -2, 3, 1, 4, 8, -9, -11, 4, 2, -10, 8, 6, -9, -9, 0, 1, 1, -4, -16, -3, -10, -3, 1, 10, 4, -2, 8, -6, -4,
	4, -4, 7, 2, -2, -3, 3, -15, 9, 5, -17, 14, -1, -4, 7, -3, 10, 7, -4, 3, 0, 2, -6, 2, 4, -8, -7, -4, 1, 7, 10, -3,
	-1, 5, 15, -4, -9, 9, -10, -5, -11, -1, 6, -1, 6, -2, 2, -7, 15, -14, -1, -3, -10, 4, -8, -4, 1, -2, 0, -4, 7, -13, -5, -7,
	-4, -6, 8, 0, -5, -13, -4, -127, 4, 4, -3, 17, 6, -14, -11, 6, -3, -6, -2, -7, 3, 0, 12, 12, -5, 2, -3, -13, 5, 6, 2, -3,
	5, -9, -1, 1, -4, -22, -5, -3, 7, -10, 9, 2, 1, 10, 10, 0, -6, -2, 6, 5, -7, 3, 3, -4, 4, -4, 1, -5, -9, 10, 8, -2,
	2, -2, -7, 3, 10, 2, 4, 9, -7, -20, 0, 5, 0, 11, 15, 0, 8, 4, -4, 7, -17, 0, -14, -4, -20, -4, 4, -6, -1, 8, -8, 4,
	5, -3, 1, 2, -4, -6, 2, -6, 10, 14, -1, -1, 2, 7, 12, -7, 2, -4, -1, 9, 6, -5, -2, -6, 2, -9, -1, 1, 5, 9, -4, 11,
	0, 10, -8, 3, 5, 5, -3, 10, -4, 27, -4, 6, -4, -7, -10, -6, -3, 6, 4, 6, -11, 4, 17, -3, 4, 2, 5, 3, -13, 9, -17, 3,
	-1, -5, 2, 9, -20, 3, 8, 13, -1, 15, -1, 4, 1, 18, 0, 14, -4, 5, 19, 6, 0, 6, 4, -1, -1, 7, 5, 5, -7, 4, 2, 6,
	2, -2, 2, 3, -8, -6, -2, -2, -3, 4, -2, -8, 9, 8, 11, 9, 6, -5, 0, 3, -2, -3, 10, 1, 4, -5, -17, 1, 9, 3, -8, -3,
	0, 7, 2, -3, 0, -3, 21, -19, 11, -13, -4, -7, 6, -8, 8, -4, 10, -3, -5, -3, -1, 5, -11, 2, -7, 2, -11, -8, 0, -8, -2, 5,
	13, 2, -3, 3, 2, -4, -6, 0, 6, 3, -4, 8, 2, 4, 0, 0, -7, -4, -19, 12, 4, 8, -5, -8, -1, 0, -9, -13, -5, 2, -1, 15,
	0, -4, 0, 7, -2, 4, 3, -4, -1, 11, 9, 3, -8, 2, -11, 5, 4, -2, -10, 1, -4, -3, -5, 4, 1, 3, -1, 7, -7, 8, 18, 0,
	-2, -7, -1, -4, 3, -13, -29, 6, -7, -1, -11, 12, -5, -1, 2, 2, -9, -3, -4, -10, -4, 0, -3, -4, -2, -16, -2, -3, -15, 10, 6, 10,
}
