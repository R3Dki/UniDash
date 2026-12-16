package unidash

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// mmdbEnc writes values as the MaxMind DB data section has them.
func mmdbEnc(v any) []byte {
	head := func(typ, size int) []byte { // sizes under 29 only: all the test needs
		if typ > 7 {
			return []byte{byte(size), byte(typ - 7)}
		}
		return []byte{byte(typ<<5 | size)}
	}
	switch x := v.(type) {
	case string:
		return append(head(2, len(x)), x...)
	case float64:
		b := head(3, 8)
		return binary.BigEndian.AppendUint64(b, math.Float64bits(x))
	case uint32:
		return binary.BigEndian.AppendUint32(head(6, 4), x)
	case map[string]any:
		b := head(7, len(x))
		for _, k := range slices.Sorted(func(yield func(string) bool) {
			for k := range x {
				if !yield(k) {
					return
				}
			}
		}) {
			b = append(b, mmdbEnc(k)...)
			b = append(b, mmdbEnc(x[k])...)
		}
		return b
	case []any:
		b := head(11, len(x))
		for _, e := range x {
			b = append(b, mmdbEnc(e)...)
		}
		return b
	}
	panic("can't encode")
}

// fakeMMDB is a database of IPv6 nodes, 24-bit records, with these networks and records.
func fakeMMDB(nets map[string]map[string]any) []byte {
	type node [2]int // -1 empty, -2-i data i
	nodes := []node{{-1, -1}}
	var data []byte
	offs := []int{}
	for _, cidr := range slices.Sorted(func(yield func(string) bool) {
		for k := range nets {
			if !yield(k) {
				return
			}
		}
	}) {
		p := netip.MustParsePrefix(cidr)
		a, bits := p.Addr().As16(), p.Bits()
		if p.Addr().Is4() { // under ::/96, not ::ffff:0:0/96
			a = [16]byte{}
			v4 := p.Addr().As4()
			copy(a[12:], v4[:])
			bits += 96
		}
		offs = append(offs, len(data))
		data = append(data, mmdbEnc(nets[cidr])...)
		n := 0
		for i := 0; i < bits; i++ {
			bit := int(a[i/8]>>(7-i%8)) & 1
			if i == bits-1 {
				nodes[n][bit] = -2 - (len(offs) - 1)
				break
			}
			if nodes[n][bit] < 0 {
				nodes = append(nodes, node{-1, -1})
				nodes[n][bit] = len(nodes) - 1
			}
			n = nodes[n][bit]
		}
	}
	count := len(nodes)
	var out []byte
	rec := func(r int) []byte {
		v := r
		switch {
		case r == -1:
			v = count
		case r <= -2:
			v = count + 16 + offs[-2-r]
		}
		return []byte{byte(v >> 16), byte(v >> 8), byte(v)}
	}
	for _, n := range nodes {
		out = append(out, rec(n[0])...)
		out = append(out, rec(n[1])...)
	}
	out = append(out, make([]byte, 16)...)
	out = append(out, data...)
	out = append(out, mmdbMarker...)
	out = append(out, mmdbEnc(map[string]any{"node_count": uint32(count), "record_size": uint32(24), "ip_version": uint32(6),
		"build_epoch": uint32(time.Now().Unix()), "database_type": "DBIP-City-Lite"})...)
	return out
}

func milan() map[string]any {
	return map[string]any{
		"city":         map[string]any{"names": map[string]any{"en": "Milan"}},
		"country":      map[string]any{"iso_code": "IT", "names": map[string]any{"en": "Italy"}},
		"location":     map[string]any{"latitude": 45.4643, "longitude": 9.1895},
		"subdivisions": []any{map[string]any{"names": map[string]any{"en": "Lombardy"}}},
	}
}

func TestMMDBLookup(t *testing.T) {
	file := filepath.Join(t.TempDir(), "x.mmdb")
	os.WriteFile(file, fakeMMDB(map[string]map[string]any{
		"1.2.3.0/24":    milan(),
		"2001:db8::/32": {"country": map[string]any{"iso_code": "DE"}, "location": map[string]any{"latitude": 52.5, "longitude": 13.4}},
	}), 0o644)
	db, err := openMMDB(file)
	if err != nil {
		t.Fatal(err)
	}
	defer db.close()
	rec, err := db.lookup(netip.MustParseAddr("1.2.3.77"))
	if err != nil || rec == nil {
		t.Fatalf("1.2.3.77: %v %v", rec, err)
	}
	if p := placeOf(rec); p.Country != "IT" || p.City != "Milan" || p.Region != "Lombardy" || p.Lat != 45.4643 || p.Lon != 9.1895 || !p.Known {
		t.Errorf("1.2.3.77 is %+v", p)
	}
	if rec, _ := db.lookup(netip.MustParseAddr("2001:db8:1::5")); placeOf(rec).Country != "DE" {
		t.Errorf("2001:db8:1::5 is %v", rec)
	}
	if rec, err := db.lookup(netip.MustParseAddr("8.8.8.8")); rec != nil || err != nil {
		t.Errorf("8.8.8.8 isn't in it: %v %v", rec, err)
	}
	if _, err := openMMDB(filepath.Join(t.TempDir(), "none")); err == nil {
		t.Error("no file opened")
	}
	bad := filepath.Join(t.TempDir(), "bad")
	os.WriteFile(bad, []byte("not a database"), 0o644)
	if _, err := openMMDB(bad); err == nil {
		t.Error("a file that isn't one opened")
	}
}

func TestLocalAddr(t *testing.T) {
	for ip, want := range map[string]bool{"10.1.2.3": true, "192.168.1.1": true, "127.0.0.1": true, "100.64.1.1": true, "169.254.1.1": true,
		"fe80::1": true, "fd00::1": true, "::1": true, "0.0.0.0": true, "255.255.255.255": true, "8.8.8.8": false, "2a00:1450::1": false} {
		if got := localAddr(netip.MustParseAddr(ip)); got != want {
			t.Errorf("localAddr(%s) = %v", ip, got)
		}
	}
}

// TestPlacesDownload turns IP places on: the server downloads the month's file (last month's while this one's isn't
// out), answers lookups, and removes it when they're turned off.
func TestPlacesDownload(t *testing.T) {
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	zw.Write(fakeMMDB(map[string]map[string]any{"1.2.3.0/24": milan()}))
	zw.Close()
	asked := []string{}
	files := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.URL.Path)
		if strings.Contains(r.URL.Path, time.Now().UTC().Format("2006-01")) {
			http.NotFound(w, r)
			return
		}
		w.Write(gz.Bytes())
	}))
	defer files.Close()
	old := placesURL
	placesURL = func(m time.Time) string { return files.URL + "/dbip-city-lite-" + m.Format("2006-01") + ".mmdb.gz" }
	defer func() { placesURL = old }()

	s := testServer(t, func(*State) {})
	h := s.handler()
	get := func(path string) (int, map[string]any) {
		r := httptest.NewRequest("GET", path, nil)
		r.Header.Set("Authorization", "Bearer "+s.internal)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		var out map[string]any
		json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out
	}
	if _, out := get("/api/places?ip=1.2.3.4&ip=10.0.0.1"); out["ready"] != false || out["places"].(map[string]any)["10.0.0.1"].(map[string]any)["local"] != true {
		t.Fatalf("off: %v", out)
	}
	s.st.update(func(st *State) error { st.Places.Enabled = true; return nil })
	s.placesCheck(t.Context())
	if len(asked) != 2 {
		t.Errorf("asked for %v: this month's, then last month's", asked)
	}
	code, out := get("/api/places?ip=1.2.3.4")
	pl, _ := out["places"].(map[string]any)["1.2.3.4"].(map[string]any)
	if code != 200 || out["ready"] != true || pl["city"] != "Milan" || out["credit"] != placesCredit {
		t.Fatalf("on: %d %v", code, out)
	}
	if code, _ := get("/api/places?ip=nope"); code != 400 {
		t.Errorf("a bad address: %d", code)
	}
	r := httptest.NewRequest("GET", "/api/places?ip=1.2.3.4", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 401 {
		t.Errorf("without a login: %d", w.Code)
	}
	s.st.update(func(st *State) error { st.Places.Enabled = false; return nil })
	s.placesCheck(t.Context())
	if _, err := os.Stat(s.placesDir()); !os.IsNotExist(err) {
		t.Errorf("turned off, its folder is still there: %v", err)
	}
	if _, out := get("/api/places?ip=1.2.3.4"); out["ready"] != false {
		t.Errorf("off again: %v", out)
	}
}
