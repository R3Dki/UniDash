package unidash

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestLogExtract(t *testing.T) {
	m := map[string]string{}
	if err := extractLogfmt(`level=info msg="user logged in" user.id=42 took=12ms flag 1st=x`, m, false); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(m) != "map[_1st:x flag: level:info msg:user logged in took:12ms user_id:42]" {
		t.Errorf("logfmt: %v", m)
	}
	if extractLogfmt(`a="unclosed`, map[string]string{}, true) == nil {
		t.Error("strict logfmt took an unclosed quote")
	}
	m = map[string]string{}
	extractJSON(`{"level":"warn","http":{"status":503,"path":"/x"},"tags":["a"],"ok":true,"n":null}`, m)
	if fmt.Sprint(m) != "map[http_path:/x http_status:503 level:warn n: ok:true]" {
		t.Errorf("json: %v", m)
	}
	for path, want := range map[string]string{"http.status": "503", "tags.0": "a", "http": `{"path":"/x","status":503}`} {
		if got, ok := jsonPathParts(`{"http":{"status":503,"path":"/x"},"tags":["a"]}`, strings.Split(path, ".")); !ok || got != want {
			t.Errorf("jsonPathParts %s = %q %v", path, got, ok)
		}
	}
	for in, want := range map[string]time.Duration{"1h30m": 90 * time.Minute, "2d": 48 * time.Hour, "1w": 168 * time.Hour, "250ms": 250 * time.Millisecond, "1.5s": 1500 * time.Millisecond} {
		if d, err := parseLokiDuration(in); err != nil || d != want {
			t.Errorf("duration %s = %v %v", in, d, err)
		}
	}
	for in, want := range map[string]float64{"20KB": 20e3, "1.5MiB": 1.5 * (1 << 20), "300b": 300, "2 GB": 2e9, "7": 7} {
		if b, err := parseBytes(in); err != nil || b != want {
			t.Errorf("bytes %s = %v %v", in, b, err)
		}
	}
	if got := stripANSI("\x1b[31merror\x1b[0m done"); got != "error done" {
		t.Errorf("decolorize: %q", got)
	}
}
