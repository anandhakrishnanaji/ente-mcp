// Ported from github.com/ente-io/ente rust/crates/ml/src/clip/tokenizer.rs @ e84bd5f5 (AGPL-3.0).
package clip

import (
	"fmt"
	"html"
	"regexp"
	"strings"
	"unicode/utf8"
)

const (
	tokenCount = 77                  // clip/mod.rs:16
	mergesEnd  = 49152 - 256 - 2 + 1 // tokenizer.rs:16
	sot, eot   = "<|startoftext|>", "<|endoftext|>"
	wordEnd    = "</w>"
)

// tokenizer.rs:18
var tokenPattern = regexp.MustCompile(`(?i)<\|startoftext\|>|<\|endoftext\|>|'s|'t|'re|'ve|'m|'ll|'d|[\p{L}]+|[\p{N}]|[^\s\p{L}\p{N}]+`)

type tokenizer struct {
	bytes [256]string // byte → printable rune, as in GPT-2's bytes_to_unicode
	ids   map[string]int
	ranks map[[2]string]int
}

func newTokenizer(vocab string) (*tokenizer, error) {
	lines := strings.SplitN(vocab, "\n", mergesEnd+1)
	if len(lines) < mergesEnd {
		return nil, fmt.Errorf("invalid clip vocab: want at least %d lines, got %d", mergesEnd, len(lines))
	}
	t := &tokenizer{ids: map[string]int{}, ranks: map[[2]string]int{}}
	n := 0
	add := func(s string) { t.ids[s] = n; n++ }

	// bytes_to_unicode (tokenizer.rs:288): printable bytes map to themselves and come first.
	var order, rest []string
	for b := range 256 {
		if b >= '!' && b <= '~' || b >= 0xA1 && b <= 0xAC || b >= 0xAE {
			t.bytes[b] = string(rune(b))
			order = append(order, t.bytes[b])
		} else {
			t.bytes[b] = string(rune(256 + len(rest)))
			rest = append(rest, t.bytes[b])
		}
	}
	order = append(order, rest...)
	for _, s := range order {
		add(s)
	}
	for _, s := range order {
		add(s + wordEnd)
	}
	for _, l := range lines[1:mergesEnd] {
		if p := strings.Fields(l); len(p) >= 2 {
			t.ranks[[2]string{p[0], p[1]}] = len(t.ranks)
			add(p[0] + p[1])
		}
	}
	add(sot)
	add(eot)
	return t, nil
}

// tokenize returns exactly tokenCount ids: start, text (truncated), end, zero padding.
func (t *tokenizer) tokenize(text string) []int {
	// shortcut: upstream also repairs mojibake (ftfy), port that if queries ever arrive mis-encoded.
	text = html.UnescapeString(html.UnescapeString(text))
	text = strings.ReplaceAll(text, "İ", "i\u0307") // full lowercasing, as Python and Rust do
	text = strings.ToLower(strings.Join(strings.Fields(text), " "))

	out := []int{t.ids[sot]}
	for _, word := range tokenPattern.FindAllString(text, -1) {
		for _, p := range t.bpe(word) {
			out = append(out, t.ids[p])
		}
	}
	out = append(out[:min(len(out), tokenCount-1)], t.ids[eot])
	return append(out, make([]int, tokenCount-len(out))...)
}

// bpe splits a word into vocabulary pieces, merging the best-ranked pair first.
func (t *tokenizer) bpe(word string) []string {
	if word == sot || word == eot {
		return []string{word}
	}
	var enc strings.Builder
	for i := range len(word) {
		enc.WriteString(t.bytes[word[i]])
	}
	parts := make([]string, 0, utf8.RuneCountInString(enc.String()))
	for _, r := range enc.String() {
		parts = append(parts, string(r))
	}
	parts[len(parts)-1] += wordEnd
	for {
		best, pair := len(t.ranks), [2]string{}
		for i := range len(parts) - 1 {
			p := [2]string{parts[i], parts[i+1]}
			if r, ok := t.ranks[p]; ok && r < best {
				best, pair = r, p
			}
		}
		if pair[0] == "" {
			return parts
		}
		merged := parts[:0]
		for i := 0; i < len(parts); i++ {
			if i+1 < len(parts) && parts[i] == pair[0] && parts[i+1] == pair[1] {
				merged = append(merged, pair[0]+pair[1])
				i++
			} else {
				merged = append(merged, parts[i])
			}
		}
		parts = merged
	}
}
