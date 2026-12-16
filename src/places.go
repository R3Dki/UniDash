package unidash

// Places of IP addresses: where an address is, from DB-IP's free IP to City Lite database (CC BY 4.0), for maps of
// traffic like the firewall module's. Opt-in: Server settings → IP places turns it on, which downloads the database
// (about 130 MB) into the data folder and gets the new one each month. GET /api/places answers for any logged-in user,
// server source or agent; private and reserved addresses are "local" without the database.

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// PlacesSettings are the server's: whether IP places are on.
type PlacesSettings struct {
	Enabled bool `json:"enabled"`
}

// Place is where an address is. Local ones (private, loopback, link-local, CGNAT, reserved) have only Local.
type Place struct {
	Country     string  `json:"country,omitempty"` // ISO 3166 alpha-2, like IT
	CountryName string  `json:"countryName,omitempty"`
	Region      string  `json:"region,omitempty"`
	City        string  `json:"city,omitempty"`
	Lat         float64 `json:"lat"`
	Lon         float64 `json:"lon"`
	Known       bool    `json:"known"`           // the database had it
	Local       bool    `json:"local,omitempty"` // not on the internet
}

const (
	placesCredit = "IP geolocation by DB-IP"
	placesLink   = "https://db-ip.com"
	placesFile   = "dbip-city-lite.mmdb"
)

// placesURL is DB-IP's monthly file; tests point it elsewhere.
var placesURL = func(month time.Time) string {
	return "https://download.db-ip.com/free/dbip-city-lite-" + month.Format("2006-01") + ".mmdb.gz"
}

// placesDB is the server's database and how getting it went.
type placesDB struct {
	mu      sync.RWMutex
	db      *mmdb
	built   time.Time // the file's month
	err     string    // the last download's error
	busy    bool
	cache   map[netip.Addr]Place
	wake    chan struct{}
	started sync.Once
}

func (p *placesDB) poke() {
	p.started.Do(func() { p.wake = make(chan struct{}, 1) })
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

// lookup is where ip is: local ones without the database; ok is false when it's off or isn't there.
func (p *placesDB) lookup(ip netip.Addr) (Place, bool) {
	ip = ip.Unmap()
	if localAddr(ip) {
		return Place{Local: true}, true
	}
	p.mu.RLock()
	db, pl, hit := p.db, Place{}, false
	if p.cache != nil {
		pl, hit = p.cache[ip]
	}
	p.mu.RUnlock()
	if db == nil {
		return Place{}, false
	}
	if hit {
		return pl, true
	}
	if rec, err := db.lookup(ip); err == nil && rec != nil {
		pl = placeOf(rec)
	}
	p.mu.Lock()
	if p.cache == nil || len(p.cache) > 100000 {
		p.cache = map[netip.Addr]Place{}
	}
	p.cache[ip] = pl
	p.mu.Unlock()
	return pl, true
}

var cgnat, reserved4 = netip.MustParsePrefix("100.64.0.0/10"), netip.MustParsePrefix("240.0.0.0/4")

// localAddr says ip isn't on the internet: private, loopback, link-local, multicast, CGNAT, unspecified or reserved.
func localAddr(ip netip.Addr) bool {
	return !ip.IsValid() || ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsMulticast() || ip.IsUnspecified() || cgnat.Contains(ip) || reserved4.Contains(ip) ||
		ip.Is4() && (ip.As4()[0] == 0 || ip.As4() == [4]byte{255, 255, 255, 255})
}

// placeOf reads DB-IP's record (GeoIP2 City's layout).
func placeOf(rec map[string]any) Place {
	name := func(m any) string {
		n, _ := m.(map[string]any)["names"].(map[string]any)
		s, _ := n["en"].(string)
		return s
	}
	pl := Place{Known: true}
	if c, ok := rec["country"].(map[string]any); ok {
		pl.Country, _ = c["iso_code"].(string)
		pl.CountryName = name(c)
	}
	if c, ok := rec["city"].(map[string]any); ok {
		pl.City = name(c)
	}
	if s, ok := rec["subdivisions"].([]any); ok && len(s) > 0 {
		pl.Region = name(s[0])
	}
	if l, ok := rec["location"].(map[string]any); ok {
		pl.Lat, _ = l["latitude"].(float64)
		pl.Lon, _ = l["longitude"].(float64)
		pl.Lat, pl.Lon = math.Round(pl.Lat*1e4)/1e4, math.Round(pl.Lon*1e4)/1e4
	}
	return pl
}

// ---- the server's side

func (s *Server) placesDir() string { return filepath.Join(s.st.dir, "places") }

func (s *Server) placesOn() bool {
	on := false
	s.st.view(func(st *State) { on = st.Places.Enabled })
	return on
}

// placesLoop opens the database when it's on, downloads it when it's missing or a month old (looking again every
// few hours, and at once when the setting changes), and closes and removes it when it's turned off.
func (s *Server) placesLoop() {
	p := &s.places
	p.poke()
	tick := time.NewTicker(6 * time.Hour)
	defer tick.Stop()
	for {
		s.placesCheck(s.ctx)
		select {
		case <-s.ctx.Done():
			p.mu.Lock()
			if p.db != nil {
				p.db.close()
			}
			p.mu.Unlock()
			return
		case <-tick.C:
		case <-p.wake:
		}
	}
}

func (s *Server) placesCheck(ctx context.Context) {
	p, dir := &s.places, s.placesDir()
	file := filepath.Join(dir, placesFile)
	if !s.placesOn() {
		p.mu.Lock()
		if p.db != nil {
			p.db.close()
			p.db, p.cache = nil, nil
		}
		p.mu.Unlock()
		os.RemoveAll(dir) // off is off: its 130 MB go too
		return
	}
	p.mu.RLock()
	open := p.db != nil
	p.mu.RUnlock()
	if !open {
		if db, err := openMMDB(file); err == nil {
			s.placesUse(db)
		}
	}
	p.mu.RLock()
	fresh := p.db != nil && time.Since(p.built) < 32*24*time.Hour
	p.mu.RUnlock()
	if fresh {
		return
	}
	p.mu.Lock()
	p.busy = true
	p.mu.Unlock()
	err := s.placesDownload(ctx, file)
	p.mu.Lock()
	p.busy, p.err = false, ""
	if err != nil {
		p.err = err.Error()
	}
	p.mu.Unlock()
	if err != nil {
		log.Printf("IP places: %v", err)
		return
	}
	if db, err := openMMDB(file); err == nil {
		s.placesUse(db)
	}
}

func (s *Server) placesUse(db *mmdb) {
	p := &s.places
	p.mu.Lock()
	if p.db != nil {
		p.db.close()
	}
	p.db, p.cache, p.built = db, nil, time.Unix(int64(db.meta.epoch), 0)
	p.mu.Unlock()
}

// placesDownload gets this month's file, or last month's while this month's isn't out yet, unpacked into file.
func (s *Server) placesDownload(ctx context.Context, file string) error {
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return err
	}
	now := time.Now().UTC()
	var last error
	for _, m := range []time.Time{now, now.AddDate(0, 0, -now.Day())} {
		ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
		last = placesFetch(ctx, placesURL(m), file)
		cancel()
		if last == nil || !errors.Is(last, errNotFound) {
			return last
		}
	}
	return last
}

func placesFetch(ctx context.Context, url, file string) error {
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return fmt.Errorf("%s: %w", url, errNotFound)
	case resp.StatusCode != http.StatusOK:
		return fmt.Errorf("%s: %s", url, resp.Status)
	}
	zr, err := gzip.NewReader(resp.Body)
	if err != nil {
		return fmt.Errorf("%s: %v", url, err)
	}
	tmp := file + ".new"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	defer os.Remove(tmp)
	n, err := io.Copy(f, io.LimitReader(zr, 2<<30))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil && n >= 2<<30 {
		err = errors.New("over 2 GB unpacked")
	}
	if err != nil {
		return fmt.Errorf("%s: %v", url, err)
	}
	db, err := openMMDB(tmp) // only a file that reads replaces the one there
	if err != nil {
		return fmt.Errorf("%s: %v", url, err)
	}
	db.close()
	return os.Rename(tmp, file)
}

func (s *Server) placesRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/places", s.getPlaces)
	mux.HandleFunc("POST /api/places", s.getPlaces)
	mux.HandleFunc("GET /api/places/settings", s.serverAdmin(s.getPlacesSettings))
	mux.HandleFunc("PUT /api/places/settings", s.serverAdmin(s.putPlacesSettings))
}

// getPlaces answers where addresses are: ?ip=…&ip=… (up to 256), or a POST of {"ips": […]} (up to 10,000).
func (s *Server) getPlaces(w http.ResponseWriter, r *http.Request) {
	internal, agent := s.bearer(r)
	if _, u := s.who(r); u == nil && !internal && agent == "" {
		http.Error(w, "login required", http.StatusUnauthorized)
		return
	}
	ips, most := r.URL.Query()["ip"], 256
	if r.Method == "POST" {
		var in struct {
			IPs []string `json:"ips"`
		}
		if !readJSON(w, r, &in) {
			return
		}
		ips, most = in.IPs, 10000
	}
	if len(ips) > most {
		http.Error(w, fmt.Sprintf("at most %d addresses at once", most), http.StatusBadRequest)
		return
	}
	out, ready := map[string]Place{}, false
	s.places.mu.RLock()
	ready = s.places.db != nil
	s.places.mu.RUnlock()
	for _, x := range ips {
		ip, err := netip.ParseAddr(x)
		if err != nil {
			http.Error(w, fmt.Sprintf("%q isn't an IP address", x), http.StatusBadRequest)
			return
		}
		if pl, ok := s.places.lookup(ip); ok {
			out[x] = pl
		}
	}
	writeJSON(w, map[string]any{"places": out, "ready": ready, "credit": placesCredit, "link": placesLink})
}

func (s *Server) getPlacesSettings(w http.ResponseWriter, r *http.Request) {
	p := &s.places
	p.mu.RLock()
	defer p.mu.RUnlock()
	out := map[string]any{"enabled": s.placesOn(), "ready": p.db != nil, "downloading": p.busy, "error": p.err, "credit": placesCredit, "link": placesLink}
	if p.db != nil {
		out["built"] = p.built.Unix()
		out["size"] = p.db.size
	}
	writeJSON(w, out)
}

func (s *Server) putPlacesSettings(w http.ResponseWriter, r *http.Request) {
	var in PlacesSettings
	if !readJSON(w, r, &in) {
		return
	}
	if err := s.st.update(func(st *State) error { st.Places = in; return nil }); err != nil {
		httpError(w, err)
		return
	}
	s.places.poke()
	w.WriteHeader(http.StatusNoContent)
}

// ---- MaxMind DB, the format DB-IP's file is in (https://maxmind.github.io/MaxMind-DB/), read with the standard
// library: the search tree and data section are read from the file as needed, not loaded.

type mmdb struct {
	f    *os.File
	size int64
	meta struct {
		nodes, recSize, ipVersion uint
		epoch                     uint64
	}
	treeSize, dataStart int64
	v4Start             uint
}

var mmdbMarker = []byte("\xab\xcd\xefMaxMind.com")

func openMMDB(path string) (*mmdb, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	db := &mmdb{f: f, size: st.Size()}
	if err := db.readMeta(); err != nil {
		f.Close()
		return nil, err
	}
	return db, nil
}

func (db *mmdb) close() { db.f.Close() }

func (db *mmdb) readMeta() error {
	n := min(db.size, 128<<10) // the metadata is in the last 128 KB
	tail := make([]byte, n)
	if _, err := db.f.ReadAt(tail, db.size-n); err != nil {
		return err
	}
	i := bytes.LastIndex(tail, mmdbMarker)
	if i < 0 {
		return errors.New("not a MaxMind DB file")
	}
	d := mmdbDecoder{src: bytesAt(tail), base: int64(i + len(mmdbMarker))}
	v, _, err := d.decode(d.base, 0)
	if err != nil {
		return fmt.Errorf("its metadata: %v", err)
	}
	m, _ := v.(map[string]any)
	u := func(k string) uint64 { x, _ := m[k].(uint64); return x }
	db.meta.nodes, db.meta.recSize, db.meta.ipVersion, db.meta.epoch = uint(u("node_count")), uint(u("record_size")), uint(u("ip_version")), u("build_epoch")
	if db.meta.recSize != 24 && db.meta.recSize != 28 && db.meta.recSize != 32 || db.meta.nodes == 0 {
		return fmt.Errorf("record size %d, %d nodes: not a database this reads", db.meta.recSize, db.meta.nodes)
	}
	db.treeSize = int64(db.meta.recSize) * 2 / 8 * int64(db.meta.nodes)
	db.dataStart = db.treeSize + 16
	if db.dataStart > db.size {
		return errors.New("cut short")
	}
	if db.meta.ipVersion == 6 { // IPv4 addresses are under ::/96
		node := uint(0)
		for i := 0; i < 96 && node < db.meta.nodes; i++ {
			l, _, err := db.node(node)
			if err != nil {
				return err
			}
			node = l
		}
		db.v4Start = node
	}
	return nil
}

// node is a node's two records.
func (db *mmdb) node(n uint) (left, right uint, err error) {
	sz := int64(db.meta.recSize) / 4
	b := make([]byte, sz)
	if _, err := db.f.ReadAt(b, int64(n)*sz); err != nil {
		return 0, 0, err
	}
	switch db.meta.recSize {
	case 24:
		return uint(b[0])<<16 | uint(b[1])<<8 | uint(b[2]), uint(b[3])<<16 | uint(b[4])<<8 | uint(b[5]), nil
	case 28:
		return uint(b[3]&0xf0)<<20 | uint(b[0])<<16 | uint(b[1])<<8 | uint(b[2]), uint(b[3]&0x0f)<<24 | uint(b[4])<<16 | uint(b[5])<<8 | uint(b[6]), nil
	}
	return uint(binary.BigEndian.Uint32(b[:4])), uint(binary.BigEndian.Uint32(b[4:])), nil
}

// lookup is ip's record, or nil.
func (db *mmdb) lookup(ip netip.Addr) (map[string]any, error) {
	var bits []byte
	node := uint(0)
	if ip.Is4() {
		a := ip.As4()
		bits = a[:]
		if db.meta.ipVersion == 6 {
			node = db.v4Start
		}
	} else {
		if db.meta.ipVersion == 4 {
			return nil, nil
		}
		a := ip.As16()
		bits = a[:]
	}
	for i := 0; i < len(bits)*8 && node < db.meta.nodes; i++ {
		l, r, err := db.node(node)
		if err != nil {
			return nil, err
		}
		if bits[i/8]&(0x80>>(i%8)) == 0 {
			node = l
		} else {
			node = r
		}
	}
	if node <= db.meta.nodes {
		return nil, nil // == nodes: not in it
	}
	off := int64(node-db.meta.nodes) - 16
	d := mmdbDecoder{src: db.f, base: db.dataStart}
	v, _, err := d.decode(db.dataStart+off, 0)
	if err != nil {
		return nil, err
	}
	m, _ := v.(map[string]any)
	return m, nil
}

type bytesAt []byte

func (b bytesAt) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 || off >= int64(len(b)) {
		return 0, io.EOF
	}
	n := copy(p, b[off:])
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

type mmdbDecoder struct {
	src  io.ReaderAt
	base int64 // where pointers count from
}

func (d mmdbDecoder) read(off int64, n int) ([]byte, error) {
	if n < 0 || n > 16<<20 {
		return nil, errors.New("bad size")
	}
	b := make([]byte, n)
	if _, err := d.src.ReadAt(b, off); err != nil {
		return nil, fmt.Errorf("at %d: %v", off, err)
	}
	return b, nil
}

func uintOf(b []byte) uint64 {
	var x uint64
	for _, c := range b {
		x = x<<8 | uint64(c)
	}
	return x
}

// decode reads the value at off: it and where the next one starts.
func (d mmdbDecoder) decode(off int64, depth int) (any, int64, error) {
	if depth > 32 {
		return nil, 0, errors.New("nested too deep")
	}
	c, err := d.read(off, 1)
	if err != nil {
		return nil, 0, err
	}
	off++
	typ, size := int(c[0]>>5), int(c[0]&0x1f)
	if typ == 1 { // a pointer: its value is elsewhere, the next one is after it
		ss := int(c[0]>>3) & 3
		b, err := d.read(off, ss+1)
		if err != nil {
			return nil, 0, err
		}
		v := uint64(c[0] & 7)
		var p uint64
		switch ss {
		case 0:
			p = v<<8 | uintOf(b)
		case 1:
			p = (v<<16 | uintOf(b)) + 2048
		case 2:
			p = (v<<24 | uintOf(b)) + 526336
		default:
			p = uintOf(b)
		}
		x, _, err := d.decode(d.base+int64(p), depth+1)
		return x, off + int64(ss+1), err
	}
	if typ == 0 {
		b, err := d.read(off, 1)
		if err != nil {
			return nil, 0, err
		}
		typ, off = 7+int(b[0]), off+1
	}
	if size >= 29 {
		n := size - 28
		b, err := d.read(off, n)
		if err != nil {
			return nil, 0, err
		}
		off += int64(n)
		size = []int{29, 285, 65821}[n-1] + int(uintOf(b))
	}
	switch typ {
	case 7: // map
		m := make(map[string]any, size)
		for range size {
			k, next, err := d.decode(off, depth+1)
			if err != nil {
				return nil, 0, err
			}
			v, next2, err := d.decode(next, depth+1)
			if err != nil {
				return nil, 0, err
			}
			ks, _ := k.(string)
			m[ks], off = v, next2
		}
		return m, off, nil
	case 11: // array
		a := make([]any, 0, min(size, 1024))
		for range size {
			v, next, err := d.decode(off, depth+1)
			if err != nil {
				return nil, 0, err
			}
			a, off = append(a, v), next
		}
		return a, off, nil
	case 14: // boolean: the size is the value
		return size != 0, off, nil
	}
	b, err := d.read(off, size)
	if err != nil {
		return nil, 0, err
	}
	off += int64(size)
	switch typ {
	case 2:
		return string(b), off, nil
	case 3:
		if size != 8 {
			return nil, 0, errors.New("bad double")
		}
		return math.Float64frombits(binary.BigEndian.Uint64(b)), off, nil
	case 15:
		if size != 4 {
			return nil, 0, errors.New("bad float")
		}
		return float64(math.Float32frombits(binary.BigEndian.Uint32(b))), off, nil
	case 5, 6, 9:
		return uintOf(b), off, nil
	case 8:
		return int64(int32(uint32(uintOf(b)))), off, nil
	case 10, 4:
		return b, off, nil
	}
	return nil, off, nil // end markers, containers: nothing this needs
}
