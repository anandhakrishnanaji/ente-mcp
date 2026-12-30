package clip

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
)

var errONNX = errors.New("malformed ONNX file")

// tensor is an ONNX initializer: raw little-endian bytes, or one scalar in num.
type tensor struct {
	dims []int
	raw  []byte
	num  float64
}

// readONNX returns the model's initializers and, in graph order, the names of
// the constant matrices it multiplies by. Field numbers: onnx/onnx.proto.
func readONNX(b []byte) (map[string]tensor, []string, error) {
	inits := map[string]tensor{}
	var muls [][]string
	err := fields(b, func(f int, _ uint64, graph []byte) error {
		if f != 7 { // ModelProto.graph
			return nil
		}
		return fields(graph, func(f int, _ uint64, v []byte) error {
			switch f {
			case 1: // GraphProto.node
				var op string
				var in []string
				err := fields(v, func(f int, _ uint64, v []byte) error {
					switch f {
					case 1:
						in = append(in, string(v))
					case 4:
						op = string(v)
					}
					return nil
				})
				if (op == "MatMul" || op == "MatMulInteger") && len(in) >= 2 {
					muls = append(muls, in)
				}
				return err
			case 5: // GraphProto.initializer
				name, t, err := readTensor(v)
				inits[name] = t
				return err
			}
			return nil
		})
	})
	var weights []string
	for _, in := range muls {
		if _, ok := inits[in[1]]; ok { // otherwise it multiplies two activations
			weights = append(weights, in[1])
		}
	}
	return inits, weights, err
}

func readTensor(b []byte) (name string, t tensor, err error) {
	err = fields(b, func(f int, n uint64, v []byte) error {
		switch f {
		case 1: // dims
			t.dims = append(t.dims, int(n))
		case 4: // float_data, packed
			if len(v) != 4 {
				return errONNX
			}
			t.num = float64(math.Float32frombits(binary.LittleEndian.Uint32(v)))
		case 5: // int32_data, packed
			n, k := binary.Uvarint(v)
			if k != len(v) {
				return errONNX
			}
			t.num = float64(int32(n))
		case 8:
			name = string(v)
		case 9:
			t.raw = v
		}
		return nil
	})
	return name, t, err
}

func (t tensor) floats(n int) ([]float32, error) {
	if len(t.raw) != 4*n {
		return nil, fmt.Errorf("%w: want %d floats, got %d bytes", errONNX, n, len(t.raw))
	}
	out := make([]float32, n)
	for i := range out {
		out[i] = math.Float32frombits(binary.LittleEndian.Uint32(t.raw[4*i:]))
	}
	return out, nil
}

// fields walks one protobuf message, calling fn with a varint or a byte slice.
func fields(b []byte, fn func(field int, n uint64, v []byte) error) error {
	for len(b) > 0 {
		tag, k := binary.Uvarint(b)
		if k <= 0 {
			return errONNX
		}
		b = b[k:]
		var n uint64
		var v []byte
		size := 0
		switch tag & 7 {
		case 0:
			if n, k = binary.Uvarint(b); k <= 0 {
				return errONNX
			}
			b = b[k:]
		case 1:
			size = 8
		case 2:
			l, k := binary.Uvarint(b)
			if k <= 0 || l > uint64(len(b)-k) {
				return errONNX
			}
			b, size = b[k:], int(l)
		case 5:
			size = 4
		default:
			return errONNX
		}
		if size > len(b) {
			return errONNX
		}
		v, b = b[:size], b[size:]
		if err := fn(int(tag>>3), n, v); err != nil {
			return err
		}
	}
	return nil
}
