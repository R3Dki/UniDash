package unidash

// receive_pyroscope.go: profiles pushed with Pyroscope's APIs (unidash receive pyroscope, :4040, and the main port's
// /ingest and push.v1.PusherService/Push, which call the decoders here): POST /ingest from Pyroscope's SDKs and
// agents (pprof, or folded stacks; JFR isn't read yet), and Connect's push.v1.PusherService/Push from Grafana Alloy.
// Receivers print what they get as {"profiles":[{"ts", "labels", "pprof"}]} (docs/profiles.md).

import (
	"bytes"
	"cmp"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// profileMsg is a profile as receivers print it in {"profiles":[...]}, and as the main port's routes get it.
type profileMsg struct {
	TS     string            `json:"ts,omitempty"`     // RFC 3339
	Labels map[string]string `json:"labels,omitempty"` // service_name, __name__ when the sender says, and the sender's others
	Pprof  []byte            `json:"pprof"`            // gzipped; base64 in JSON
	p      *pprofProfile     // decoded, for a receiver's figures (receive_stats.go)
}

// profiles prints profiles as {"profiles":[...]} messages: a big profile goes alone in one.
func (o *rcvOut) profiles(ms []profileMsg) {
	rcvPrint(o, "profiles", ms)
	o.stats.profilesIn(ms)
}

// pyroscopeHandler answers one of Pyroscope's push endpoints with decode; connect ones answer as Connect does. gRPC
// pushes (Alloy with gRPC on) go to the gRPC handler.
func (c *rcvConfig) pyroscopeHandler(sem *rcvSlots, out *rcvOut, decode func(r *http.Request) ([]profileMsg, error), connect bool) http.HandlerFunc {
	if dir := os.Getenv("UNIDASH_STATE"); dir != "" { // a module's own folder
		rcvBases.use(filepath.Join(dir, "profile-bases"))
	}
	viaGRPC := c.grpc(sem, func(msg []byte) ([]byte, error) {
		ms, err := pyroscopePushBody(msg, true, rcvBases.baser(), pprofRcvBytes)
		out.profiles(ms)
		return nil, err
	})
	return func(w http.ResponseWriter, r *http.Request) {
		if connect && strings.HasPrefix(r.Header.Get("Content-Type"), "application/grpc") {
			viaGRPC(w, r)
			return
		}
		if !c.authorized(r) {
			w.Header().Set("WWW-Authenticate", `Basic realm="unidash"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		release, err := sem.take(w, r)
		if err == nil {
			defer release()
		}
		var ms []profileMsg
		if err == nil {
			ms, err = decode(r)
		}
		if err != nil {
			if connect {
				connectFail(w, http.StatusBadRequest, "invalid_argument", err.Error())
			} else {
				http.Error(w, err.Error(), http.StatusBadRequest)
			}
			return
		}
		out.profiles(ms)
		if connect {
			connectReply(w, r, nil, struct{}{}) // an empty PushResponse
		}
	}
}

// pyroscopeSuffixes are the app name endings Pyroscope's agents use (app.cpu): the profile's name, its sample type
// and unit, and its period type and unit.
var pyroscopeSuffixes = map[string][5]string{
	"cpu":            {"process_cpu", "cpu", "nanoseconds", "cpu", "nanoseconds"},
	"itimer":         {"process_cpu", "cpu", "nanoseconds", "cpu", "nanoseconds"},
	"wall":           {"wall", "wall", "nanoseconds", "wall", "nanoseconds"},
	"alloc_objects":  {"memory", "alloc_objects", "count", "space", "bytes"},
	"alloc_space":    {"memory", "alloc_space", "bytes", "space", "bytes"},
	"inuse_objects":  {"memory", "inuse_objects", "count", "space", "bytes"},
	"inuse_space":    {"memory", "inuse_space", "bytes", "space", "bytes"},
	"goroutines":     {"goroutines", "goroutine", "count", "goroutine", "count"},
	"mutex_count":    {"mutex", "contentions", "count", "contentions", "count"},
	"mutex_duration": {"mutex", "delay", "nanoseconds", "contentions", "count"},
	"block_count":    {"block", "contentions", "count", "contentions", "count"},
	"block_duration": {"block", "delay", "nanoseconds", "contentions", "count"},
}

// pyroscopeName reads /ingest's name: app.cpu{env=prod,region=eu}. The app is the service; a known ending names the
// profile (pyroscopeSuffixes; "" without one).
func pyroscopeName(s string) (service, suffix string, labels map[string]string, err error) {
	app, tags, hasTags := strings.Cut(s, "{")
	labels = map[string]string{}
	if hasTags {
		var ok bool
		if tags, ok = strings.CutSuffix(strings.TrimSpace(tags), "}"); !ok {
			return "", "", nil, errors.New("name is app.cpu{label=value,...}")
		}
		for _, kv := range strings.Split(tags, ",") {
			if k, v, _ := strings.Cut(kv, "="); strings.TrimSpace(k) != "" {
				labels[strings.TrimSpace(k)] = strings.TrimSpace(v)
			}
		}
	}
	service = strings.TrimSpace(app)
	if i := strings.LastIndexByte(service, '.'); i > 0 {
		if _, ok := pyroscopeSuffixes[service[i+1:]]; ok {
			service, suffix = service[:i], service[i+1:]
		}
	}
	if service == "" {
		return "", "", nil, errors.New("name=app.cpu{label=value} is needed")
	}
	labels["service_name"] = service
	if suffix != "" {
		labels["__name__"] = pyroscopeSuffixes[suffix][0]
	}
	return service, suffix, labels, nil
}

// pyroscopeIngest decodes Pyroscope's POST /ingest?name=app.cpu{env=prod}&from=&until=&format=pprof|folded|jfr
// &sampleRate=&spyName=&units=&aggregationType=: a pprof body, a multipart one (profile, prev_profile,
// sample_type_config), folded stacks ("main;work;spin 120" a line), or a JFR recording (jfr.go; multipart: jfr and
// labels). aggregationType=average, or sample_type_config's "aggregation": "average", marks profiles to be averaged
// over time rather than added up (pprofProfile.averaged). base keeps the series sent whole. A pprof may unzip to at
// most limit bytes (pprofPush), a JFR recording to pprofRcvBytes.
func pyroscopeIngest(r *http.Request, base profileBaser, limit int) ([]profileMsg, error) {
	q := r.URL.Query()
	_, suffix, labels, err := pyroscopeName(q.Get("name"))
	if err != nil {
		return nil, err
	}
	now := time.Now().UnixNano()
	from, given := pyroscopeTime(q.Get("from"), now)
	if !given {
		from = now
	}
	until, ok := pyroscopeTime(q.Get("until"), now)
	if !ok || until < from {
		until = from
	}
	// when sets a profile's time as Pyroscope does: from and until when given, else its own, else when it came.
	when := func(p *pprofProfile) {
		if given || p.timeNanos == 0 {
			p.timeNanos, p.durationNanos = from, until-from
		}
	}
	format, ctype := q.Get("format"), r.Header.Get("Content-Type")
	rate, _ := strconv.ParseInt(q.Get("sampleRate"), 10, 64)
	if rate <= 0 || rate > 1e9 {
		rate = 100
	}
	body, _, err := rcvBody(nil, r)
	if err != nil {
		return nil, err
	}
	parts := map[string][]byte{}
	if mt, params, _ := mime.ParseMediaType(ctype); mt == "multipart/form-data" {
		mr := multipart.NewReader(bytes.NewReader(body), params["boundary"])
		for {
			part, err := mr.NextPart()
			if err == io.EOF {
				break
			} else if err != nil {
				return nil, fmt.Errorf("bad multipart body: %w", err)
			}
			b, err := io.ReadAll(part)
			if err != nil {
				return nil, fmt.Errorf("bad multipart body: %w", err)
			}
			parts[part.FormName()] = b
		}
	}
	if format == "jfr" || strings.Contains(ctype, "jfr") || parts["jfr"] != nil {
		rec := body
		if parts["jfr"] != nil {
			rec = parts["jfr"]
		}
		profs, err := jfrProfiles(rec, parts["labels"], suffix, 1e9/rate)
		if err != nil {
			return nil, err
		}
		var out []profileMsg
		for _, jp := range profs {
			l := maps.Clone(labels)
			l["__name__"] = jp.name
			when(jp.p)
			out = append(out, profileMsgOf(jp.p, nil, l))
		}
		return out, nil
	}
	var p *pprofProfile
	push := newPprofPush(limit, len(body))
	switch {
	case len(parts) > 0:
		if p, err = push.decode(parts["profile"]); err != nil {
			return nil, err
		}
		var config map[string]struct {
			Units       string `json:"units"`
			Aggregation string `json:"aggregation"`
			DisplayName string `json:"display-name"`
			Cumulative  bool   `json:"cumulative"`
		}
		json.Unmarshal(parts["sample_type_config"], &config)
		if prev := parts["prev_profile"]; len(prev) > 0 {
			pp, err := push.decode(prev)
			if err != nil {
				return nil, err
			}
			cumulative := make([]bool, len(p.sampleType))
			for i, t := range p.sampleType {
				c, ok := config[p.strs[t.typ]]
				cumulative[i] = ok && c.Cumulative || !ok && profileCumulative[p.strs[t.typ]]
			}
			if p, err = pprofDelta(p, pp, cumulative); err != nil {
				return nil, err
			}
		}
		for i, t := range p.sampleType { // the names, units and aggregation the sender gives its types
			c, ok := config[p.strs[t.typ]]
			if !ok {
				continue
			}
			if c.DisplayName != "" {
				p.sampleType[i].typ = p.addString(c.DisplayName)
			}
			if u := pyroscopeUnits[c.Units]; u != "" || c.Units != "" {
				p.sampleType[i].unit = p.addString(cmp.Or(u, c.Units))
			}
			if c.Aggregation == "average" {
				p.comments = append(p.comments, p.addString(profileAverage+":"+p.strs[p.sampleType[i].typ]))
			}
		}
	case format == "pprof" || format == "" && bytes.HasPrefix(body, []byte{0x1f, 0x8b}):
		if p, err = push.decode(body); err != nil {
			return nil, err
		}
	case format == "" || format == "folded" || format == "collapsed":
		st, ok := pyroscopeSuffixes[suffix]
		if !ok {
			st = pyroscopeSuffixes["cpu"] // Pyroscope's default
		}
		scale, period := int64(1), int64(0)
		if st[2] == "nanoseconds" && st[3] != "contentions" && cmp.Or(q.Get("units"), "samples") == "samples" {
			scale, period = 1e9/rate, 1e9/rate // a sample stands for this much time
		}
		if p, err = foldedPprof(body, st, scale, period, from, until-from); err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("format %q isn't read: send pprof, JFR or folded (collapsed) stacks", format)
	}
	if q.Get("aggregationType") == "average" {
		p.comments = append(p.comments, p.addString(profileAverage))
	}
	when(p)
	if p = base(p, labels); p == nil {
		return nil, nil
	}
	return []profileMsg{profileMsgOf(p, nil, labels)}, nil
}

// pyroscopeTime reads /ingest's from or until as Pyroscope does: unix seconds (or milliseconds, microseconds or
// nanoseconds, told apart by size), RFC 3339, now, or now less a duration (now-1h, now-30s, now-7d).
func pyroscopeTime(v string, now int64) (int64, bool) {
	if v == "now" {
		return now, true
	}
	if ago, ok := strings.CutPrefix(v, "now-"); ok {
		d, err := parseLokiDuration(ago)
		return now - int64(d), err == nil && d >= 0
	}
	return parseLogTime(v)
}

// pyroscopeUnits are pprof's names for the units Pyroscope's sample_type_config gives.
var pyroscopeUnits = map[string]string{"samples": "count", "objects": "count", "goroutines": "count", "lock_samples": "count",
	"lock_nanoseconds": "nanoseconds", "bytes": "bytes", "nanoseconds": "nanoseconds"}

// addString adds s to the profile's strings and returns its index.
func (p *pprofProfile) addString(s string) int64 {
	if i := slices.Index(p.strs, s); i >= 0 {
		return int64(i)
	}
	p.strs = append(p.strs, s)
	return int64(len(p.strs) - 1)
}

// foldedPprof makes a pprof of one sample type, st as pyroscopeSuffixes has them, from folded stacks: a line is a
// stack, root first, frames split by ";", and its count, which scale multiplies.
func foldedPprof(text []byte, st [5]string, scale, period, t0, dur int64) (*pprofProfile, error) {
	b := newPprofBuilder(false)
	b.sampleType(st[1], st[2])
	b.p.periodType = pprofType{b.str(st[3]), b.str(st[4])}
	b.p.period, b.p.timeNanos, b.p.durationNanos = period, t0, dur
	var stack []uint64
	for _, line := range strings.Split(string(text), "\n") {
		if line = strings.TrimSpace(line); line == "" {
			continue
		}
		i := strings.LastIndexAny(line, " \t")
		if i < 0 {
			return nil, errors.New("folded stacks are lines like main;work;spin 120")
		}
		n, err := strconv.ParseInt(line[i+1:], 10, 64)
		if err != nil {
			return nil, errors.New("folded stacks are lines like main;work;spin 120")
		}
		frames := strings.Split(strings.TrimSpace(line[:i]), ";")
		stack = stack[:0]
		for j := len(frames) - 1; j >= 0; j-- {
			f := b.function(frames[j], frames[j], "", 0)
			stack = append(stack, b.location(0, 0, []pprofLine{{function: f}}, false))
		}
		b.sample(stack, []int64{n * scale}, nil)
	}
	return b.profile(), nil
}

// pyroscopePush decodes a Connect push.v1.PusherService/Push, protobuf or JSON.
func pyroscopePush(r *http.Request) ([]profileMsg, error) {
	body, _, err := rcvBody(nil, r)
	if err != nil {
		return nil, err
	}
	return pyroscopePushBody(body, !strings.Contains(r.Header.Get("Content-Type"), "json"), rcvBases.baser(), pprofRcvBytes)
}

// pyroscopePushBody decodes PushRequest{series=1: RawProfileSeries{labels=1: LabelPair{name=1, value=2},
// samples=2: RawSample{raw_profile=1, ID=2}}}, protobuf or JSON; base keeps the series sent whole. Each pprof may
// unzip to at most limit bytes (pprofPush).
func pyroscopePushBody(body []byte, proto bool, base profileBaser, limit int) ([]profileMsg, error) {
	type series struct {
		labels map[string]string
		raws   [][]byte
	}
	var all []series
	if proto {
		err := rcvPB(body, func(num int, _ uint64, b []byte) error {
			if num != 1 {
				return nil
			}
			s := series{labels: map[string]string{}}
			err := rcvPB(b, func(num int, _ uint64, b []byte) error {
				var name, value string
				err := rcvPB(b, func(n int, _ uint64, f []byte) error {
					switch {
					case num == 1 && n == 1:
						name = string(f)
					case num == 1 && n == 2:
						value = string(f)
					case num == 2 && n == 1:
						s.raws = append(s.raws, f)
					}
					return nil
				})
				if num == 1 {
					s.labels[name] = value
				}
				return err
			})
			all = append(all, s)
			return err
		})
		if err != nil {
			return nil, errors.New("bad PushRequest")
		}
	} else {
		var req struct {
			Series []struct {
				Labels []struct {
					Name  string `json:"name"`
					Value string `json:"value"`
				} `json:"labels"`
				Samples []struct {
					RawProfile []byte `json:"rawProfile"`
				} `json:"samples"`
			} `json:"series"`
		}
		if err := rcvUnmarshal(body, &req); err != nil {
			return nil, fmt.Errorf("bad PushRequest: %w", err)
		}
		for _, s := range req.Series {
			x := series{labels: map[string]string{}}
			for _, l := range s.Labels {
				x.labels[l.Name] = l.Value
			}
			for _, sm := range s.Samples {
				x.raws = append(x.raws, sm.RawProfile)
			}
			all = append(all, x)
		}
	}
	var out []profileMsg
	q := newPprofPush(limit, len(body))
	for _, s := range all {
		for _, raw := range s.raws {
			p, err := q.decode(raw)
			if err != nil {
				return nil, err
			}
			if p.timeNanos == 0 {
				p.timeNanos = time.Now().UnixNano()
			}
			kept := base(p, s.labels)
			if kept == nil {
				continue
			}
			if kept != p { // a delta: its own pprof
				raw = nil
			} else if len(raw) < 2 || raw[0] != 0x1f || raw[1] != 0x8b {
				raw = nil
			}
			out = append(out, profileMsgOf(kept, raw, s.labels))
		}
	}
	return out, nil
}

// profileCumulative are the sample types Go counts from a program's start: its allocations, block and mutex profiles.
var profileCumulative = map[string]bool{"alloc_objects": true, "alloc_space": true, "contentions": true, "delay": true}

// profileBases holds each series' last profile sent whole (labelled __delta__="false", as Alloy scrapes Go's
// allocations, mutex and block profiles), so the next one is kept as the difference. They're saved in a file (use)
// at most every 30 seconds, so a restart carries on. A receiver keeps its in rcvBases; the server its own
// (Server.bases), each organization's apart, on one instance per series in a cluster (cluster_profiles.go).
type profileBases struct {
	sync.Mutex
	m     map[string]profileBaseOf // by key: the series' labelKey, after its sender's scope
	bytes int
	file  string
	dirty bool // a save is due
}

func newProfileBases() *profileBases { return &profileBases{m: map[string]profileBaseOf{}} }

// rcvBases are a receiver's: one process, one sender.
var rcvBases = newProfileBases()

// A profileBaser gives a profile as kept (profileBases.base): the decoders take one.
type profileBaser func(p *pprofProfile, labels map[string]string) *pprofProfile

// baser keeps each series by its labels.
func (b *profileBases) baser() profileBaser {
	return func(p *pprofProfile, labels map[string]string) *pprofProfile {
		return b.base(p, labels, labelKey(labels))
	}
}

type profileBaseOf struct {
	t    int64  // unix ns, when it came
	data []byte // its pprof, uncompressed
}

const (
	profileBaseGap   = int64(time.Hour) // a base older than this only starts the count again
	profileBaseMax   = 1000             // series kept; past it (or profileBaseBytes), the oldest go
	profileBaseBytes = 48 << 20         // under what gunzipPprof reads back
)

// profileCumulativeTypes says which of p's sample types are cumulative when p is sent whole; nil when it needs no
// base.
func profileCumulativeTypes(p *pprofProfile, labels map[string]string) []bool {
	if labels["__delta__"] != "false" {
		return nil
	}
	cumulative := make([]bool, len(p.sampleType))
	for i, t := range p.sampleType {
		cumulative[i] = profileCumulative[p.strs[t.typ]]
	}
	if !slices.Contains(cumulative, true) {
		return nil
	}
	return cumulative
}

// base is p as kept, its series' base under key: for a series sent whole, its cumulative sample types less the
// series' last profile's. nil for one that only starts the count: the series' first, or the first after more than
// profileBaseGap without one (the difference would pile the whole gap onto one moment). A profile whose counts went
// down (the program restarted) is kept whole: what it counted since it started.
func (b *profileBases) base(p *pprofProfile, labels map[string]string, key string) *pprofProfile {
	cumulative := profileCumulativeTypes(p, labels)
	if cumulative == nil {
		return p
	}
	now := time.Now().UnixNano()
	b.Lock()
	prev, had := b.m[key]
	b.put(key, profileBaseOf{now, p.encode()})
	if b.file != "" && !b.dirty {
		b.dirty = true
		time.AfterFunc(30*time.Second, func() { b.save() })
	}
	b.Unlock()
	if !had || now-prev.t > profileBaseGap {
		return nil
	}
	pp, err := decodePprof(prev.data)
	if err != nil {
		return nil
	}
	for i := range cumulative {
		if j := slices.IndexFunc(pp.sampleType, func(t pprofType) bool { return pp.strs[t.typ] == p.strs[p.sampleType[i].typ] }); cumulative[i] && j >= 0 && valueSum(p, i) < valueSum(pp, j) {
			return p
		}
	}
	d, err := pprofDelta(p, pp, cumulative)
	if err != nil {
		return p // other sample types than the last one: kept whole, and the base from now on
	}
	return d
}

func valueSum(p *pprofProfile, i int) (t int64) {
	for _, s := range p.samples {
		t += s.values[i]
	}
	return t
}

// put keeps a base, the oldest going while there are too many. The caller holds b.
func (b *profileBases) put(key string, x profileBaseOf) {
	b.bytes += len(x.data) - len(b.m[key].data)
	b.m[key] = x
	for len(b.m) > profileBaseMax || b.bytes > profileBaseBytes {
		oldest := ""
		for k, y := range b.m {
			if oldest == "" || y.t < b.m[oldest].t {
				oldest = k
			}
		}
		b.bytes -= len(b.m[oldest].data)
		delete(b.m, oldest)
	}
}

// use keeps the bases in file from now on, taking the ones it has that aren't too old.
func (b *profileBases) use(file string) {
	raw, _ := os.ReadFile(file)
	if len(raw) > 0 {
		raw, _ = gunzipPprof(raw, pprofMaxBytes) // a gzip of at most profileBaseBytes and change
	}
	now := time.Now().UnixNano()
	b.Lock()
	defer b.Unlock()
	b.file = file
	for len(raw) > 0 {
		key, rest, ok := takeBytes(raw)
		t, n := binary.Varint(rest)
		if !ok || n <= 0 {
			break
		}
		data, rest, ok := takeBytes(rest[n:])
		if !ok {
			break
		}
		if now-t <= profileBaseGap {
			if _, have := b.m[string(key)]; !have {
				b.put(string(key), profileBaseOf{t, slices.Clone(data)})
			}
		}
		raw = rest
	}
}

// save writes the bases to their file, gzipped: each one's key, time and pprof, the lengths as varints.
func (b *profileBases) save() error {
	b.Lock()
	file, list := b.file, maps.Clone(b.m)
	b.dirty = false
	b.Unlock()
	if file == "" {
		return nil
	}
	var raw []byte
	for k, x := range list {
		raw = append(binary.AppendUvarint(raw, uint64(len(k))), k...)
		raw = binary.AppendVarint(raw, x.t)
		raw = append(binary.AppendUvarint(raw, uint64(len(x.data))), x.data...)
	}
	return writeAtomic(file, gzipPprof(raw))
}

// profileMsgOf is a decoded profile as a message: gz is its pprof gzipped, if the sender's still is; labels starting
// with __ go but __name__.
func profileMsgOf(p *pprofProfile, gz []byte, labels map[string]string) profileMsg {
	if gz == nil {
		gz = gzipPprof(p.encode())
	}
	kept := maps.Clone(labels)
	maps.DeleteFunc(kept, func(k, v string) bool { return v == "" || strings.HasPrefix(k, "__") && k != "__name__" })
	return profileMsg{TS: rcvNanos(cmp.Or(p.timeNanos, time.Now().UnixNano())), Labels: kept, Pprof: gz, p: p}
}
