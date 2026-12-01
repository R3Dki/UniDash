package unidash

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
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
	if err := rcvUnmarshal(body, &req); err != nil {
		return nil, err
	}
	var es []rcvEntry
	spent := 0 // as otlp counts it
	for _, st := range req.Streams {
		base, size := c.lokiStream(st.Stream)
		for _, v := range st.Values {
			var ns, line string
			var meta map[string]string
			if len(v) < 2 || rcvJSONString(v[0], &ns) != nil || rcvJSONString(v[1], &line) != nil ||
				len(v) > 2 && json.Unmarshal(v[2], &meta) != nil {
				return nil, errors.New(`values must be ["<unix nanoseconds>", "line"] or ["<unix nanoseconds>", "line", {metadata}]`)
			}
			n, err := strconv.ParseInt(ns, 10, 64)
			if err != nil {
				return nil, fmt.Errorf("timestamp %q: %w", ns, err)
			}
			if err := rcvSpend(&spent, size+len(line), len(es)); err != nil {
				return nil, err
			}
			es = append(es, rcvLokiEntry(base, n, line, meta))
		}
	}
	return es, nil
}

// rcvJSONString is json.Unmarshal of raw into s, without its machinery for the strings most values are: valid UTF-8
// without control characters, escapes of one character (\", \\, \/, \b, \f, \n, \r, \t) at most.
func rcvJSONString(raw []byte, s *string) error {
	n := len(raw)
	if n < 2 || raw[0] != '"' || raw[n-1] != '"' || !utf8.Valid(raw) {
		return json.Unmarshal(raw, s)
	}
	in, escapes := raw[1:n-1], 0
	for i := 0; i < len(in); i++ {
		if c := in[i]; c < 0x20 || c == '"' {
			return json.Unmarshal(raw, s)
		} else if c == '\\' {
			if i++; i == len(in) || rcvUnescape[in[i]] == 0 { // \u, or not JSON
				return json.Unmarshal(raw, s)
			}
			escapes++
		}
	}
	if escapes == 0 {
		*s = string(in)
		return nil
	}
	var b strings.Builder
	b.Grow(len(in) - escapes)
	for i := 0; i < len(in); i++ {
		if c := in[i]; c != '\\' {
			b.WriteByte(c)
		} else {
			i++
			b.WriteByte(rcvUnescape[in[i]])
		}
	}
	*s = b.String()
	return nil
}

// rcvUnescape is what each JSON escape of one character stands for (0: it isn't one).
var rcvUnescape = [256]byte{'"': '"', '\\': '\\', '/': '/', 'b': '\b', 'f': '\f', 'n': '\n', 'r': '\r', 't': '\t'}

// lokiStream is the part of each line a stream's labels give, which its lines share, and how many bytes it prints as.
// It takes labels, the decoder's own.
func (c *rcvConfig) lokiStream(labels map[string]string) (rcvEntry, int) {
	e := rcvEntry{Labels: labels}
	c.keep(&e)
	n, _ := e.jsonLen()
	return e, n
}

// rcvSpend counts an entry of n bytes (with what it shares) against what a request may print as, and the entries
// before it against the lines it may hold (rcvLimits).
func rcvSpend(spent *int, n, before int) error {
	if *spent += n + 64; *spent > rcvLim().Out {
		return errRcvOut
	}
	if before >= rcvLim().Items {
		return errRcvItems
	}
	return nil
}

func rcvLokiEntry(base rcvEntry, ns int64, line string, meta map[string]string) rcvEntry {
	e := base
	e.ns, e.Line = ns, rcvCut(line)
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

// rcvRaws are buffers for decompressed Loki pushes, reused: the entries made of one copy what they keep.
var rcvRaws = sync.Pool{New: func() any { return new([]byte) }}

// lokiProto decodes PushRequest{streams=1: StreamAdapter{labels=1, entries=2: EntryAdapter{
// timestamp=1: Timestamp{seconds=1, nanos=2}, line=2, structuredMetadata=3: {name=1, value=2}}}}.
func (c *rcvConfig) lokiProto(body []byte) ([]rcvEntry, error) {
	buf := rcvRaws.Get().(*[]byte)
	raw, err := rcvSnappyTo(*buf, body, rcvMaxBody)
	defer func() {
		if cap(raw) > cap(*buf) && cap(raw) <= 4<<20 { // the usual pushes' (1 MB batches); bigger ones aren't held
			*buf = raw
		}
		rcvRaws.Put(buf)
	}()
	if err != nil {
		return nil, err
	}
	n := 0 // entries, counted first so es is made once; the walk below finds what's wrong, in its order
	rcvPB(raw, func(num int, _ uint64, stream []byte) error {
		if num == 1 {
			rcvPB(stream, func(num int, _ uint64, _ []byte) error {
				if num == 2 {
					n++
				}
				return nil
			})
		}
		return nil
	})
	es := make([]rcvEntry, 0, min(n, rcvLim().Items))
	spent, entries := 0, 0
	var ens [][]byte // a stream's entries
	err = rcvPB(raw, func(num int, _ uint64, stream []byte) error {
		if num != 1 {
			return nil
		}
		var labels string
		ens = ens[:0]
		if err := rcvPB(stream, func(num int, _ uint64, b []byte) error {
			switch num {
			case 1:
				labels = string(b)
			case 2:
				if entries++; entries > rcvLim().Items {
					return errRcvItems
				}
				ens = append(ens, b)
			}
			return nil
		}); err != nil {
			return err
		}
		ls, err := rcvParseLabels(labels)
		if err != nil {
			return err
		}
		base, size := c.lokiStream(ls)
		for _, en := range ens {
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
			if err == nil {
				err = rcvSpend(&spent, size+len(line), len(es))
			}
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
func rcvSnappy(src []byte, max int) ([]byte, error) { return rcvSnappyTo(nil, src, max) }

// rcvSnappyTo is rcvSnappy into buf's memory, when it's big enough.
func rcvSnappyTo(buf, src []byte, max int) ([]byte, error) {
	bad := errors.New("bad snappy data")
	n, k := binary.Uvarint(src)
	if k <= 0 || n > uint64(max) {
		return nil, bad
	}
	src, dst := src[k:], buf[:0]
	if cap(dst) < int(n) {
		dst = make([]byte, 0, n)
	}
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
		for length > 0 { // at most offset bytes at a time: a copy may overlap what it writes
			from := len(dst) - offset
			k := min(length, offset)
			dst, length = append(dst, dst[from:from+k]...), length-k
		}
	}
	if len(dst) != int(n) {
		return nil, bad
	}
	return dst, nil
}

// rcvTestLoki pushes the test line to a Loki receiver at addr, with the push key, from the service unidash.
func rcvTestLoki(addr, key string) error {
	host, _ := os.Hostname()
	body, _ := json.Marshal(map[string]any{"streams": []any{map[string]any{
		"stream": map[string]string{"service_name": "unidash", "job": "unidash-test", "host": host},
		"values": [][2]string{{strconv.FormatInt(time.Now().UnixNano(), 10), rcvTestLine}},
	}}})
	req, err := http.NewRequest("POST", "http://"+addr+"/loki/api/v1/push", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
		return fmt.Errorf("%s: %s", resp.Status, bytes.TrimSpace(b))
	}
	return nil
}
