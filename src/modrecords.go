package unidash

// How a module's engine built into unidash (the scheduler, probe, load, sql) reads its own records and settings
// through the API, as a run script would with "unidash api": its feed is self/<module>, with its own key.

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// ownAPI is a module's way to the API: UNIDASH_URL and UNIDASH_TOKEN, and its module's name.
type ownAPI struct {
	base, token, module string
	client              *http.Client
}

func (a ownAPI) do(ctx context.Context, method, path string, body io.Reader) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, a.base+path, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+a.token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	c := a.client
	if c == nil {
		c = &http.Client{Timeout: time.Minute}
	}
	return c.Do(req)
}

// records reads every row of one of its tables; has is false when the module has no such table (an older module.json).
func (a ownAPI) records(ctx context.Context, table string) (rows []map[string]any, has bool, err error) {
	for after := ""; ; {
		q := "/api/feeds/self/" + a.module + "/records/" + table + "?limit=5000"
		if after != "" {
			q += "&after=" + url.QueryEscape(after)
		}
		resp, err := a.do(ctx, "GET", q, nil)
		if err != nil {
			return nil, true, err
		}
		var page struct {
			Rows []map[string]any `json:"rows"`
			Next *string          `json:"next"`
		}
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 256<<20))
		resp.Body.Close()
		switch {
		case resp.StatusCode == http.StatusNotFound:
			return nil, false, nil
		case resp.StatusCode != http.StatusOK:
			return nil, true, fmt.Errorf("reading its %s: %s: %s", table, resp.Status, clip(strings.TrimSpace(string(b)), 300))
		case json.Unmarshal(b, &page) != nil:
			return nil, true, fmt.Errorf("reading its %s: not JSON", table)
		}
		rows = append(rows, page.Rows...)
		if page.Next == nil || *page.Next == after {
			return rows, true, nil
		}
		after = *page.Next
	}
}

// keptRowsMax is the most of a table, as JSON, an agent keeps on its disk; a bigger one isn't kept.
const keptRowsMax = 16 << 20

// recordsKept is records for an engine that runs on agents and must carry on while the server can't be reached: on an
// agent it keeps the rows it read in the module's private $UNIDASH_STATE, and when it can't read them it gives those
// it kept last with the error (nil rows: none kept), for the caller to run on. Elsewhere it's records.
func (a ownAPI) recordsKept(ctx context.Context, table string) ([]map[string]any, bool, error) {
	rows, has, err := a.records(ctx, table)
	dir := os.Getenv("UNIDASH_STATE")
	if dir == "" || os.Getenv("UNIDASH_ROLE") != "agent" || !has {
		return rows, has, err // a server source's API is the server itself: nothing to run without it
	}
	file := filepath.Join(dir, "records."+table+".json")
	if err != nil {
		var kept []map[string]any
		if b, rerr := os.ReadFile(file); rerr == nil && json.Unmarshal(b, &kept) == nil {
			rows = kept
		}
		return rows, has, err
	}
	b, _ := json.Marshal(rows)
	if len(b) > keptRowsMax {
		os.Remove(file) // what it kept is older than what it runs now
		log.Printf("%s: its %s are over %d MB, too many to keep for when the server can't be reached", a.module, table, keptRowsMax>>20)
	} else if werr := writeAtomic(file, b); werr != nil { // 0600: rows may name secrets
		log.Printf("%s: keeping its %s for when the server can't be reached: %v", a.module, table, werr)
	}
	return rows, has, nil
}

// batch writes rows into one of its tables and deletes keys from it, all or none (the records API's POST).
func (a ownAPI) batch(ctx context.Context, table string, upsert []map[string]any, del []string) error {
	body, _ := json.Marshal(map[string]any{"upsert": upsert, "delete": del})
	resp, err := a.do(ctx, "POST", "/api/feeds/self/"+a.module+"/records/"+table, strings.NewReader(string(body)))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("writing its %s: %s: %s", table, resp.Status, strings.TrimSpace(string(b)))
	}
	return nil
}

// dropSetting takes away one of its moved settings (settings.go), once what it held is in its records.
func (a ownAPI) dropSetting(ctx context.Context, key string) error {
	resp, err := a.do(ctx, "DELETE", "/api/feeds/self/"+a.module+"/settings/"+key, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("taking away its %s setting: %s: %s", key, resp.Status, strings.TrimSpace(string(b)))
	}
	return nil
}

// follow calls changed(table) whenever one of these tables changes, and changed("") each time it connects (a change
// may have come while it wasn't), until ctx ends; it connects again as the stream drops, waiting longer each time.
func (a ownAPI) follow(ctx context.Context, tables []string, changed func(table string)) {
	delay := time.Second
	for ctx.Err() == nil {
		start := time.Now()
		err := a.stream(ctx, tables, changed)
		if ctx.Err() != nil {
			return
		}
		if time.Since(start) > time.Minute {
			delay = time.Second
		}
		log.Printf("%s: following its records: %v (again in %s)", a.module, err, delay)
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
		delay = min(2*delay, 30*time.Second)
	}
}

func (a ownAPI) stream(ctx context.Context, tables []string, changed func(string)) error {
	req, _ := http.NewRequestWithContext(ctx, "GET", a.base+"/api/stream?feeds=self/"+a.module, nil)
	req.Header.Set("Authorization", "Bearer "+a.token)
	resp, err := (&http.Client{}).Do(req) // no timeout: the stream stays open
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("%s: %s", resp.Status, strings.TrimSpace(string(b)))
	}
	changed("")
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64<<10), 80<<20)
	for sc.Scan() {
		var ev struct {
			Records string `json:"records"`
		}
		if json.Unmarshal(sc.Bytes(), &ev) == nil && slices.Contains(tables, ev.Records) {
			changed(ev.Records)
		}
	}
	if err := sc.Err(); err != nil {
		return err
	}
	return io.ErrUnexpectedEOF
}
