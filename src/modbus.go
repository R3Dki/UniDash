package unidash

// unidash modbus read|write: Modbus TCP, for meters, inverters and PLCs that can't run an agent. read prints one JSON
// line per value, {"address": 100, "value": 230.1}; write sets coils or registers, for module actions.

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"math"
	"net"
	"os"
	"strconv"
	"strings"
	"time"
)

// modbusFuncs are the function codes of each kind of item: reading, writing one and writing several.
var modbusFuncs = map[string][3]byte{
	"coil":     {1, 5, 15},
	"discrete": {2, 0, 0},
	"holding":  {3, 6, 16},
	"input":    {4, 0, 0},
}

// modbusException is the exception code a device answers with.
type modbusException byte

func (e modbusException) Error() string {
	why := map[modbusException]string{
		1:  "illegal function: the device doesn't take this request",
		2:  "illegal data address: the device has nothing at this address and count (manuals often count from 1, or from 40001 for holding registers)",
		3:  "illegal data value: the device refuses the count or value",
		4:  "server device failure",
		5:  "acknowledge: the device took it and is still working on it",
		6:  "server device busy: try again later",
		8:  "memory parity error",
		10: "gateway path unavailable: the gateway can't reach that unit",
		11: "gateway target device failed to respond: check the unit id",
	}[e]
	if why == "" {
		why = "unknown"
	}
	return fmt.Sprintf("the device answered exception %d, %s", byte(e), why)
}

type modbusClient struct {
	addr    string
	unit    byte
	timeout time.Duration
	retries int
	conn    net.Conn
	r       *bufio.Reader
	tid     uint16
}

func (c *modbusClient) close() {
	if c.conn != nil {
		c.conn.Close()
		c.conn = nil
	}
}

// call sends a request's PDU and returns the answer's, asking again on a new connection when none comes. A device's
// exception isn't asked again.
func (c *modbusClient) call(ctx context.Context, pdu []byte) ([]byte, error) {
	var err error
	for try := 0; try <= c.retries; try++ {
		var resp []byte
		if resp, err = c.once(ctx, pdu); err == nil {
			return resp, nil
		}
		c.close()
		var ex modbusException
		if errors.As(err, &ex) || ctx.Err() != nil {
			break
		}
	}
	return nil, err
}

func (c *modbusClient) once(ctx context.Context, pdu []byte) ([]byte, error) {
	if c.conn == nil {
		dctx, cancel := context.WithTimeout(ctx, c.timeout)
		conn, err := outboundDialer().DialContext(dctx, "tcp", c.addr)
		cancel()
		if err != nil {
			return nil, err
		}
		c.conn, c.r = conn, bufio.NewReader(conn)
	}
	c.tid++
	c.conn.SetDeadline(time.Now().Add(c.timeout))
	req := binary.BigEndian.AppendUint16(nil, c.tid)
	req = binary.BigEndian.AppendUint16(binary.BigEndian.AppendUint16(req, 0), uint16(len(pdu)+1))
	if _, err := c.conn.Write(append(append(req, c.unit), pdu...)); err != nil {
		return nil, err
	}
	for {
		tid, unit, resp, err := modbusFrame(c.r)
		if err != nil {
			return nil, err
		}
		if tid != c.tid {
			continue // the late answer to a request given up on
		}
		if unit != c.unit {
			return nil, fmt.Errorf("the answer is from unit %d, not %d", unit, c.unit)
		}
		return modbusAnswer(pdu[0], resp)
	}
}

// modbusFrame reads one Modbus TCP frame: its transaction and unit ids, and its PDU.
func modbusFrame(r io.Reader) (tid uint16, unit byte, pdu []byte, err error) {
	var head [7]byte
	if _, err := io.ReadFull(r, head[:]); err != nil {
		return 0, 0, nil, err
	}
	n := int(binary.BigEndian.Uint16(head[4:]))
	if binary.BigEndian.Uint16(head[2:]) != 0 || n < 2 || n > 254 {
		return 0, 0, nil, errors.New("the answer isn't Modbus TCP")
	}
	pdu = make([]byte, n-1)
	if _, err := io.ReadFull(r, pdu); err != nil {
		return 0, 0, nil, err
	}
	return binary.BigEndian.Uint16(head[:]), head[6], pdu, nil
}

// modbusAnswer checks an answer's PDU is to function fn, returning a device's exception as one.
func modbusAnswer(fn byte, resp []byte) ([]byte, error) {
	switch {
	case len(resp) == 2 && resp[0] == fn|0x80:
		return nil, modbusException(resp[1])
	case len(resp) == 0 || resp[0] != fn:
		return nil, errors.New("the answer is to another request")
	}
	return resp, nil
}

// modbusData checks a read's answer holds n items (bits, or registers) and returns its data.
func modbusData(fn byte, n int, resp []byte) ([]byte, error) {
	want := 2 * n
	if fn <= 2 {
		want = (n + 7) / 8
	}
	if len(resp) < 2 || int(resp[1]) != want || len(resp) != 2+want {
		return nil, fmt.Errorf("the answer holds %d bytes, not the %d asked for", max(len(resp)-2, 0), want)
	}
	return resp[2:], nil
}

// modbusFormat is how values sit in registers.
type modbusFormat struct {
	typ        string
	wordLittle bool // the low word first, "word swapped"
	byteLittle bool // each register's low byte first
	scale      float64
}

var modbusWords = map[string]int{"u16": 1, "s16": 1, "u32": 2, "s32": 2, "f32": 2, "u64": 4, "s64": 4, "f64": 4, "string": 1}

// bytes puts regs' bytes in big-endian order, by the word and byte orders.
func (f *modbusFormat) bytes(regs []byte) []byte {
	b := make([]byte, 0, len(regs))
	for i := range len(regs) / 2 {
		j := i
		if f.wordLittle && f.typ != "string" {
			j = len(regs)/2 - 1 - i
		}
		w := regs[2*j : 2*j+2]
		if f.byteLittle {
			b = append(b, w[1], w[0])
		} else {
			b = append(b, w...)
		}
	}
	return b
}

// value reads one value from its registers: a number scaled, or text. NaN and infinity, which meters send for
// readings they lack, are null.
func (f *modbusFormat) value(regs []byte) any {
	b := f.bytes(regs)
	if f.typ == "string" {
		return strings.TrimRight(string(b), "\x00 ")
	}
	var u uint64
	for _, c := range b {
		u = u<<8 | uint64(c)
	}
	var x float64
	switch f.typ {
	case "u16", "u32", "u64":
		if f.scale == 1 {
			return u
		}
		x = float64(u)
	case "s16":
		x = float64(int16(u))
	case "s32":
		x = float64(int32(u))
	case "s64":
		if f.scale == 1 {
			return int64(u)
		}
		x = float64(int64(u))
	case "f32":
		x = float64(math.Float32frombits(uint32(u)))
	case "f64":
		x = math.Float64frombits(u)
	}
	if x *= f.scale; math.IsNaN(x) || math.IsInf(x, 0) {
		return nil
	}
	return x
}

// put writes a value given as text into registers, unscaled: the reverse of value.
func (f *modbusFormat) put(s string) ([]byte, error) {
	n := modbusWords[f.typ] * 2
	var u uint64
	if f.typ == "string" {
		b := []byte(s)
		if len(b)%2 == 1 {
			b = append(b, 0)
		}
		return f.bytes(b), nil // swapping is its own reverse
	}
	x, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return nil, fmt.Errorf("%q isn't a number", s)
	}
	x /= f.scale
	ok := true
	switch f.typ {
	case "f32":
		u = uint64(math.Float32bits(float32(x)))
	case "f64":
		u = math.Float64bits(x)
	default:
		x = math.Round(x)
		bits := uint(n * 8)
		if f.typ[0] == 'u' {
			ok = x >= 0 && x < math.Ldexp(1, int(bits))
			u = uint64(x)
		} else {
			ok = x >= -math.Ldexp(1, int(bits)-1) && x < math.Ldexp(1, int(bits)-1)
			u = uint64(int64(x)) // two's complement; the bytes past n are left out below
		}
	}
	if !ok {
		return nil, fmt.Errorf("%s is out of range for %s", s, f.typ)
	}
	b := make([]byte, n)
	for i := range n {
		b[n-1-i] = byte(u >> (8 * i))
	}
	return f.bytes(b), nil // reordering is its own reverse
}

// modbusFlags are the flags read and write share; the client and format are read once fs is parsed, with the host.
func modbusFlags(fs *flag.FlagSet) func(host string) (*modbusClient, *modbusFormat, error) {
	unit := fs.Int("unit", 1, "unit id: the device behind a gateway, 0 to 255")
	typ := fs.String("type", "u16", "registers' values: u16, s16, u32, s32, u64, s64, f32, f64 or string")
	word := fs.String("word-order", "big", "values over 16 bits: big (high word first) or little")
	byteOrder := fs.String("byte-order", "big", "within each register: big (high byte first) or little")
	scale := fs.Float64("scale", 1, "registers: values read are multiplied by it, values written divided")
	timeout := fs.Duration("timeout", 3*time.Second, "time to connect, and for each answer")
	retries := fs.Int("retries", 1, "times to ask again when no answer comes")
	return func(host string) (*modbusClient, *modbusFormat, error) {
		if _, _, err := net.SplitHostPort(host); err != nil {
			host = net.JoinHostPort(strings.Trim(host, "[]"), "502")
		}
		f := &modbusFormat{typ: *typ, wordLittle: *word == "little", byteLittle: *byteOrder == "little", scale: *scale}
		switch {
		case host == ":502":
			return nil, nil, errors.New("give the device's address")
		case *unit < 0 || *unit > 255:
			return nil, nil, errors.New("-unit is 0 to 255")
		case modbusWords[*typ] == 0:
			return nil, nil, fmt.Errorf("-type is u16, s16, u32, s32, u64, s64, f32, f64 or string, not %q", *typ)
		case *word != "big" && *word != "little" || *byteOrder != "big" && *byteOrder != "little":
			return nil, nil, errors.New("-word-order and -byte-order are big or little")
		case *scale == 0 || math.IsNaN(*scale) || math.IsInf(*scale, 0):
			return nil, nil, errors.New("-scale can't be 0")
		case *timeout <= 0 || *retries < 0 || *retries > 10:
			return nil, nil, errors.New("-timeout is over 0, and -retries 0 to 10")
		}
		return &modbusClient{addr: host, unit: byte(*unit), timeout: *timeout, retries: *retries}, f, nil
	}
}

func modbusCmd(args []string) {
	if len(args) == 0 || args[0] != "read" && args[0] != "write" {
		fmt.Fprintln(os.Stderr, "usage: unidash modbus read [-kind holding|input|coil|discrete] [-address N] [-count N] [flags] HOST[:502]\n"+
			"       unidash modbus write [-kind holding|coil] [-address N] [-multiple] [flags] HOST[:502] VALUE...\n"+
			"  flags: [-unit 1] [-type u16|s16|u32|s32|u64|s64|f32|f64|string] [-word-order big|little] [-byte-order big|little]\n"+
			"         [-scale 1] [-timeout 3s] [-retries 1]")
		os.Exit(2)
	}
	write := args[0] == "write"
	fs := flag.NewFlagSet("modbus "+args[0], flag.ExitOnError)
	kind := fs.String("kind", "holding", "holding or input registers, coil or discrete inputs (write: holding or coil)")
	addr := fs.Int("address", 0, "the first item's address, 0 to 65535, as sent: a manual's register 40001 is often address 0")
	count := fs.Int("count", 1, "read: values to read (strings: registers, 2 characters each)")
	multiple := fs.Bool("multiple", false, "write: one value with the function for several, for devices that only take that")
	opts := modbusFlags(fs)
	fs.Parse(args[1:])
	c, f, err := opts(fs.Arg(0))
	fn, ok := modbusFuncs[*kind]
	switch {
	case err != nil:
	case !ok || write && fn[1] == 0:
		err = fmt.Errorf("-kind is holding, input, coil or discrete (write: holding or coil), not %q", *kind)
	case *addr < 0 || *addr > 65535:
		err = errors.New("-address is 0 to 65535")
	case !write && fs.NArg() != 1, write && fs.NArg() < 2:
		err = errors.New("give the device's address, and to write, the values")
	}
	if err != nil {
		log.Fatalf("modbus %s: %v", args[0], err)
	}
	ctx := context.Background()
	defer c.close()
	if write {
		err = modbusWrite(ctx, c, f, fn, uint16(*addr), fs.Args()[1:], *multiple)
	} else {
		err = modbusRead(ctx, c, f, fn[0], *addr, *count, os.Stdout)
	}
	if err != nil {
		log.Fatalf("modbus %s: %s", args[0], sayErr(err, c.timeout.Seconds()))
	}
}

// modbusRead reads count values from addr and prints one line per value.
func modbusRead(ctx context.Context, c *modbusClient, f *modbusFormat, fn byte, addr, count int, w io.Writer) error {
	n, per := count, 1 // items asked for, and per value
	if fn > 2 && f.typ != "string" {
		per = modbusWords[f.typ]
		n = count * per
	}
	most := map[bool]int{true: 2000, false: 125}[fn <= 2]
	if count < 1 || n > most || addr+n > 65536 {
		return fmt.Errorf("a read takes 1 to %d %s, within addresses 0 to 65535", most, map[bool]string{true: "bits", false: "registers"}[fn <= 2])
	}
	pdu := binary.BigEndian.AppendUint16(binary.BigEndian.AppendUint16([]byte{fn}, uint16(addr)), uint16(n))
	resp, err := c.call(ctx, pdu)
	if err != nil {
		return err
	}
	data, err := modbusData(fn, n, resp)
	if err != nil {
		return err
	}
	bw := bufio.NewWriter(w)
	defer bw.Flush()
	line := func(a int, v any) {
		b, _ := json.Marshal(map[string]any{"address": a, "value": v})
		bw.Write(append(b, '\n'))
	}
	switch {
	case fn <= 2:
		for i := range n {
			line(addr+i, data[i/8]>>(i%8)&1 == 1)
		}
	case f.typ == "string":
		line(addr, f.value(data))
	default:
		for i := range count {
			line(addr+i*per, f.value(data[2*i*per:2*(i+1)*per]))
		}
	}
	return nil
}

// modbusWrite writes values from addr: one coil or register with the function for one, unless multiple, else
// several.
func modbusWrite(ctx context.Context, c *modbusClient, f *modbusFormat, fn [3]byte, addr uint16, vals []string, multiple bool) error {
	var data []byte
	n := 0 // items written
	if fn[0] == 1 {
		data = make([]byte, (len(vals)+7)/8)
		for i, v := range vals {
			on, ok := map[string]bool{"1": true, "on": true, "true": true, "0": false, "off": false, "false": false}[strings.ToLower(v)]
			if !ok {
				return fmt.Errorf("a coil is on or off (1 or 0), not %q", v)
			}
			if on {
				data[i/8] |= 1 << (i % 8)
			}
		}
		n = len(vals)
	} else {
		for _, v := range vals {
			b, err := f.put(v)
			if err != nil {
				return err
			}
			data = append(data, b...)
		}
		n = len(data) / 2
	}
	if n > map[bool]int{true: 1968, false: 123}[fn[0] == 1] || int(addr)+n > 65536 {
		return errors.New("a write takes up to 1968 coils or 123 registers, within addresses 0 to 65535")
	}
	var pdu []byte
	if n == 1 && !multiple {
		var v uint16
		if fn[0] == 1 {
			v = map[byte]uint16{1: 0xff00, 0: 0}[data[0]]
		} else {
			v = binary.BigEndian.Uint16(data)
		}
		pdu = binary.BigEndian.AppendUint16(binary.BigEndian.AppendUint16([]byte{fn[1]}, addr), v)
	} else {
		pdu = binary.BigEndian.AppendUint16(binary.BigEndian.AppendUint16([]byte{fn[2]}, addr), uint16(n))
		pdu = append(append(pdu, byte(len(data))), data...)
	}
	resp, err := c.call(ctx, pdu)
	if err != nil {
		return err
	}
	if len(resp) != 5 || string(resp[1:5]) != string(pdu[1:5]) { // writing one echoes the request, several its address and count
		return errors.New("the device's answer doesn't confirm the write")
	}
	return nil
}
