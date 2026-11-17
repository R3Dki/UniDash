package main

import (
	"bytes"
	"encoding/binary"
	"testing"
)

// unsnappy decodes a snappy block of literals and 2-byte-offset copies, all snappyEncode writes.
func unsnappy(t *testing.T, src []byte) []byte {
	n, k := binary.Uvarint(src)
	src = src[k:]
	var dst []byte
	for len(src) > 0 {
		tag := src[0]
		switch tag & 3 {
		case 0:
			l := int(tag >> 2)
			src = src[1:]
			if l >= 60 {
				nb := l - 59
				l = 0
				for i := range nb {
					l |= int(src[i]) << (8 * i)
				}
				src = src[nb:]
			}
			dst, src = append(dst, src[:l+1]...), src[l+1:]
		case 2:
			l, off := int(tag>>2)+1, int(binary.LittleEndian.Uint16(src[1:]))
			for range l {
				dst = append(dst, dst[len(dst)-off])
			}
			src = src[3:]
		default:
			t.Fatalf("tag %x", tag)
		}
	}
	if len(dst) != int(n) {
		t.Fatalf("length %d, want %d", len(dst), n)
	}
	return dst
}

func TestSnappyEncode(t *testing.T) {
	all := benchStreams()
	g := newGen(1, all, []int{0, 1, 2, 3, 100, 1599})
	var lines []byte
	for i := range 5000 { // ~1.3 MB: several 64 KB blocks, long matches, and the needle
		lines, _ = g.next(lines, 1_731_800_000_000_000_000, i%1000 == 7)
		lines = append(lines, '\n')
	}
	for _, src := range [][]byte{nil, []byte("a"), bytes.Repeat([]byte("abcd"), 100), lines} {
		enc := snappyEncode(src)
		if got := unsnappy(t, enc); !bytes.Equal(got, src) {
			t.Fatalf("round trip of %d bytes failed", len(src))
		}
		if len(src) > 1000 && len(enc) > len(src)/2 {
			t.Errorf("%d bytes compressed to only %d", len(src), len(enc))
		}
	}
	if !bytes.Contains(lines, []byte(needleID)) {
		t.Error("no needle")
	}
	if avg := len(lines) / 5000; avg < 150 || avg > 400 {
		t.Errorf("lines average %d bytes", avg)
	}
}
