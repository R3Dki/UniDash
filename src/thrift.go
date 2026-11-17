package unidash

// thrift.go: reading Thrift's binary and compact protocols, for Jaeger. Values come out as a tree: a struct is a
// thriftStruct (field id to value), a list or set []any, a map []any of keys and values in turn, a bool bool, an
// integer int64, a double float64, a string or binary []byte (pointing into the input).

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
)

type thriftStruct map[int16]any

type thriftReader struct {
	b       []byte
	compact bool
	depth   int
	values  int // structs and list elements read, held to the limits: an empty one takes a byte, decoded far more
}

// counted counts one struct or list element.
func (r *thriftReader) counted() error {
	if r.values++; r.values > rcvLim().values() {
		return fmt.Errorf("over %d Thrift structs and list elements: send smaller batches", rcvLim().values())
	}
	return nil
}

var errThrift = errors.New("bad thrift")

// Binary protocol type ids; compact's are mapped to them.
const (
	thStop   = 0
	thBool   = 2
	thByte   = 3
	thDouble = 4
	thI16    = 6
	thI32    = 8
	thI64    = 10
	thString = 11
	thStruct = 12
	thMap    = 13
	thSet    = 14
	thList   = 15
)

// thCompact maps compact type ids to binary ones; in a field header, 1 and 2 are the bool's value too.
var thCompact = [...]byte{thStop, thBool, thBool, thByte, thI16, thI32, thI64, thDouble, thString, thList, thSet, thMap, thStruct}

func (r *thriftReader) take(n int) ([]byte, error) {
	if n < 0 || n > len(r.b) {
		return nil, errThrift
	}
	b := r.b[:n]
	r.b = r.b[n:]
	return b, nil
}

func (r *thriftReader) byte() (byte, error) {
	b, err := r.take(1)
	if err != nil {
		return 0, err
	}
	return b[0], nil
}

func (r *thriftReader) uvarint() (uint64, error) {
	v, n := binary.Uvarint(r.b)
	if n <= 0 {
		return 0, errThrift
	}
	r.b = r.b[n:]
	return v, nil
}

// int reads an i16, i32 or i64: big-endian in binary, zigzag varints in compact.
func (r *thriftReader) int(t byte) (int64, error) {
	if r.compact {
		v, err := r.uvarint()
		return int64(v>>1) ^ -int64(v&1), err
	}
	n := map[byte]int{thI16: 2, thI32: 4, thI64: 8}[t]
	b, err := r.take(n)
	if err != nil {
		return 0, err
	}
	var v uint64
	for _, c := range b {
		v = v<<8 | uint64(c)
	}
	return int64(v) << (64 - 8*n) >> (64 - 8*n), nil // sign-extended
}

// size reads a string's or a collection's length, which can't be more than the bytes left (each element takes one at least).
func (r *thriftReader) size() (int, error) {
	var n int64
	var err error
	if r.compact {
		var u uint64
		u, err = r.uvarint()
		n = int64(min(u, math.MaxInt32+1))
	} else {
		n, err = r.int(thI32)
	}
	if err != nil || n < 0 || n > int64(len(r.b)) {
		return 0, errThrift
	}
	return int(n), nil
}

func (r *thriftReader) str() ([]byte, error) {
	n, err := r.size()
	if err != nil {
		return nil, err
	}
	return r.take(n)
}

func (r *thriftReader) value(t byte) (any, error) {
	switch t {
	case thBool:
		b, err := r.byte()
		return b == 1, err
	case thByte:
		b, err := r.byte()
		return int64(int8(b)), err
	case thI16, thI32, thI64:
		return r.int(t)
	case thDouble:
		b, err := r.take(8)
		if err != nil {
			return nil, err
		}
		if r.compact {
			return math.Float64frombits(binary.LittleEndian.Uint64(b)), nil
		}
		return math.Float64frombits(binary.BigEndian.Uint64(b)), nil
	case thString:
		return r.str()
	case thStruct:
		return r.structure()
	case thList, thSet, thMap:
		return r.collection(t)
	}
	return nil, errThrift
}

// collection reads a list, a set or a map (as keys and values in turn).
func (r *thriftReader) collection(t byte) (any, error) {
	if r.depth++; r.depth > 32 {
		return nil, errThrift
	}
	defer func() { r.depth-- }()
	var types []byte
	var n int
	var err error
	switch {
	case t != thMap && r.compact:
		h, err := r.byte()
		if err != nil {
			return nil, err
		}
		types, n = []byte{h & 15}, int(h>>4)
		if n == 15 {
			if n, err = r.size(); err != nil {
				return nil, err
			}
		}
	case t != thMap:
		if types, err = r.take(1); err == nil {
			n, err = r.size()
		}
	case r.compact:
		if n, err = r.size(); err == nil && n > 0 {
			var h byte
			h, err = r.byte()
			types = []byte{h >> 4, h & 15}
		}
	default:
		if types, err = r.take(2); err == nil {
			n, err = r.size()
		}
	}
	if err != nil {
		return nil, err
	}
	for i, x := range types {
		if r.compact {
			if int(x) >= len(thCompact) {
				return nil, errThrift
			}
			types[i] = thCompact[x]
		}
	}
	var out []any // grown as elements come: n is only what the sender claims
	for range n {
		for _, x := range types {
			if x != thStruct { // structs count themselves
				if err := r.counted(); err != nil {
					return nil, err
				}
			}
			v, err := r.value(x)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		}
	}
	return out, nil
}

func (r *thriftReader) structure() (thriftStruct, error) {
	if r.depth++; r.depth > 32 {
		return nil, errThrift
	}
	defer func() { r.depth-- }()
	if err := r.counted(); err != nil {
		return nil, err
	}
	s := thriftStruct{}
	var id int16
	for {
		h, err := r.byte()
		if err != nil || h == thStop {
			return s, err
		}
		t := h
		if r.compact {
			if d := h >> 4; d != 0 {
				id += int16(d)
			} else {
				v, err := r.int(thI16)
				if err != nil {
					return nil, err
				}
				id = int16(v)
			}
			if t = h & 15; t == 1 || t == 2 { // a bool, its value in its type
				s[id] = t == 1
				continue
			}
			if int(t) >= len(thCompact) {
				return nil, errThrift
			}
			t = thCompact[t]
		} else {
			v, err := r.int(thI16)
			if err != nil {
				return nil, err
			}
			id = int16(v)
		}
		if s[id], err = r.value(t); err != nil {
			return nil, err
		}
	}
}

// message reads a call's header and gives the method's name; its arguments, a struct, follow.
func (r *thriftReader) message() (string, error) {
	if r.compact {
		h, err := r.take(2)
		if err != nil || h[0] != 0x82 || h[1]&31 != 1 {
			return "", errors.New("not a Thrift compact message")
		}
		if _, err := r.uvarint(); err != nil { // sequence id
			return "", err
		}
		name, err := r.str()
		return string(name), err
	}
	v, err := r.int(thI32)
	if err != nil {
		return "", err
	}
	var name []byte
	if v < 0 { // strict: version, then the name
		if uint32(v)&0xffff0000 != 0x80010000 {
			return "", errors.New("not a Thrift binary message")
		}
		name, err = r.str()
	} else { // old: the name, then the type
		if name, err = r.take(int(v)); err == nil {
			_, err = r.byte()
		}
	}
	if err == nil {
		_, err = r.int(thI32) // sequence id
	}
	return string(name), err
}
