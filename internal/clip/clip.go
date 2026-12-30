// Package clip turns a search phrase into the CLIP embedding Ente's clients
// compare with their image embeddings. It runs the text encoder of
// MobileCLIP-S2, the exact file the clients use, in plain Go.
//
// The model isn't part of this repo: Apple licenses it separately, so users
// download it themselves (INSTALL.md).
package clip

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"sync"
)

// Dims is the embedding size (rust/crates/photos/src/ml_db/queries/clip.rs:13).
const Dims = 512

// File names and checksums: rust/crates/ml/src/assets.rs:14-23.
const (
	ModelFile = "mobileclip_s2_text_opset18_quant.onnx"
	VocabFile = "bpe_simple_vocab_16e6.txt"
	modelSum  = "d92f33dfcff83077fc2e0d3414250710efbb51795dfd89767bdbefb5fdc47322"
	vocabSum  = "67603cfda2e032ad77b5f8808af37789d590db664b26df8705d2bf8b3c553fc8"
)

// The network's shape, read from the model file's graph.
const (
	layers, heads, headDim = 12, 8, Dims / 8
	hidden                 = 4 * Dims
	vocabSize              = 49408
)

// Encoder is safe for concurrent use.
type Encoder struct {
	tok       *tokenizer
	embed     []byte // vocabSize×Dims, uint8
	embScale  float32
	embZero   float32
	positions []float32
	layers    [layers]layer
	norm      layerNorm
	proj      matrix
}

type layer struct {
	norm1, norm2                       layerNorm
	qkv, out, up, down                 matrix
	qkvBias, outBias, upBias, downBias []float32
}

type layerNorm struct{ scale, bias []float32 }

// matrix is in×out, row-major. Exactly one of q (int8 weights) and f is set.
type matrix struct {
	in, out int
	q       []byte
	scale   float32
	f       []float32
}

// Load reads the model and vocabulary from dir and checks them against Ente's checksums.
func Load(dir string) (*Encoder, error) {
	vocab, err := readChecked(dir, VocabFile, vocabSum)
	if err != nil {
		return nil, err
	}
	model, err := readChecked(dir, ModelFile, modelSum)
	if err != nil {
		return nil, err
	}
	tok, err := newTokenizer(string(vocab))
	if err != nil {
		return nil, err
	}
	return build(tok, model)
}

func readChecked(dir, name, sum string) ([]byte, error) {
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		return nil, err
	}
	if s := sha256.Sum256(b); hex.EncodeToString(s[:]) != sum {
		return nil, fmt.Errorf("%s: checksum mismatch, download it again", name)
	}
	return b, nil
}

func build(tok *tokenizer, model []byte) (*Encoder, error) {
	inits, muls, err := readONNX(model)
	if err != nil {
		return nil, err
	}
	if len(muls) != 4*layers+1 {
		return nil, fmt.Errorf("%w: %d weight matrices", errONNX, len(muls))
	}
	const root = "original_model.text_encoder."
	floats := func(name string, n int) []float32 {
		v, e := inits[name].floats(n)
		if e != nil && err == nil {
			err = fmt.Errorf("%s: %w", name, e)
		}
		return v
	}
	norm := func(name string) layerNorm {
		return layerNorm{floats(name+".weight", Dims), floats(name+".bias", Dims)}
	}
	next := func(in, out int) matrix { // the exporter's matrix names are arbitrary, their order isn't
		name := muls[0]
		muls = muls[1:]
		t, base := inits[name], name[:max(0, len(name)-len("_quantized"))]
		if len(t.raw) == 4*in*out {
			return matrix{in: in, out: out, f: floats(name, in*out)}
		}
		if (len(t.raw) != in*out || inits[base+"_zero_point"].num != 0) && err == nil {
			err = fmt.Errorf("%w: unexpected matrix %s", errONNX, name)
		}
		return matrix{in: in, out: out, q: t.raw, scale: float32(inits[base+"_scale"].num)}
	}

	e := &Encoder{
		tok:       tok,
		embed:     inits[root+"embedding_layer.weight_quantized"].raw,
		embScale:  float32(inits[root+"embedding_layer.weight_scale"].num),
		embZero:   float32(inits[root+"embedding_layer.weight_zero_point"].num),
		positions: floats("onnx::Add_1587", tokenCount*Dims),
	}
	for i := range e.layers {
		p := fmt.Sprintf("%stransformer.%d.", root, i)
		e.layers[i] = layer{
			norm1: norm(p + "pre_norm_mha.0"), norm2: norm(p + "pre_norm_ffn.0"),
			qkv: next(Dims, 3*Dims), out: next(Dims, Dims), up: next(Dims, hidden), down: next(hidden, Dims),
			qkvBias:  floats(p+"pre_norm_mha.1.qkv_proj.bias", 3*Dims),
			outBias:  floats(p+"pre_norm_mha.1.out_proj.bias", Dims),
			upBias:   floats(p+"pre_norm_ffn.1.bias", hidden),
			downBias: floats(p+"pre_norm_ffn.4.bias", Dims),
		}
	}
	e.norm, e.proj = norm(root+"final_layer_norm"), next(Dims, Dims)
	if err == nil && len(e.embed) != vocabSize*Dims {
		err = fmt.Errorf("%w: embedding table", errONNX)
	}
	return e, err
}

// Embed returns the L2-normalised embedding of a phrase.
func (e *Encoder) Embed(text string) []float32 {
	ids := e.tok.tokenize(text)
	x := make([]float32, tokenCount*Dims)
	end := 0
	for i, id := range ids {
		if id > ids[end] {
			end = i // ArgMax: the end token has the highest id
		}
		for j, v := range e.embed[id*Dims : (id+1)*Dims] {
			x[i*Dims+j] = (float32(v)-e.embZero)*e.embScale + e.positions[i*Dims+j]
		}
	}
	for i := range e.layers {
		l := &e.layers[i]
		add(x, l.out.mul(attention(l.qkv.mul(l.norm1.apply(x), l.qkvBias)), l.outBias))
		h := l.up.mul(l.norm2.apply(x), l.upBias)
		parallel(tokenCount, func(t int) {
			for i, v := range h[t*hidden : (t+1)*hidden] { // GELU
				h[t*hidden+i] = v * float32(0.5+0.5*math.Erf(float64(v)/math.Sqrt2))
			}
		})
		add(x, l.down.mul(h, l.downBias))
	}
	out := e.proj.mul(e.norm.apply(x)[end*Dims:(end+1)*Dims], make([]float32, Dims))
	// rust/crates/ml/src/postprocess.rs:105 l2_normalize
	var sum float64
	for _, v := range out {
		sum += float64(v) * float64(v)
	}
	for i := range out {
		out[i] /= float32(math.Sqrt(sum))
	}
	return out
}

func add(x, y []float32) {
	for i, v := range y {
		x[i] += v
	}
}

func (n layerNorm) apply(x []float32) []float32 {
	out := make([]float32, len(x))
	for t := 0; t < len(x); t += Dims {
		row := x[t : t+Dims]
		var mean, variance float64
		for _, v := range row {
			mean += float64(v)
		}
		mean /= Dims
		for _, v := range row {
			variance += (float64(v) - mean) * (float64(v) - mean)
		}
		inv := 1 / math.Sqrt(variance/Dims+1e-5)
		for i, v := range row {
			out[t+i] = float32((float64(v)-mean)*inv)*n.scale[i] + n.bias[i]
		}
	}
	return out
}

// attention is multi-head self-attention over rows of [q k v]. The model has
// no mask, so padding tokens take part.
func attention(qkv []float32) []float32 {
	out := make([]float32, tokenCount*Dims)
	parallel(tokenCount, func(t int) {
		var w [tokenCount]float64
		for h := range heads {
			at := func(tok, part int) []float32 {
				o := (tok*3+part)*Dims + h*headDim
				return qkv[o : o+headDim]
			}
			q, peak := at(t, 0), math.Inf(-1)
			for s := range w {
				var dot float32
				for i, v := range at(s, 1) {
					dot += q[i] * v
				}
				w[s] = float64(dot) / 8 // √headDim
				peak = max(peak, w[s])
			}
			var sum float64
			for s := range w {
				w[s] = math.Exp(w[s] - peak)
				sum += w[s]
			}
			dst := out[t*Dims+h*headDim:][:headDim]
			for s := range w {
				a := float32(w[s] / sum)
				for i, v := range at(s, 2) {
					dst[i] += a * v
				}
			}
		}
	})
	return out
}

// mul returns x·m + bias for each row of x.
func (m matrix) mul(x, bias []float32) []float32 {
	rows := len(x) / m.in
	out := make([]float32, rows*m.out)
	if m.f != nil {
		parallel(rows, func(r int) {
			dst := out[r*m.out : (r+1)*m.out]
			copy(dst, bias)
			for i, v := range x[r*m.in : (r+1)*m.in] {
				for j, w := range m.f[i*m.out : (i+1)*m.out] {
					dst[j] += v * w
				}
			}
		})
		return out
	}
	// ONNX DynamicQuantizeLinear, then MatMulInteger.
	var lo, hi float32
	for _, v := range x {
		lo, hi = min(lo, v), max(hi, v)
	}
	scale := (hi - lo) / 255
	if scale == 0 {
		scale = 1
	}
	zero := math.RoundToEven(float64(-lo / scale))
	parallel(rows, func(r int) {
		var q [hidden]int32
		for i, v := range x[r*m.in : (r+1)*m.in] {
			q[i] = int32(min(255, max(0, math.RoundToEven(float64(v/scale))+zero)) - zero)
		}
		acc := make([]int32, m.out)
		for i := 0; i < m.in; i += 4 { // m.in is a multiple of 4
			a, b, c, d := q[i], q[i+1], q[i+2], q[i+3]
			w := m.q[i*m.out : (i+4)*m.out]
			w0, w1, w2, w3 := w[:len(acc)], w[m.out:][:len(acc)], w[2*m.out:][:len(acc)], w[3*m.out:][:len(acc)]
			for j := range acc {
				acc[j] += a*int32(int8(w0[j])) + b*int32(int8(w1[j])) + c*int32(int8(w2[j])) + d*int32(int8(w3[j]))
			}
		}
		for j, v := range acc {
			out[r*m.out+j] = float32(v)*scale*m.scale + bias[j]
		}
	})
	return out
}

// parallel runs f(0..n-1) across the CPUs.
func parallel(n int, f func(int)) {
	workers := min(n, runtime.GOMAXPROCS(0))
	var wg sync.WaitGroup
	for w := range workers {
		wg.Go(func() {
			for i := w; i < n; i += workers {
				f(i)
			}
		})
	}
	wg.Wait()
}
