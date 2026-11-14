package main

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strconv"
	"strings"
)

// loki decodes a push request: JSON, or protobuf (logproto.PushRequest) compressed with snappy.
func (c *rcvConfig) loki(body []byte, proto bool) ([]rcvEntry, error) {
	if proto {
		return c.lokiProto(body)
	}
	var req struct {
		Streams []struct {
			Stream map[string]string   `json:"stream"`
			Values [][]json.RawMessage `json:"values"`
		} `json:"streams"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		return nil, err
	}
	var es []rcvEntry
	for _, st := range req.Streams {
		base := c.lokiStream(st.Stream)
		for _, v := range st.Values {
			var ns, line string
			var meta map[string]string
			if len(v) < 2 || json.Unmarshal(v[0], &ns) != nil || json.Unmarshal(v[1], &line) != nil ||
				len(v) > 2 && json.Unmarshal(v[2], &meta) != nil {
				return nil, errors.New(`values must be ["<unix nanoseconds>", "line"] or ["<unix nanoseconds>", "line", {metadata}]`)
			}
			n, err := strconv.ParseInt(ns, 10, 64)
			if err != nil {
				return nil, fmt.Errorf("timestamp %q: %w", ns, err)
			}
			es = append(es, rcvLokiEntry(base, n, line, meta))
		}
	}
	return es, nil
}

// lokiStream is the part of each line a stream's labels give.
func (c *rcvConfig) lokiStream(labels map[string]string) rcvEntry {
	e := rcvEntry{Labels: maps.Clone(labels)}
	c.keep(&e)
	return e
}

func rcvLokiEntry(base rcvEntry, ns int64, line string, meta map[string]string) rcvEntry {
	e := base
	e.TS, e.Line = rcvNanos(ns), rcvCut(line)
	if len(meta) > 0 {
		e.Fields = maps.Clone(base.Fields)
		if e.Fields == nil {
			e.Fields = map[string]any{}
		}
		for k, v := range meta {
			e.Fields[k] = v
		}
	}
	return e
}

// lokiProto decodes PushRequest{streams=1: StreamAdapter{labels=1, entries=2: EntryAdapter{
// timestamp=1: Timestamp{seconds=1, nanos=2}, line=2, structuredMetadata=3: {name=1, value=2}}}}.
func (c *rcvConfig) lokiProto(body []byte) ([]rcvEntry, error) {
	raw, err := rcvSnappy(body, rcvMaxBody)
	if err != nil {
		return nil, err
	}
	var es []rcvEntry
	err = rcvPB(raw, func(num int, _ uint64, stream []byte) error {
		if num != 1 {
			return nil
		}
		var labels string
		var entries [][]byte
		if err := rcvPB(stream, func(num int, _ uint64, b []byte) error {
			switch num {
			case 1:
				labels = string(b)
			case 2:
				entries = append(entries, b)
			}
			return nil
		}); err != nil {
			return err
		}
		ls, err := rcvParseLabels(labels)
		if err != nil {
			return err
		}
		base := c.lokiStream(ls)
		for _, en := range entries {
			var ns int64
			var line string
			var meta map[string]string
			err := rcvPB(en, func(num int, _ uint64, b []byte) error {
				switch num {
				case 1:
					return rcvPB(b, func(num int, v uint64, _ []byte) error {
						switch num {
						case 1:
							ns += int64(v) * 1e9
						case 2:
							ns += int64(int32(v))
						}
						return nil
					})
				case 2:
					line = string(b)
				case 3:
					var k, v string
					if err := rcvPB(b, func(num int, _ uint64, b []byte) error {
						switch num {
						case 1:
							k = string(b)
						case 2:
							v = string(b)
						}
						return nil
					}); err != nil {
						return err
					}
					if meta == nil {
						meta = map[string]string{}
					}
					meta[k] = v
				}
				return nil
			})
			if err != nil {
				return err
			}
			es = append(es, rcvLokiEntry(base, ns, line, meta))
		}
		return nil
	})
	return es, err
}

// rcvParseLabels reads a Prometheus label set, {a="b", c="d"}.
func rcvParseLabels(s string) (map[string]string, error) {
	bad := fmt.Errorf("bad labels %q", s)
	s = strings.TrimSpace(s)
	if len(s) < 2 || s[0] != '{' || s[len(s)-1] != '}' {
		return nil, bad
	}
	s, m := s[1:len(s)-1], map[string]string{}
	for {
		if s = strings.TrimLeft(s, " ,"); s == "" {
			return m, nil
		}
		eq := strings.IndexByte(s, '=')
		if eq <= 0 || eq+1 >= len(s) || s[eq+1] != '"' {
			return nil, bad
		}
		i := eq + 2
		for ; i < len(s) && s[i] != '"'; i++ {
			if s[i] == '\\' {
				i++
			}
		}
		if i >= len(s) {
			return nil, bad
		}
		v, err := strconv.Unquote(s[eq+1 : i+1])
		if err != nil {
			return nil, bad
		}
		m[strings.TrimSpace(s[:eq])] = v
		s = s[i+1:]
	}
}

// rcvSnappy decodes a snappy block (not the framed format), refusing more than max bytes.
func rcvSnappy(src []byte, max int) ([]byte, error) {
	bad := errors.New("bad snappy data")
	n, k := binary.Uvarint(src)
	if k <= 0 || n > uint64(max) {
		return nil, bad
	}
	src, dst := src[k:], make([]byte, 0, n)
	for len(src) > 0 {
		tag := src[0]
		var length, offset int
		switch tag & 3 {
		case 0: // literal
			length, src = int(tag>>2), src[1:]
			if length >= 60 { // the length follows in 1 to 4 bytes
				nb := length - 59
				if len(src) < nb {
					return nil, bad
				}
				length = 0
				for i := range nb {
					length |= int(src[i]) << (8 * i)
				}
				src = src[nb:]
			}
			length++
			if length <= 0 || length > len(src) || len(dst)+length > int(n) {
				return nil, bad
			}
			dst, src = append(dst, src[:length]...), src[length:]
			continue
		case 1:
			if len(src) < 2 {
				return nil, bad
			}
			length, offset, src = 4+int(tag>>2&7), int(tag>>5)<<8|int(src[1]), src[2:]
		case 2:
			if len(src) < 3 {
				return nil, bad
			}
			length, offset, src = 1+int(tag>>2), int(binary.LittleEndian.Uint16(src[1:])), src[3:]
		case 3:
			if len(src) < 5 {
				return nil, bad
			}
			length, offset, src = 1+int(tag>>2), int(binary.LittleEndian.Uint32(src[1:])), src[5:]
		}
		if offset <= 0 || offset > len(dst) || len(dst)+length > int(n) {
			return nil, bad
		}
		for range length { // byte by byte: a copy may overlap what it writes
			dst = append(dst, dst[len(dst)-offset])
		}
	}
	if len(dst) != int(n) {
		return nil, bad
	}
	return dst, nil
}
