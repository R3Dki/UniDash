package unidash

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// What a query's parsers take out of a line, the way Loki's do: logfmt and JSON keys as labels,
// patterns with named captures, and durations and sizes as numbers.

// labelName makes a key usable as a label: characters other than letters, digits and _ become
// _, and a leading digit gets a _ in front.
func labelName(k string) string {
	var b strings.Builder
	for i, r := range k {
		ok := r == '_' || r < utf8.RuneSelf && (unicode.IsLetter(r) || unicode.IsDigit(r))
		if i == 0 && r < utf8.RuneSelf && unicode.IsDigit(r) {
			b.WriteByte('_')
		}
		if ok {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	return b.String()
}

// extractLogfmt reads key=value pairs (values quoted or bare; a key alone means "") into out.
// strict says whether text that isn't a pair is an error.
func extractLogfmt(line string, out map[string]string, strict bool) error {
	i := 0
	for i < len(line) {
		for i < len(line) && line[i] == ' ' {
			i++
		}
		start := i
		for i < len(line) && line[i] != '=' && line[i] != ' ' {
			i++
		}
		key := line[start:i]
		if key == "" {
			if i < len(line) && line[i] == '=' {
				if strict {
					return errors.New("logfmt: a value without a key")
				}
				for i < len(line) && line[i] != ' ' {
					i++
				}
			}
			continue
		}
		if i >= len(line) || line[i] != '=' {
			if strict && strings.ContainsAny(key, `"`) {
				return errors.New("logfmt: not a key=value pair")
			}
			out[labelName(key)] = ""
			continue
		}
		i++ // =
		var val string
		if i < len(line) && line[i] == '"' {
			j := i + 1
			for j < len(line) && line[j] != '"' {
				if line[j] == '\\' {
					j++
				}
				j++
			}
			if j >= len(line) {
				if strict {
					return errors.New("logfmt: unclosed quote")
				}
				val = line[i+1:]
				i = len(line)
			} else {
				if v, err := strconv.Unquote(line[i : j+1]); err == nil {
					val = v
				} else {
					val = line[i+1 : j]
				}
				i = j + 1
			}
		} else {
			s := i
			for i < len(line) && line[i] != ' ' {
				i++
			}
			val = line[s:i]
		}
		out[labelName(key)] = val
	}
	return nil
}

// extractJSON flattens a JSON object into out: nested objects' keys joined with _ ("a":{"b":1}
// gives a_b), values as text; arrays are left out, as Loki does.
func extractJSON(line string, out map[string]string) error {
	dec := json.NewDecoder(strings.NewReader(line))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil || m == nil {
		return errors.New("json: not an object")
	}
	flattenInto("", m, out)
	return nil
}

func flattenInto(prefix string, m map[string]any, out map[string]string) {
	for k, v := range m {
		name := labelName(k)
		if prefix != "" {
			name = prefix + "_" + name
		}
		switch x := v.(type) {
		case map[string]any:
			flattenInto(name, x, out)
		case []any:
		case nil:
			out[name] = ""
		default:
			out[name] = text(x)
		}
	}
}

// parseLokiDuration reads a duration as LogQL writes them: 1h30m, 250ms, 2d, 1w, 1y, 1.5s.
func parseLokiDuration(s string) (time.Duration, error) {
	if d, err := time.ParseDuration(s); err == nil {
		return d, nil
	}
	var total float64
	rest := strings.TrimSpace(s)
	if rest == "" {
		return 0, errors.New("empty duration")
	}
	for rest != "" {
		i := 0
		for i < len(rest) && (rest[i] >= '0' && rest[i] <= '9' || rest[i] == '.') {
			i++
		}
		n, err := strconv.ParseFloat(rest[:i], 64)
		if err != nil {
			return 0, errors.New("bad duration " + strconv.Quote(s))
		}
		j := i
		for j < len(rest) && (rest[j] < '0' || rest[j] > '9') && rest[j] != '.' {
			j++
		}
		unit := map[string]float64{"ns": 1, "us": 1e3, "µs": 1e3, "ms": 1e6, "s": 1e9, "m": 60e9, "h": 3600e9, "d": 86400e9,
			"w": 7 * 86400e9, "y": 365 * 86400e9}[rest[i:j]]
		if unit == 0 {
			return 0, errors.New("bad duration " + strconv.Quote(s))
		}
		total += n * unit
		rest = rest[j:]
	}
	if total > math.MaxInt64 {
		return 0, errors.New("duration too long")
	}
	return time.Duration(total), nil
}

// parseBytes reads a size like 20KB, 1.5MiB or 300b as bytes (KB = 1000, KiB = 1024).
func parseBytes(s string) (float64, error) {
	t := strings.TrimSpace(s)
	i := 0
	for i < len(t) && (t[i] >= '0' && t[i] <= '9' || t[i] == '.') {
		i++
	}
	n, err := strconv.ParseFloat(t[:i], 64)
	if err != nil {
		return 0, errors.New("bad size " + strconv.Quote(s))
	}
	unit := strings.ToLower(strings.TrimSpace(t[i:]))
	mult := map[string]float64{"": 1, "b": 1, "kb": 1e3, "mb": 1e6, "gb": 1e9, "tb": 1e12, "pb": 1e15, "kib": 1 << 10, "mib": 1 << 20,
		"gib": 1 << 30, "tib": 1 << 40, "pib": 1 << 50, "k": 1e3, "m": 1e6, "g": 1e9, "ki": 1 << 10, "mi": 1 << 20, "gi": 1 << 30}[unit]
	if mult == 0 && unit != "" {
		return 0, errors.New("bad size " + strconv.Quote(s))
	}
	return n * mult, nil
}

// stripANSI takes terminal color codes out of a line, for | decolorize.
func stripANSI(line string) string {
	if !strings.Contains(line, "\x1b[") {
		return line
	}
	var b bytes.Buffer
	for i := 0; i < len(line); i++ {
		if line[i] == 0x1b && i+1 < len(line) && line[i+1] == '[' {
			j := i + 2
			for j < len(line) && (line[j] >= '0' && line[j] <= '9' || line[j] == ';') {
				j++
			}
			if j < len(line) {
				i = j
				continue
			}
		}
		b.WriteByte(line[i])
	}
	return b.String()
}
