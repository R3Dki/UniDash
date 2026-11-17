package main

// wire.go: what goes over the network. Pushes are Loki's protobuf PushRequest compressed with snappy, as Promtail
// and Alloy send them; tails are Loki's websocket (/loki/api/v1/tail) or UniDash's server-sent events
// (/api/query/tail), as UniDash has no websocket tail.

import (
	"bufio"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// A batch is lines waiting to be pushed: their bytes in one arena, each with its stream and time.
type batch struct {
	arena []byte
	lines []batchLine
	bytes int // of lines, the raw volume
}

type batchLine struct {
	stream   int
	from, to int
	ts       int64
}

func (b *batch) reset() { b.arena, b.lines, b.bytes = b.arena[:0], b.lines[:0], 0 }

// pushRequest encodes the batch as PushRequest{streams=1: StreamAdapter{labels=1, entries=2: EntryAdapter{
// timestamp=1: Timestamp{seconds=1, nanos=2}, line=2}}}, snappy-compressed. ts (when not nil) dates each line instead.
func (b *batch) pushRequest(streams []benchStream, ts func(i int) int64) []byte {
	byStream := map[int][]int{}
	var order []int
	for i, l := range b.lines {
		if byStream[l.stream] == nil {
			order = append(order, l.stream)
		}
		byStream[l.stream] = append(byStream[l.stream], i)
	}
	var req, st, en, tsb []byte
	for _, s := range order {
		st = pbBytes(st[:0], 1, []byte(streams[s].labels))
		for _, i := range byStream[s] {
			l := b.lines[i]
			t := l.ts
			if ts != nil {
				t = ts(i)
			}
			tsb = pbVarint(pbVarint(tsb[:0], 1, uint64(t/1e9)), 2, uint64(t%1e9))
			en = pbBytes(pbBytes(en[:0], 1, tsb), 2, b.arena[l.from:l.to])
			st = pbBytes(st, 2, en)
		}
		req = pbBytes(req, 1, st)
	}
	return snappyEncode(req)
}

func pbVarint(b []byte, field int, v uint64) []byte {
	return binary.AppendUvarint(binary.AppendUvarint(b, uint64(field)<<3), v)
}

func pbBytes(b []byte, field int, v []byte) []byte {
	b = binary.AppendUvarint(binary.AppendUvarint(b, uint64(field)<<3|2), uint64(len(v)))
	return append(b, v...)
}

// snappyEncode compresses src as a snappy block (not the framed format): greedy matches of 4 bytes or more found by
// a hash table, in 64 KB blocks so every offset fits a 2-byte copy.
func snappyEncode(src []byte) []byte {
	dst := binary.AppendUvarint(make([]byte, 0, len(src)/2+16), uint64(len(src)))
	var table [1 << 14]int32
	for len(src) > 0 {
		blk := src[:min(len(src), 1<<16)]
		src = src[len(blk):]
		clear(table[:])
		lit := 0
		for i := 0; i+4 <= len(blk); {
			v := binary.LittleEndian.Uint32(blk[i:])
			h := v * 0x1e35a7bd >> 18
			c := int(table[h]) - 1
			table[h] = int32(i + 1)
			if c < 0 || binary.LittleEndian.Uint32(blk[c:]) != v {
				i++
				continue
			}
			n := 4
			for i+n < len(blk) && blk[c+n] == blk[i+n] {
				n++
			}
			dst = snappyLiteral(dst, blk[lit:i])
			for off, left := i-c, n; left > 0; left -= 64 { // copy with a 2-byte offset: 1 to 64 bytes each
				k := min(left, 64)
				dst = append(dst, byte(k-1)<<2|2, byte(off), byte(off>>8))
			}
			i += n
			lit = i
		}
		dst = snappyLiteral(dst, blk[lit:])
	}
	return dst
}

func snappyLiteral(dst, lit []byte) []byte {
	for len(lit) > 0 {
		n := min(len(lit), 1<<16)
		switch {
		case n <= 60:
			dst = append(dst, byte(n-1)<<2)
		case n <= 256:
			dst = append(dst, 60<<2, byte(n-1))
		default:
			dst = append(dst, 61<<2, byte(n-1), byte((n-1)>>8))
		}
		dst = append(dst, lit[:n]...)
		lit = lit[n:]
	}
	return dst
}

// ---- tails

// tailLoki follows query over Loki's websocket tail, sending each line's time to got until the connection ends.
// ready is closed once the server accepted the tail.
func tailLoki(base, query string, ready chan<- struct{}, got func(ts int64), dropped func(n int)) error {
	u, _ := url.Parse(base)
	conn, err := net.Dial("tcp", u.Host)
	if err != nil {
		return err
	}
	defer conn.Close()
	key := make([]byte, 16)
	rand.Read(key)
	fmt.Fprintf(conn, "GET /loki/api/v1/tail?limit=5000&query=%s HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n"+
		"Sec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\n\r\n", url.QueryEscape(query), u.Host, base64.StdEncoding.EncodeToString(key))
	r := bufio.NewReaderSize(conn, 1<<20)
	resp, err := http.ReadResponse(r, nil)
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		b, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("tail: %s %s", resp.Status, b)
	}
	close(ready)
	var msg []byte
	for {
		var h [2]byte
		if _, err := io.ReadFull(r, h[:]); err != nil {
			return err
		}
		n := uint64(h[1] & 127)
		switch n {
		case 126:
			var x [2]byte
			io.ReadFull(r, x[:])
			n = uint64(binary.BigEndian.Uint16(x[:]))
		case 127:
			var x [8]byte
			io.ReadFull(r, x[:])
			n = binary.BigEndian.Uint64(x[:])
		}
		payload := make([]byte, n)
		if _, err := io.ReadFull(r, payload); err != nil {
			return err
		}
		switch op := h[0] & 15; op {
		case 8:
			return errors.New("closed by the server")
		case 9: // ping: pong back, masked as clients must
			mask := []byte{1, 2, 3, 4}
			fr := append([]byte{0x8A, 0x80 | byte(len(payload))}, mask...)
			for i, c := range payload {
				fr = append(fr, c^mask[i%4])
			}
			conn.Write(fr)
			continue
		case 0, 1, 2:
			msg = append(msg, payload...)
		}
		if h[0]&0x80 == 0 { // more fragments
			continue
		}
		var m struct {
			Streams []struct {
				Values [][2]string `json:"values"`
			} `json:"streams"`
			Dropped []json.RawMessage `json:"dropped_entries"` // lines Loki's tail left out: it couldn't keep up
		}
		if err := json.Unmarshal(msg, &m); err != nil {
			return fmt.Errorf("tail message: %w", err)
		}
		dropped(len(m.Dropped))
		for _, s := range m.Streams {
			for _, v := range s.Values {
				ts, _ := strconv.ParseInt(v[0], 10, 64)
				got(ts)
			}
		}
		msg = msg[:0]
	}
}

// tailUniDash follows query over UniDash's /api/query/tail (server-sent events).
func tailUniDash(base, token, query string, ready chan<- struct{}, got func(ts int64)) error {
	req, _ := http.NewRequest("GET", base+"/api/query/tail?q="+url.QueryEscape(query), nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		b, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("tail: %s %s", resp.Status, b)
	}
	close(ready)
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		data, ok := strings.CutPrefix(sc.Text(), "data: ")
		if !ok {
			continue
		}
		var l struct{ TS int64 }
		if json.Unmarshal([]byte(data), &l) == nil {
			got(l.TS)
		}
	}
	return sc.Err()
}
