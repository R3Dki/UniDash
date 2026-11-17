package unidash

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/binary"
	"math"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

func regsT(ws ...uint16) []byte {
	var b []byte
	for _, w := range ws {
		b = binary.BigEndian.AppendUint16(b, w)
	}
	return b
}

func TestModbusFormat(t *testing.T) {
	for _, c := range []struct {
		f    modbusFormat
		regs []byte
		want any
	}{
		{modbusFormat{typ: "f32"}, regsT(0x4366, 0x8000), 230.5},
		{modbusFormat{typ: "f32", wordLittle: true}, regsT(0x8000, 0x4366), 230.5},
		{modbusFormat{typ: "f32", byteLittle: true}, regsT(0x6643, 0x0080), 230.5},
		{modbusFormat{typ: "f32", wordLittle: true, byteLittle: true}, regsT(0x0080, 0x6643), 230.5},
		{modbusFormat{typ: "f32"}, regsT(0x7fc0, 0), nil},
		{modbusFormat{typ: "u16"}, regsT(0xfffe), uint64(65534)},
		{modbusFormat{typ: "s16"}, regsT(0xfffe), -2.0},
		{modbusFormat{typ: "s16", scale: 0.1}, regsT(0xfffe), -0.2},
		{modbusFormat{typ: "u32"}, regsT(1, 2), uint64(65538)},
		{modbusFormat{typ: "u32", wordLittle: true}, regsT(2, 1), uint64(65538)},
		{modbusFormat{typ: "s32"}, regsT(0xffff, 0xfffd), -3.0},
		{modbusFormat{typ: "u64"}, regsT(0, 0, 1, 0), uint64(65536)},
		{modbusFormat{typ: "s64"}, regsT(0xffff, 0xffff, 0xffff, 0xffff), int64(-1)},
		{modbusFormat{typ: "f64"}, regsT(0x4059, 0x0000, 0, 0), 100.0},
		{modbusFormat{typ: "string"}, regsT(0x4142, 0x4300, 0), "ABC"},
		{modbusFormat{typ: "string", byteLittle: true}, regsT(0x4241, 0x2020), "AB"},
		{modbusFormat{typ: "string", wordLittle: true}, regsT(0x4142, 0x4344), "ABCD"},
	} {
		if c.f.scale == 0 {
			c.f.scale = 1
		}
		if got := c.f.value(c.regs); got != c.want {
			t.Errorf("%+v %x: %v (%T), want %v", c.f, c.regs, got, got, c.want)
		}
	}
	for typ, vals := range map[string][]string{"u16": {"0", "65535"}, "s16": {"-32768", "32767"}, "u32": {"4294967295"},
		"s32": {"-2147483648"}, "u64": {"123456789012"}, "s64": {"-5"}, "f32": {"230.5"}, "f64": {"-1.25"}} {
		for _, order := range []modbusFormat{{}, {wordLittle: true}, {byteLittle: true}, {wordLittle: true, byteLittle: true}} {
			f := order
			f.typ, f.scale = typ, 1
			for _, v := range vals {
				regs, err := f.put(v)
				if err != nil || len(regs) != 2*modbusWords[typ] {
					t.Fatalf("%s %s: %x %v", typ, v, regs, err)
				}
				if got := strings.TrimSuffix(strings.TrimSuffix(jsonT(t, f.value(regs)), ".0"), ".0"); got != v {
					t.Errorf("%+v: %s went in, %s came out", f, v, got)
				}
			}
		}
	}
	f := modbusFormat{typ: "u16", scale: 0.1}
	if regs, err := f.put("230.1"); err != nil || !bytes.Equal(regs, regsT(2301)) {
		t.Errorf("scaled: %x %v", regs, err)
	}
	for typ, v := range map[string]string{"u16": "65536", "s16": "-32769", "u32": "-1", "s32": "2147483648", "u16x": "abc"} {
		if _, err := (&modbusFormat{typ: strings.TrimSuffix(typ, "x"), scale: 1}).put(v); err == nil {
			t.Errorf("%s %s taken", typ, v)
		}
	}
	if regs, _ := (&modbusFormat{typ: "string", scale: 1}).put("ABC"); !bytes.Equal(regs, regsT(0x4142, 0x4300)) {
		t.Errorf("a string: %x", regs)
	}
}

// modbusFakeT is a device of 100 holding registers, input registers and coils, at unit 1.
type modbusFakeT struct {
	mu      sync.Mutex
	holding [100]uint16
	input   [100]uint16
	coils   [100]bool
	drop    int  // requests to leave unanswered
	stale   bool // answer first with another transaction id
	unit    byte // answer as this unit
}

// snap is a copy of the device's items; set changes what it does.
func (f *modbusFakeT) snap() *modbusFakeT {
	f.mu.Lock()
	defer f.mu.Unlock()
	return &modbusFakeT{holding: f.holding, input: f.input, coils: f.coils}
}

func (f *modbusFakeT) set(do func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	do()
}

func (f *modbusFakeT) serve(ln net.Listener) {
	for {
		nc, err := ln.Accept()
		if err != nil {
			return
		}
		go func() {
			defer nc.Close()
			r := bufio.NewReader(nc)
			for {
				tid, unit, pdu, err := modbusFrame(r)
				if err != nil {
					return
				}
				f.mu.Lock()
				resp := f.answer(pdu)
				drop, stale := f.drop > 0, f.stale
				f.drop, f.stale = max(f.drop-1, 0), false
				if f.unit != 0 {
					unit = f.unit
				}
				f.mu.Unlock()
				frame := func(tid uint16) []byte {
					b := binary.BigEndian.AppendUint16(binary.BigEndian.AppendUint16(binary.BigEndian.AppendUint16(nil, tid), 0), uint16(len(resp)+1))
					return append(append(b, unit), resp...)
				}
				if stale {
					nc.Write(frame(tid - 1))
				}
				if !drop {
					nc.Write(frame(tid))
				}
			}
		}()
	}
}

func (f *modbusFakeT) answer(pdu []byte) []byte {
	fn := pdu[0]
	if len(pdu) < 5 {
		return []byte{fn | 0x80, 3}
	}
	addr, n := int(binary.BigEndian.Uint16(pdu[1:])), int(binary.BigEndian.Uint16(pdu[3:]))
	switch fn {
	case 1:
		if addr+n > 100 {
			return []byte{fn | 0x80, 2}
		}
		b := make([]byte, (n+7)/8)
		for i := range n {
			if f.coils[addr+i] {
				b[i/8] |= 1 << (i % 8)
			}
		}
		return append([]byte{fn, byte(len(b))}, b...)
	case 3, 4:
		regs := f.holding[:]
		if fn == 4 {
			regs = f.input[:]
		}
		if addr+n > 100 {
			return []byte{fn | 0x80, 2}
		}
		resp := []byte{fn, byte(2 * n)}
		for _, r := range regs[addr : addr+n] {
			resp = binary.BigEndian.AppendUint16(resp, r)
		}
		return resp
	case 5:
		f.coils[addr] = n == 0xff00
		return pdu
	case 6:
		f.holding[addr] = uint16(n)
		return pdu
	case 15:
		for i := range n {
			f.coils[addr+i] = pdu[6+i/8]>>(i%8)&1 == 1
		}
		return pdu[:5]
	case 16:
		for i := range n {
			f.holding[addr+i] = binary.BigEndian.Uint16(pdu[6+2*i:])
		}
		return pdu[:5]
	}
	return []byte{fn | 0x80, 1}
}

func TestModbusClient(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	dev := &modbusFakeT{}
	dev.holding[10], dev.holding[11] = 0x4366, 0x8000
	dev.input[0] = 0xfffe
	dev.coils[4] = true
	go dev.serve(ln)
	ctx := context.Background()
	c := &modbusClient{addr: ln.Addr().String(), unit: 1, timeout: 300 * time.Millisecond, retries: 1}
	defer c.close()
	read := func(fn byte, f modbusFormat, addr, count int) (string, error) {
		var out bytes.Buffer
		f.scale = max(f.scale, 1)
		err := modbusRead(ctx, c, &f, fn, addr, count, &out)
		return out.String(), err
	}
	if out, err := read(3, modbusFormat{typ: "f32"}, 10, 1); err != nil || out != `{"address":10,"value":230.5}`+"\n" {
		t.Errorf("holding f32: %q %v", out, err)
	}
	if out, err := read(4, modbusFormat{typ: "s16"}, 0, 2); err != nil || out != "{\"address\":0,\"value\":-2}\n{\"address\":1,\"value\":0}\n" {
		t.Errorf("input s16: %q %v", out, err)
	}
	if out, err := read(1, modbusFormat{}, 3, 3); err != nil || out != "{\"address\":3,\"value\":false}\n{\"address\":4,\"value\":true}\n{\"address\":5,\"value\":false}\n" {
		t.Errorf("coils: %q %v", out, err)
	}
	if _, err := read(3, modbusFormat{typ: "u16"}, 99, 2); err == nil || !strings.Contains(err.Error(), "exception 2, illegal data address") {
		t.Errorf("past the device's registers: %v", err)
	}
	if _, err := read(2, modbusFormat{}, 0, 1); err == nil || !strings.Contains(err.Error(), "illegal function") {
		t.Errorf("a function the device lacks: %v", err)
	}
	if _, err := read(3, modbusFormat{typ: "u32"}, 0, 63); err == nil || !strings.Contains(err.Error(), "1 to 125 registers") {
		t.Errorf("126 registers: %v", err)
	}

	write := func(kind string, f modbusFormat, addr uint16, multiple bool, vals ...string) error {
		f.scale = max(f.scale, 1)
		f.typ = cmp.Or(f.typ, "u16")
		return modbusWrite(ctx, c, &f, modbusFuncs[kind], addr, vals, multiple)
	}
	if err := write("coil", modbusFormat{}, 7, false, "on"); err != nil || !dev.snap().coils[7] {
		t.Errorf("one coil: %v", err)
	}
	if err := write("coil", modbusFormat{}, 20, false, "1", "0", "true", "off", "1", "1", "1", "1", "1"); err != nil || !dev.snap().coils[20] || dev.snap().coils[21] || !dev.snap().coils[28] {
		t.Errorf("coils: %v %v", err, dev.snap().coils[20:30])
	}
	if err := write("holding", modbusFormat{}, 30, false, "1234"); err != nil || dev.snap().holding[30] != 1234 {
		t.Errorf("one register: %v", err)
	}
	if err := write("holding", modbusFormat{typ: "u16"}, 31, true, "7"); err != nil || dev.snap().holding[31] != 7 {
		t.Errorf("one register as several: %v", err)
	}
	if err := write("holding", modbusFormat{typ: "f32", wordLittle: true}, 40, false, "230.5", "-1"); err != nil || dev.snap().holding[40] != 0x8000 || dev.snap().holding[41] != 0x4366 || dev.snap().holding[43] != 0xbf80 {
		t.Errorf("f32s: %v %x", err, dev.snap().holding[40:44])
	}
	if err := write("coil", modbusFormat{}, 0, false, "maybe"); err == nil {
		t.Error("a coil maybe")
	}

	dev.set(func() { dev.drop = 1 }) // the first try gets no answer, the second does
	if out, err := read(3, modbusFormat{typ: "u16"}, 30, 1); err != nil || out != `{"address":30,"value":1234}`+"\n" {
		t.Errorf("asked again: %q %v", out, err)
	}
	dev.set(func() { dev.drop = 1 })
	c.retries = 0
	start := time.Now()
	if _, err := read(3, modbusFormat{typ: "u16"}, 30, 1); err == nil || time.Since(start) > 2*time.Second {
		t.Errorf("no answer and no retries: %v after %v", err, time.Since(start))
	}
	dev.set(func() { dev.stale = true })
	if out, err := read(3, modbusFormat{typ: "u16"}, 31, 1); err != nil || out != `{"address":31,"value":7}`+"\n" {
		t.Errorf("a late answer to an earlier request is skipped: %q %v", out, err)
	}
	dev.set(func() { dev.unit = 9 })
	if _, err := read(3, modbusFormat{typ: "u16"}, 31, 1); err == nil || !strings.Contains(err.Error(), "unit 9") {
		t.Errorf("another unit's answer: %v", err)
	}
}

func TestModbusOutbound(t *testing.T) {
	outboundRestricted = true
	defer func() { outboundRestricted = false }()
	c := &modbusClient{addr: "127.0.0.1:502", unit: 1, timeout: time.Second}
	if _, err := c.call(context.Background(), []byte{3, 0, 0, 0, 1}); err == nil || !strings.Contains(err.Error(), "internal to the server") {
		t.Errorf("loopback, restricted: %v", err)
	}
}

// FuzzModbus: whatever a device answers is read, or refused, without a panic.
func FuzzModbus(f *testing.F) {
	f.Add([]byte{0, 1, 0, 0, 0, 7, 1, 3, 4, 0x43, 0x66, 0x80, 0}, byte(3), uint16(2))
	f.Add([]byte{0, 1, 0, 0, 0, 3, 1, 0x83, 2}, byte(3), uint16(1))
	f.Add([]byte{0, 1, 0, 0, 0, 4, 1, 1, 1, 5}, byte(1), uint16(3))
	f.Fuzz(func(t *testing.T, b []byte, fn byte, n uint16) {
		_, _, pdu, err := modbusFrame(bytes.NewReader(b))
		if err != nil {
			return
		}
		resp, err := modbusAnswer(fn, pdu)
		if err != nil {
			return
		}
		data, err := modbusData(fn, int(n), resp)
		if err != nil {
			return
		}
		for typ, words := range modbusWords {
			for i := 0; i+2*words <= len(data); i += 2 * words {
				v := (&modbusFormat{typ: typ, scale: 1, wordLittle: i%4 == 0}).value(data[i : i+2*words])
				if f, ok := v.(float64); ok && (math.IsNaN(f) || math.IsInf(f, 0)) {
					t.Fatalf("%s: %v isn't JSON", typ, f)
				}
			}
		}
	})
}
