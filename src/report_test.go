package unidash

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/image/font/gofont/goregular"
	"golang.org/x/image/font/sfnt"
)

// reportSnapshot is a dashboard with a widget of most kinds and its data: query panels of every visualization, a
// module widget with a report layout, one without, and titles in Greek and Cyrillic.
func reportSnapshot(t *testing.T) *snapshot {
	t.Helper()
	to := time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC).UnixMilli()
	from := to - 6*3600_000
	series := func(names ...string) json.RawMessage {
		var out []map[string]any
		for i, n := range names {
			var pts []map[string]any
			for k := range 60 {
				t := from + int64(k)*360_000
				pts = append(pts, map[string]any{"t": t * 1e6, "v": 20 + 15*float64(i) + 10*float64(k%12)/12 + float64(k)/6})
			}
			out = append(out, map[string]any{"labels": map[string]string{"host": n}, "points": pts})
		}
		b, _ := json.Marshal(map[string]any{"kind": "series", "series": out})
		return b
	}
	lines, _ := json.Marshal(map[string]any{"kind": "lines", "lines": []map[string]any{
		{"ts": (to - 1000) * 1e6, "line": "disk sda is 95% full", "labels": map[string]string{"level": "error", "feed": "desk/logs"}},
		{"ts": (to - 5000) * 1e6, "line": "backup finished in 3m12s", "labels": map[string]string{"level": "info", "feed": "nas/logs"}},
	}})
	panels := []struct {
		viz, query string
		extra      string
		x, y, w, h int
		data       json.RawMessage
	}{
		{"timeseries", "cpu", `"unit":"%","thresholds":[{"tone":"good"},{"value":80,"tone":"bad"}]`, 0, 0, 6, 3, series("desk", "nas")},
		{"stat", "load", `"unit":"%","thresholds":[{"tone":"good"},{"value":40,"tone":"warn"}]`, 6, 0, 3, 2, series("desk")},
		{"gauge", "mem", `"unit":"%","max":100,"thresholds":[{"tone":"good"},{"value":60,"tone":"warn"},{"value":90,"tone":"bad"}]`, 9, 0, 3, 2, series("desk")},
		{"bargauge", "disk", `"unit":"%"`, 6, 2, 6, 2, series("a", "b", "c")},
		{"table", "temp", `"unit":"°C"`, 0, 3, 6, 3, series("cpu", "gpu")},
		{"logs", "{feed=\"logs\"}", ``, 6, 4, 6, 3, lines},
		{"heatmap", "lat", ``, 0, 6, 6, 3, series("p50", "p90", "p99")},
		{"pie", "share", `"style":"donut"`, 6, 7, 3, 3, series("x", "y", "z")},
		{"timeline", "up", `"mappings":[{"from":0,"to":30,"text":"Down","tone":"bad"},{"from":30,"to":1000,"text":"Up","tone":"good"}]`, 9, 7, 3, 3, series("web")},
		{"status", "ok", `"thresholds":[{"tone":"good"},{"value":45,"tone":"warn"},{"value":55,"tone":"bad"}]`, 0, 9, 6, 2, series("api", "db")},
		{"histogram", "dur", `"marks":[50,95]`, 6, 10, 6, 3, series("all")},
		{"bars", "req", `"stacked":true`, 0, 11, 6, 3, series("get", "post")},
	}
	var widgets []map[string]any
	queries := map[string]answer{}
	for i, p := range panels {
		opts := fmt.Sprintf(`{"viz":%q,"query":%q%s}`, p.viz, p.query, map[bool]string{true: "", false: "," + p.extra}[p.extra == ""])
		widgets = append(widgets, map[string]any{"id": "p" + strconv.Itoa(i), "feed": "query", "title": strings.ToUpper(p.viz[:1]) + p.viz[1:], "x": p.x, "y": p.y, "w": p.w, "h": p.h, "options": json.RawMessage(opts)})
		queries["q:"+p.query+"\n86\n100"] = answer{Data: p.data}
	}
	widgets = append(widgets,
		map[string]any{"id": "t", "feed": "query", "kind": "text", "title": "Κατάσταση σέρβερ", "x": 6, "y": 13, "w": 6, "h": 3,
			"options": json.RawMessage(`{"viz":"text","text":"# Notes for $host\n\nAll **good** on *desk*, see [the wiki](https://x).\n\n- one\n- two\n\n| a | b |\n|---|---|\n| 1 | 2 |"}`)},
		map[string]any{"id": "m", "feed": "$host/system", "module": "system", "title": "Система", "x": 0, "y": 14, "w": 4, "h": 4},
		map[string]any{"id": "f", "feed": "desk/weather", "module": "weather", "title": "Weather", "x": 4, "y": 14, "w": 2, "h": 3},
	)
	system := map[string]any{"name": "System", "report": json.RawMessage(`[
		{"element": "bar", "label": "CPU", "value": "cpu", "detail": "{cpu|0}% · load {load.0}", "warn": 70, "bad": 90},
		{"element": "bar", "label": "Memory", "value": "mem", "detail": "{memUsed|kb} / {memTotal|kb}"},
		{"element": "keyValue", "items": [["CPU", "{temps.cpu|0}°C"]], "when": "temps"},
		{"element": "chart", "series": [{"key": "cpu", "label": "CPU"}, {"key": "mem", "label": "Memory"}], "unit": "%", "min": 0, "max": 100},
		{"element": "row", "items": [{"element": "text", "text": "{host}", "muted": true}, {"element": "text", "text": "up {uptime|duration}", "muted": true}]}
	]`)}
	board, _ := json.Marshal(map[string]any{"name": "Ops — Übersicht", "theme": map[string]string{}, "widgets": widgets,
		"modules": map[string]any{"system": system, "weather": map[string]any{"name": "Weather"}}, "variables": []map[string]any{{"name": "host", "kind": "custom", "default": "desk"}}})
	var hist bytes.Buffer
	hist.WriteString(`{"fields":["cpu","mem"],"points":[`)
	for k := range 50 {
		if k > 0 {
			hist.WriteString(",")
		}
		fmt.Fprintf(&hist, `{"t":%d,"v":{"cpu":[%g,0,0,1],"mem":[%g,0,0,1]}}`, (from+int64(k)*432_000)/1000, 30+float64(k%10)*5, 55+float64(k)/2)
	}
	hist.WriteString("]}")
	return &snapshot{Name: "Ops — Übersicht", From: from, To: to, Created: to / 1000, Vars: map[string][]string{"host": {"desk"}}, Dashboard: board,
		Frames: []json.RawMessage{
			json.RawMessage(`{"f":"desk/system","m":"system","d":{"host":"desk","cpu":95.4,"mem":61,"memUsed":8123456,"memTotal":16000000,"load":[1.5,1.2,1],"uptime":356000,"temps":{"cpu":51}}}`),
			json.RawMessage(`{"f":"desk/weather","m":"weather","d":{"place":"Roma","forecast":{"current":{"temperature_2m":21.5}}}}`),
		},
		History: map[string]json.RawMessage{"desk/system": hist.Bytes()}, Queries: queries,
		Notes: []annotation{{Time: to - 2*3600_000, Text: "deploy", Tone: "warn"}}}
}

// checkPDF checks a PDF's structure: its header and end, that every xref entry points at its object, the trailer's
// size, and the page count; with pdfinfo and pdftotext on the machine, that they read it and find want.
func checkPDF(t *testing.T, pdf []byte, pages int, want ...string) {
	t.Helper()
	if !bytes.HasPrefix(pdf, []byte("%PDF-1.7\n")) || !bytes.HasSuffix(bytes.TrimSpace(pdf), []byte("%%EOF")) {
		t.Fatal("not a PDF's start and end")
	}
	m := regexp.MustCompile(`startxref\n(\d+)\n%%EOF\n?$`).FindSubmatch(pdf)
	if m == nil {
		t.Fatal("no startxref")
	}
	at, _ := strconv.Atoi(string(m[1]))
	x := regexp.MustCompile(`^xref\n0 (\d+)\n`).FindSubmatch(pdf[at:])
	if x == nil {
		t.Fatalf("startxref %d doesn't point at the xref table", at)
	}
	n, _ := strconv.Atoi(string(x[1]))
	table := pdf[at+len(x[0]):]
	for id := 1; id < n; id++ {
		e := string(table[id*20 : id*20+20])
		off, err := strconv.Atoi(e[:10])
		if err != nil || !strings.HasSuffix(e, " 00000 n \n") || !bytes.HasPrefix(pdf[off:], fmt.Appendf(nil, "%d 0 obj\n", id)) {
			t.Fatalf("xref entry %d (%q) doesn't point at its object", id, e)
		}
	}
	if !bytes.Contains(pdf, fmt.Appendf(nil, "trailer\n<< /Size %d ", n)) {
		t.Error("the trailer's size isn't the xref's")
	}
	if got := bytes.Count(pdf, []byte("/Type /Page /Parent")); got != pages {
		t.Errorf("%d pages, want %d", got, pages)
	}
	if _, err := exec.LookPath("pdftotext"); err != nil {
		return
	}
	f := filepath.Join(t.TempDir(), "r.pdf")
	os.WriteFile(f, pdf, 0o644)
	out, err := exec.Command("pdfinfo", f).CombinedOutput()
	if err != nil || bytes.Contains(out, []byte("Error")) || !regexp.MustCompile(fmt.Sprintf(`Pages:\s+%d\n`, pages)).Match(out) {
		t.Errorf("pdfinfo: %v\n%s", err, out)
	}
	var stderr bytes.Buffer
	cmd := exec.Command("pdftotext", "-layout", f, "-")
	cmd.Stderr = &stderr
	text, err := cmd.Output()
	if err != nil || stderr.Len() > 0 {
		t.Errorf("pdftotext: %v\n%s", err, stderr.Bytes())
	}
	for _, w := range want {
		if !bytes.Contains(text, []byte(w)) {
			t.Errorf("pdftotext doesn't find %q in:\n%s", w, text)
		}
	}
}

func TestReportPDF(t *testing.T) {
	sn := reportSnapshot(t)
	rd := &reportData{sn: sn}
	for _, c := range []struct {
		paper     string
		landscape bool
	}{{"a4", false}, {"a4", true}, {"letter", false}} {
		pdf, err := render(rd, renderOpts{Format: "pdf", Paper: c.paper, Landscape: c.landscape, Loc: time.UTC})
		if err != nil {
			t.Fatal(err)
		}
		pages := bytes.Count(pdf, []byte("/Type /Page /Parent"))
		if pages < 1 || pages > 4 {
			t.Errorf("%s landscape=%v: %d pages", c.paper, c.landscape, pages)
		}
		checkPDF(t, pdf, pages, "Ops — Übersicht", "Nov 16, 2026 06:00 – 12:00 (UTC)", "host: desk", "TIMESERIES", "CPU", "Memory",
			"7.7 GB", "disk sda is 95% full", "ΚΑΤΆΣΤΑΣΗ ΣΈΡΒΕΡ", "СИСТЕМА", "Notes for desk", "up 4d 2h", "Down", "Up", "Page 1 of")
		if bytes.Contains(pdf, []byte("/Subtype /Type1")) || !bytes.Contains(pdf, []byte("+GoRegular")) || !bytes.Contains(pdf, []byte("+GoBold")) ||
			!bytes.Contains(pdf, []byte("+GoMono")) || !bytes.Contains(pdf, []byte("/ToUnicode")) {
			t.Error("all text should be in the embedded Go fonts, with ToUnicode maps, none in the viewer's own fonts")
		}
		if len(pdf) > 150_000 { // the fonts are cut down to the glyphs used
			t.Errorf("%s: %d bytes", c.paper, len(pdf))
		}
		if c.paper == "a4" && !c.landscape {
			os.WriteFile(filepath.Join(os.TempDir(), "unidash-report-test.pdf"), pdf, 0o644) // to look at by hand
		}
	}
}

func TestReportPNG(t *testing.T) {
	sn := reportSnapshot(t)
	b, err := render(&reportData{sn: sn}, renderOpts{Format: "png", Width: 1200, Loc: time.UTC})
	if err != nil {
		t.Fatal(err)
	}
	img, err := png.Decode(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(os.TempDir(), "unidash-report-test.png"), b, 0o644)
	th := themeOf(map[string]string{}, "")
	if r := img.Bounds(); r.Dx() != 1200 || r.Dy() < 1500 {
		t.Fatalf("size %v", r)
	}
	same := func(c color.Color, want color.NRGBA) bool {
		r, g, b, _ := c.RGBA()
		d := func(x uint32, y uint8) int { return max(int(x>>8)-int(y), int(y)-int(x>>8)) }
		return d(r, want.R) <= 2 && d(g, want.G) <= 2 && d(b, want.B) <= 2
	}
	if !same(img.At(4, 4), th.base) {
		t.Errorf("the page isn't the theme's base: %v", img.At(4, 4))
	}
	// the first card (the time series) starts at the grid's gap under the header: inside it, the card's color
	if !same(img.At(30, 72+12+40), th.card) {
		t.Errorf("no card where the first widget is: %v", img.At(30, 72+12+40))
	}
	count := func(want color.NRGBA) (n int) {
		for y := 0; y < img.Bounds().Dy(); y++ {
			for x := 0; x < img.Bounds().Dx(); x++ {
				if same(img.At(x, y), want) {
					n++
				}
			}
		}
		return n
	}
	// the CPU bar is past bad (95 > 90), the gauge at 70-something past warn; the chart lines are chart colors
	for name, c := range map[string]color.NRGBA{"bad": th.bad, "warn": th.warn, "good": th.good, "series 1": th.series[0], "series 2": th.series[1]} {
		if n := count(c); n < 40 {
			t.Errorf("%d pixels of %s: an element that should be drawn in it isn't", n, name)
		}
	}
}

// TestReportLight draws with the Daylight preset, as for paper: dark text on a light page.
func TestReportLight(t *testing.T) {
	b, err := render(&reportData{sn: reportSnapshot(t)}, renderOpts{Format: "png", Width: 800, Theme: "Daylight", Loc: time.UTC})
	if err != nil {
		t.Fatal(err)
	}
	img, _ := png.Decode(bytes.NewReader(b))
	if r, g, bl, _ := img.At(2, 2).RGBA(); r>>8 != 0xee || g>>8 != 0xf1 || bl>>8 != 0xf7 {
		t.Errorf("the page isn't Daylight's base: %v", img.At(2, 2))
	}
}

func TestReportSubset(t *testing.T) {
	g := goFonts()[0]
	keep := map[uint16]bool{}
	for _, r := range "Κατάσταση Ж" {
		id, _ := g.glyph(r)
		keep[id] = true
	}
	sub, err := subsetTTF(goregular.TTF, keep)
	if err != nil {
		t.Fatal(err)
	}
	if len(sub) >= len(goregular.TTF)/2 {
		t.Errorf("the subset is %d bytes of %d", len(sub), len(goregular.TTF))
	}
	f, err := sfnt.Parse(sub)
	if err != nil {
		t.Fatal(err)
	}
	var buf sfnt.Buffer
	id, _ := g.glyph('Ж')
	if segs, err := f.LoadGlyph(&buf, sfnt.GlyphIndex(id), 1000, nil); err != nil || len(segs) == 0 {
		t.Errorf("a kept glyph lost its outline: %v", err)
	}
	if segs, _ := f.LoadGlyph(&buf, sfnt.GlyphIndex(id+1), 1000, nil); len(segs) != 0 {
		t.Error("a glyph not kept still has its outline")
	}
}

func TestReportSchedule(t *testing.T) {
	rome, _ := time.LoadLocation("Europe/Rome")
	at := func(s string) time.Time { t, _ := time.ParseInLocation("2006-01-02 15:04", s, rome); return t }
	for _, c := range []struct {
		every, day, after, want string
	}{
		{"daily", "", "2026-11-16 07:00", "2026-11-16 08:00"},
		{"daily", "", "2026-11-16 08:00", "2026-11-17 08:00"},
		{"weekly", "mon", "2026-11-16 09:00", "2026-11-23 08:00"},
		{"weekly", "fri", "2026-11-16 09:00", "2026-11-20 08:00"},
		{"monthly", "1", "2026-11-16 09:00", "2026-12-01 08:00"},
		{"monthly", "last", "2026-02-02 09:00", "2026-02-28 08:00"},
		{"daily", "", "2026-03-28 09:00", "2026-03-29 08:00"}, // over the change to summer time
	} {
		rp := &Report{Every: c.every, Day: c.day, At: "08:00", TZ: "Europe/Rome"}
		if got := rp.next(at(c.after)); !got.Equal(at(c.want)) {
			t.Errorf("%s %s after %s: %v, want %s", c.every, c.day, c.after, got.In(rome), c.want)
		}
	}
	if !(&Report{Every: "daily", Paused: true}).next(time.Now()).IsZero() {
		t.Error("a paused report is due")
	}
	if !(&Report{Every: "daily", Owner: deletedPrefix + "alice"}).next(time.Now()).IsZero() {
		t.Error("a report whose owner was deleted is due (and shows a next run)")
	}
	for _, bad := range []Report{{Name: "x"}, {Name: "x", Formats: []string{"doc"}}, {Name: "x", Formats: []string{"pdf"}, Every: "weekly"},
		{Name: "x", Formats: []string{"pdf"}, Every: "monthly", Day: "31"}, {Name: "x", Formats: []string{"pdf"}, TZ: "Mars/Olympus"},
		{Name: "x", Formats: []string{"pdf"}, Send: "desk/notify"}, {Name: "x", Formats: []string{"png"}, Width: 100}} {
		if bad.check() == nil {
			t.Errorf("%+v passed the check", bad)
		}
	}
}

func TestReportTemplates(t *testing.T) {
	msg := map[string]any{"cpu": 12.345, "mem": map[string]any{"used": 1572864.0}, "up": 93784.0, "day": "2026-11-16", "list": []any{"a", "b"}, "on": true}
	for tpl, want := range map[string]string{
		"{cpu|0}%": "12%", "{cpu|2}": "12.35", "{mem.used|kb}": "1.5 GB", "{mem.used|bytes}": "1.5 MB", "{up|duration}": "1d 2h",
		"{day|day}": "Mon", "{list.1|upper}": "B", "{nope}": "—", "{on}": "true", "plain": "plain",
	} {
		if got := fillTpl(tpl, msg); got != want {
			t.Errorf("%s: %q, want %q", tpl, got, want)
		}
	}
	for _, c := range []struct {
		v      float64
		digits int
		unit   string
		want   string
	}{{1234.5, -1, "W", "1,235 W"}, {12.34, -1, "%", "12.3%"}, {3, -1, "°C", "3°C"}, {-0.04, 1, "", "0.0"}, {1e6, 0, "", "1,000,000"}} {
		if got := fmtNum(c.v, c.digits, c.unit); got != c.want {
			t.Errorf("fmtNum(%v, %d, %q) = %q, want %q", c.v, c.digits, c.unit, got, c.want)
		}
	}
}

// TestReportsAPI makes, previews and sends a report through a notify source, as its owner, and checks who may.
func TestReportsAPI(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	out := filepath.Join(dir, "sent")
	mod := writeModule(t, filepath.Join(dir, "modules"), "fakenotify", `{"name":"Notify","runs":["server"],
		"settings":[{"key":"out","label":"Out"}],"actions":[{"name":"send","label":"Send","hidden":true}]}`)
	os.WriteFile(filepath.Join(mod, "run"), []byte("#!/bin/sh\n[ \"$1\" = send ] && { env | grep '^ARG_' | grep -v '^ARG_FILES'; printf 'FILE=%s\\n' $ARG_FILES; } > \"$SETTING_OUT\" && echo 'mail: sent with 1 file'\n"), 0o755)
	s, call := snapshotServer(t)
	m, err := loadModule(mod)
	if err != nil {
		t.Fatal(err)
	}
	s.modules()["fakenotify"] = m
	s.st.update(func(st *State) error {
		st.Instances["notify"] = &Instance{Module: "fakenotify", Settings: map[string]string{"out": out}}
		st.Users["ed"].Actions = []string{"fakenotify/send"}
		st.Users["ed"].Edit = true
		st.Users["ann"].Edit = true
		st.Login.PublicURL = "https://dash.example"
		return nil
	})
	logs := s.hub.ensure("desk/logs", "logs", false)
	s.hub.publish(logs, []byte(`{"n":"line 1"}`))

	body := `{"name":"Daily ops","dashboard":"home","formats":["pdf","png"],"vars":{"host":["desk"]},"time":{"from":"now-1h","to":"now"},
		"every":"daily","at":"08:00","tz":"Europe/Rome","send":"server/notify","message":"Good morning"}`
	if code, out, _ := call("POST", "/api/reports", "bob", body); code != http.StatusForbidden {
		t.Errorf("a viewer made a report: %d %s", code, out)
	}
	if code, out, _ := call("POST", "/api/reports", "ann", body); code != http.StatusBadRequest || !strings.Contains(out, "Send action") {
		t.Errorf("ann may not press Send, yet made a report sending through it: %d %s", code, out)
	}
	code, res, _ := call("POST", "/api/reports", "ed", body)
	var rp Report
	if code != 200 || json.Unmarshal([]byte(res), &rp) != nil || rp.ID != "daily-ops" || rp.Owner != "ed" {
		t.Fatalf("create: %d %s", code, res)
	}
	if code, _, _ := call("PUT", "/api/reports/daily-ops", "ann", body); code != http.StatusNotFound {
		t.Errorf("ann changed ed's report: %d", code)
	}

	code, pdf, h := call("POST", "/api/reports/preview", "ed", `{"dashboard":"home","format":"pdf","vars":{"host":["desk"]}}`)
	if code != 200 || h.Get("Content-Type") != "application/pdf" {
		t.Fatalf("preview: %d %s", code, pdf)
	}
	checkPDF(t, []byte(pdf), 1, "Home")
	// with a link, for the page's frame: kept, and framed by UniDash's own pages only
	code, res, _ = call("POST", "/api/reports/preview", "ed", `{"dashboard":"home","format":"pdf","link":true}`)
	var link struct{ URL string }
	if code != 200 || json.Unmarshal([]byte(res), &link) != nil || !strings.HasPrefix(link.URL, "/api/reports/files/") {
		t.Fatalf("preview link: %d %s", code, res)
	}
	if code, data, h := call("GET", link.URL, "", ""); code != 200 || !strings.HasPrefix(data, "%PDF") || h.Get("Content-Security-Policy") != "frame-ancestors 'self'" {
		t.Errorf("preview file: %d, policy %q", code, h.Get("Content-Security-Policy"))
	}

	code, res, _ = call("POST", "/api/reports/daily-ops/run", "ed", "")
	var run ReportRun
	if code != 200 || json.Unmarshal([]byte(res), &run) != nil || !run.OK || run.Result != "mail: sent with 1 file" || !strings.Contains(run.Link, "/s/") {
		t.Fatalf("report now: %d %s", code, res)
	}
	sent, _ := os.ReadFile(out)
	args := map[string]string{}
	var files []string
	for _, l := range strings.Split(string(sent), "\n") {
		k, v, _ := strings.Cut(l, "=")
		args[k] = v
		if k == "FILE" {
			files = append(files, v)
		}
	}
	if args["ARG_TITLE"] != "Daily ops" || args["ARG_TEXT"] != "Good morning" || args["ARG_LINK"] != run.Link || args["ARG_SEVERITY"] != "info" {
		t.Errorf("sent %q", sent)
	}
	for _, f := range files {
		code, data, h := call("GET", f, "", "") // no login: the key is the permission
		if code != 200 || len(data) < 100 {
			t.Errorf("%s: %d", f, code)
		}
		if strings.HasSuffix(f, ".png") {
			if _, err := png.Decode(strings.NewReader(data)); err != nil || h.Get("Content-Type") != "image/png" {
				t.Errorf("%s isn't a PNG: %v", f, err)
			}
		}
	}
	if len(files) != 2 || !strings.HasPrefix(run.Link, "https://dash.example/s/") {
		t.Errorf("not both files were sent: %q", sent)
	}
	if code, _, _ := call("GET", "/api/snapshots/"+strings.TrimPrefix(run.Link, "https://dash.example/s/"), "", ""); code != 200 {
		t.Errorf("the snapshot link doesn't open: %d", code)
	}
	code, res, _ = call("GET", "/api/reports", "ed", "")
	var list []reportView
	if code != 200 || json.Unmarshal([]byte(res), &list) != nil || len(list) != 1 || list[0].Run == nil || !list[0].Run.OK || list[0].Next == 0 {
		t.Errorf("list: %d %s", code, res)
	}
	if code, res, _ := call("GET", "/api/reports", "ann", ""); code != 200 || res != "[]" {
		t.Errorf("ann sees ed's reports: %s", res)
	}
	if e := s.auditEntries(10, "what LIKE ?", "Sent report Daily ops%"); len(e) == 0 || e[0].User != "ed" || !e[0].OK {
		t.Errorf("not in the audit log: %+v", e)
	}

	// on its schedule: due once its time has come since it was made, and not again until the next; its time is a few
	// minutes ago, so this holds at any hour (a fixed 08:00 isn't due yet before 08:00, nor any more 6 hours after)
	s.st.update(func(st *State) error {
		rp := st.Reports["daily-ops"]
		rp.At = time.Now().In(rp.loc()).Add(-5 * time.Minute).Format("15:04")
		rp.Created = time.Now().Add(-time.Hour).Unix()
		delete(st.ReportRuns, "daily-ops")
		return nil
	})
	due := s.dueReports(time.Now())
	if len(due) != 1 {
		t.Fatalf("due: %d", len(due))
	}
	if run := s.runReport(context.Background(), due[0], "schedule"); !run.OK {
		t.Fatalf("scheduled run: %s", run.Result)
	}
	if due := s.dueReports(time.Now()); len(due) != 0 {
		t.Error("due again right after running")
	}
	// someone else changes the dashboard: as runs have ed's rights, they wait until ed saves the report again
	s.st.update(func(st *State) error {
		st.Reports["daily-ops"].Confirmed = time.Now().Unix() - 10
		st.Dashboards["home"].Saved, st.Dashboards["home"].SavedBy = time.Now().Unix()-5, "ann"
		return nil
	})
	if run := s.runReport(context.Background(), due0(t, s), "schedule"); run.OK || !strings.Contains(run.Result, "ann changed the dashboard") {
		t.Errorf("ran as ed after ann's change: %+v", run)
	}
	if code, res, _ := call("PUT", "/api/reports/daily-ops", "ed", body); code != http.StatusNoContent {
		t.Fatalf("ed saves it again: %d %s", code, res)
	}
	if run := s.runReport(context.Background(), due0(t, s), "schedule"); !run.OK {
		t.Errorf("saved again, it still doesn't run: %+v", run)
	}
	// ed loses the Send action: the next run fails, saying why
	s.st.update(func(st *State) error {
		st.Users["ed"].Actions = nil
		return nil
	})
	if run := s.runReport(context.Background(), due0(t, s), "schedule"); run.OK || !strings.Contains(run.Result, "Send action") {
		t.Errorf("sent without the Send action: %+v", run)
	}
	if code, _, _ := call("DELETE", "/api/reports/daily-ops", "admin", ""); code != http.StatusNoContent {
		t.Errorf("an admin couldn't delete it: %d", code)
	}
}

func due0(t *testing.T, s *Server) *Report {
	t.Helper()
	var rp *Report
	s.st.view(func(st *State) {
		c := *st.Reports["daily-ops"]
		rp = &c
	})
	return rp
}

// TestReportBuiltins draws the built-in SLO, incidents, on-call and assistant widgets from their APIs' answers.
func TestReportBuiltins(t *testing.T) {
	to := time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC).UnixMilli()
	w := func(id, kind, opts string, x, y int) map[string]any {
		return map[string]any{"id": id, "feed": "query", "kind": kind, "title": id, "x": x, "y": y, "w": 6, "h": 3, "options": json.RawMessage(opts)}
	}
	board, _ := json.Marshal(map[string]any{"name": "Ops", "widgets": []any{w("slo", "slo", `{"slo":"api"}`, 0, 0), w("incidents", "incidents", `{}`, 6, 0),
		w("oncall", "oncall", `{}`, 0, 3), w("assistant", "assistant", `{}`, 6, 3)}})
	// the SLO's and incidents' answers come in the snapshot, as recordOps keeps them; who's on call as the report asks
	sn := &snapshot{From: to - 3600_000, To: to, Dashboard: board, APIs: map[string]answer{
		"/api/slos/api": {Data: json.RawMessage(`{"id":"api","name":"API availability","target":99.9,"window":"30d","status":{"sli":99.95,"remaining":0.42,
			"points":[{"t":` + strconv.FormatInt(to-3600_000, 10) + `,"remaining":0.5},{"t":` + strconv.FormatInt(to, 10) + `,"remaining":0.42}]}}`)},
		"/api/incidents?limit=50&status=open": {Data: json.RawMessage(`[{"id":3,"title":"Checkout errors","severity":"critical","status":"investigating","start":` + strconv.FormatInt(to-600_000, 10) + `}]`)},
	}}
	rd := &reportData{sn: sn, builtin: map[string]json.RawMessage{
		"oncall": json.RawMessage(`{"schedules":[{"name":"platform","now":{"user":"ann"},"next":{"user":"bob","from":"2026-11-17T09:00:00Z"}}]}`),
	}}
	pdf, err := render(rd, renderOpts{Format: "pdf", Loc: time.UTC})
	if err != nil {
		t.Fatal(err)
	}
	checkPDF(t, pdf, 1, "API availability", "99.95 %", "objective 99.9 % over 30d", "42.0%", "Checkout errors", "critical", "investigating",
		"platform", "ann", "next: bob from Tue Nov 17 09:00", "isn't in reports")
}

func TestProvisionReports(t *testing.T) {
	s, p, write := provTest(t)
	write("reports/ops.json", `[{"id": "ops", "name": "Ops", "owner": "admin", "dashboard": "mine", "formats": ["pdf"], "every": "weekly", "day": "mon"},
		{"id": "web", "name": "Web", "owner": "admin", "dashboard": "mine", "formats": ["png"], "editable": true}]`)
	write("reports/bad.json", `{"id": "bad", "name": "x", "owner": "nobody", "dashboard": "mine", "formats": ["pdf"]}`)
	p.pass(s, true)
	var ops, web, bad *Report
	s.st.view(func(st *State) { ops, web, bad = st.Reports["ops"], st.Reports["web"], st.Reports["bad"] })
	if ops == nil || ops.Provisioned != "reports/ops.json" || ops.Created == 0 || web == nil || !web.Editable || bad != nil {
		t.Fatalf("provisioned: %+v %+v %+v", ops, web, bad)
	}
	created := ops.Created
	ts := httptest.NewServer(s.handler())
	t.Cleanup(ts.Close)
	if code, body := provCall(t, ts, "admin", 0, "DELETE", "/api/reports/ops", ""); code != 409 {
		t.Errorf("deleted a provisioned report: %d %s", code, body)
	}
	if code, body := provCall(t, ts, "admin", 0, "PUT", "/api/reports/web", `{"name": "Web", "dashboard": "mine", "formats": ["pdf"]}`); code != 204 {
		t.Errorf("an editable one: %d %s", code, body)
	}
	write("reports/ops.json", `[{"id": "ops", "name": "Ops", "owner": "admin", "dashboard": "mine", "formats": ["pdf", "png"], "every": "weekly", "day": "mon"}]`)
	p.pass(s, true)
	if s.st.view(func(st *State) { ops = st.Reports["ops"] }); ops == nil || len(ops.Formats) != 2 || ops.Created != created {
		t.Errorf("changed: %+v (created %d, was %d)", ops, ops.Created, created)
	}
	write("reports/ops.json", `[]`)
	p.pass(s, true)
	if s.st.view(func(st *State) { ops = st.Reports["ops"] }); ops != nil {
		t.Errorf("still there: %+v", ops)
	}
}

// TestReportScripts: Hebrew and Arabic in visual order, Arabic shaped, characters the Go fonts lack from installed
// fonts (when the machine has them), and a note for those no font has.
func TestReportScripts(t *testing.T) {
	for in, want := range map[string]string{
		"שלום":            "םולש",
		"Error: שגיאה 42": "Error: 42 האיגש",
		"abc (שלום)":      "abc (םולש)",
		"שלום world 3":    "world 3 םולש", // the Latin and its number one left-to-right run, at the line's left
		"سلام":            "ﻡﻼﺳ",          // seen, lam-alef, meem: initial, final ligature, isolated
		"مرحبا":           "ﺎﺒﺣﺮﻣ",        // meem reh hah beh alef, joined as they meet
		"plain text":      "plain text",
	} {
		if got := visual(in); got != want {
			t.Errorf("visual(%q) = %q (% x), want %q", in, got, []rune(got), want)
		}
	}
	miss := map[rune]bool{}
	runs := textRuns("A你😀\U0010FFFD", 0, func(r rune) { miss[r] = true })
	if !miss[0x10FFFD] || len(runs) == 0 || runs[0].s[0] != 'A' || runs[0].g.sys {
		t.Errorf("runs %+v, missing %v", runs, miss)
	}
	cjk := sysFonts().font('你') != nil
	if cjk && !slices.ContainsFunc(runs, func(r textRun) bool { return r.g.sys && strings.Contains(r.s, "你") }) {
		t.Errorf("an installed font has 你, yet it isn't used: %+v", runs)
	}
	t.Logf("installed fonts: %d files; 你 from %v, ש from %v, ل from %v, 😀 from %v", len(sysFonts().files), fontName(sysFonts().font('你')),
		fontName(sysFonts().font('ש')), fontName(sysFonts().font(0xFEDF)), fontName(sysFonts().font('😀')))

	to := time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC).UnixMilli()
	board, _ := json.Marshal(map[string]any{"name": "Board", "widgets": []any{map[string]any{"id": "t", "feed": "query", "kind": "text", "title": "你好 שלום مرحبا",
		"x": 0, "y": 0, "w": 12, "h": 3, "options": map[string]any{"viz": "text", "text": "# 東京の天気\n\nשלום עולם · مرحبا بالعالم · 😀 · \U0010FFFD\n\nسلام"}}}})
	rd := &reportData{sn: &snapshot{Name: "Scripts", From: to - 3600_000, To: to, Dashboard: board}}
	pdf, err := render(rd, renderOpts{Format: "pdf", Loc: time.UTC})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"Scripts", "U+10FFFD", "שלום עולם", "مرحبا بالعالم", "سلام"} // copied in logical order, with the letters typed
	if cjk {
		want = append(want, "東京の天気")
		if !bytes.Contains(pdf, []byte("/Subtype /Type3")) {
			t.Error("installed fonts' glyphs should be embedded as Type 3 fonts")
		}
	}
	checkPDF(t, pdf, 1, want...)
	b, err := render(rd, renderOpts{Format: "png", Width: 1000, Loc: time.UTC})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := png.Decode(bytes.NewReader(b)); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(os.TempDir(), "unidash-report-scripts.png"), b, 0o644)
	os.WriteFile(filepath.Join(os.TempDir(), "unidash-report-scripts.pdf"), pdf, 0o644)
}

func fontName(g *goFont) string {
	if g == nil {
		return "none"
	}
	return filepath.Base(g.name)
}

// TestReportDiffFlame: a diff flame graph is red where a frame grew, green where it shrank.
func TestReportDiffFlame(t *testing.T) {
	th := themeOf(map[string]string{}, "")
	c := newPNGCanvas(400, 60, 1, th.card)
	d := &dc{c: c, th: th, loc: time.UTC}
	// root; a grew from 10% to 60% of the total, b shrank from 90% to 40%
	g := &flameGraph{Names: []string{"total", "main.a", "main.b"}, Diff: true, Total: 100, Total2: 100,
		Nodes: [][]int64{{0, 0, 0, 100, 0, 100}, {1, 1, 10, 10, 60, 60}, {2, 1, 90, 90, 40, 40}}}
	d.flameGraph(&elem{kind: "flame", flame: g}, rect{0, 0, 400, 60})
	at := func(x int) color.NRGBA {
		r, g, b, _ := c.img.At(x, 17+8).RGBA()
		return color.NRGBA{uint8(r >> 8), uint8(g >> 8), uint8(b >> 8), 255}
	}
	a, bb := at(20), at(380) // a is (60+10)/2 = 35% wide, from the left; b the rest
	if !(a.R > a.G+40) || !(bb.G > bb.R+40) {
		t.Errorf("grew should be red (%v), shrank green (%v)", a, bb)
	}
}

// TestReportLayoutMaps: map with ranges (the weather's sky), a column's map, and a data source's table of the
// latest value of each series.
func TestReportLayoutMaps(t *testing.T) {
	var layout []map[string]any
	json.Unmarshal([]byte(`[
		{"element": "text", "value": "code", "map": {"0": "Clear", "1-2": "Partly cloudy", "58-67": "Rain", "*": "Thunderstorm"}},
		{"element": "table", "columns": [{"label": "Sky", "value": "daily", "map": {"0": "Clear", "58-67": "Rain", "*": "Storm"}}]},
		{"element": "table", "rows": "*", "unique": "labels", "columns": [{"key": "labels", "label": "Series", "format": "series"}, {"key": "fields.value", "label": "Value"}]}
	]`), &layout)
	msg := func(s string) any { var v any; json.Unmarshal([]byte(s), &v); return v }
	md := &modData{msgs: []any{
		msg(`{"labels": {"name": "up", "job": "a"}, "fields": {"value": 1}}`),
		msg(`{"labels": {"name": "up", "job": "b"}, "fields": {"value": 0}}`),
		msg(`{"labels": {"name": "up", "job": "a"}, "fields": {"value": 2}, "code": 61, "daily": [0, 63, 95]}`),
	}, times: []int64{0, 0, 0}}
	els := moduleElems(layout, md)
	if got := optS(els[0].o, "text"); got != "Rain" {
		t.Errorf("sky: %q", got)
	}
	var sky []string
	for _, r := range els[1].rows {
		sky = append(sky, fmt.Sprint(r[els[1].cols[0].key]))
	}
	if strings.Join(sky, ",") != "Clear,Rain,Storm" {
		t.Errorf("column map: %v", sky)
	}
	rows := els[2].rows
	if len(rows) != 2 || rows[0]["labels"] != `up{job="a"}` || rows[0]["fields.value"] != 2.0 || rows[1]["labels"] != `up{job="b"}` {
		t.Errorf("series: %v", rows)
	}
}

// TestReportThemeFlat: without cards (the style setting, or a theme that makes them transparent), reports draw none.
func TestReportThemeFlat(t *testing.T) {
	if themeOf(map[string]string{}, "").flat {
		t.Error("cards are off by default")
	}
	if !themeOf(map[string]string{"cards": "off"}, "").flat {
		t.Error("Widgets on cards off still draws cards")
	}
	if err := checkDashboard(&Dashboard{Slug: "d", Name: "D", Theme: map[string]string{"cards": "off"}}); err != nil {
		t.Errorf("a dashboard without cards isn't saved: %v", err)
	}
	sheet := ":root { --card: transparent; --card-line: transparent; --blur: 0px; }"
	if !themeOf(map[string]string{"sheet": sheet}, "").flat {
		t.Error("a theme without cards still draws them")
	}
	if themeOf(map[string]string{"sheet": ":root { --card: transparent; }"}, "").flat {
		t.Error("a transparent card with a border is still a card")
	}
}
