//go:build linux

// Package test runs UniDash as people do: the built unidash binary as real processes, beside real programs and
// containers, driven over its HTTP API and command line. Nothing here reaches into the code in src; each test runs
// only with its UNIDASH_TEST_* variable set (see each file), and the binary is built on the first one's start.
package test

import (
	"cmp"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib" // pgURL's
	_ "modernc.org/sqlite"             // streamCopies'
)

var (
	tmpRoot   string // removed after the tests
	buildOnce sync.Once
	builtBin  string
	buildErr  error
)

func TestMain(m *testing.M) {
	var err error
	if tmpRoot, err = os.MkdirTemp("", "unidash-test-"); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	code := m.Run()
	os.RemoveAll(tmpRoot)
	os.Exit(code)
}

// unidashBin is the unidash binary built from this repository, once for the whole run.
func unidashBin(t *testing.T) string {
	t.Helper()
	buildOnce.Do(func() {
		builtBin = filepath.Join(tmpRoot, "unidash")
		buildErr = buildUnidash(builtBin, "")
	})
	if buildErr != nil {
		t.Fatal(buildErr)
	}
	return builtBin
}

// buildUnidash builds the repository's command into out, as version ver ("" leaves the default), with go build's
// flags more.
func buildUnidash(out, ver string, more ...string) error {
	args := append([]string{"build"}, more...)
	if ver != "" {
		args = append(args, "-ldflags", "-X unidash/src.version="+ver)
	}
	cmd := exec.Command("go", append(args, "-o", out, ".")...)
	cmd.Dir = ".." // the repository's root, where the command's main is
	if b, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("build %s: %v\n%s", out, err, b)
	}
	return nil
}

// modulesDir is UniDash-Modules' modules folder: UNIDASH_TEST_MODULES, or the repository beside this one.
func modulesDir() string {
	dir, _ := filepath.Abs(cmp.Or(os.Getenv("UNIDASH_TEST_MODULES"), "../../UniDash-Modules/modules"))
	return dir
}

// pinnedTLS trusts only a server whose key matches pin (sha256/ and the base64 of its key's SHA-256), as UniDash's
// agents do with UNIDASH_PIN.
func pinnedTLS(pin string) *tls.Config {
	return &tls.Config{
		InsecureSkipVerify: true, // the certificate is self-signed: the pin check replaces the usual one
		MinVersion:         tls.VersionTLS12,
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) > 0 {
				sum := sha256.Sum256(cs.PeerCertificates[0].RawSubjectPublicKeyInfo)
				if "sha256/"+base64.StdEncoding.EncodeToString(sum[:]) == pin {
					return nil
				}
			}
			return errors.New("the server's key doesn't match the pin")
		},
	}
}

// pgURL makes a schema of its own on the test database (UNIDASH_TEST_PG) and returns a URL that uses it. The
// schema is dropped after the test.
func pgURL(t *testing.T) string {
	t.Helper()
	base := os.Getenv("UNIDASH_TEST_PG")
	if base == "" {
		t.Skip("set UNIDASH_TEST_PG to a PostgreSQL URL to run this test")
	}
	db, err := sql.Open("pgx", base)
	if err != nil {
		t.Fatal(err)
	}
	schema := "test_" + strings.ToLower(rand.Text()[:12])
	if _, err := db.Exec("CREATE SCHEMA " + schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := db.Exec("DROP SCHEMA " + schema + " CASCADE"); err != nil {
			t.Error(err)
		}
		db.Close()
	})
	u, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	return u.String()
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func mustJSON(v any) []byte { b, _ := json.Marshal(v); return b }

// ---- UniDash's API, as far as these tests read and write it

// queryResult is /api/query's and /api/spans/query's answer.
type queryResult struct {
	Kind  string `json:"kind"`
	Lines []struct {
		TS     int64             `json:"ts"`
		Line   string            `json:"line"`
		Labels map[string]string `json:"labels"`
	} `json:"lines"`
	Series []struct {
		Labels map[string]string `json:"labels"`
		Points []struct {
			T int64   `json:"t"`
			V float64 `json:"v"`
		} `json:"points"`
		Exemplars []json.RawMessage `json:"exemplars"`
	} `json:"series"`
}

type leaseRow struct {
	Name   string `json:"name"`
	Holder string `json:"holder"`
	Until  int64  `json:"until"` // unix seconds
}

type ClusterSettings struct {
	Replicas int    `json:"replicas"`
	Storage  string `json:"storage"`
}

type Instance struct {
	Module   string            `json:"module"`
	Settings map[string]string `json:"settings"`
}

type Dashboard struct {
	Slug    string            `json:"slug"`
	Name    string            `json:"name"`
	Theme   map[string]string `json:"theme"`
	CSS     string            `json:"css"`
	Widgets []*Widget         `json:"widgets"`
}

type Widget struct {
	ID      string          `json:"id"`
	Feed    string          `json:"feed"`
	Title   string          `json:"title"`
	X       int             `json:"x"`
	Y       int             `json:"y"`
	W       int             `json:"w"`
	H       int             `json:"h"`
	Kind    string          `json:"kind,omitempty"`
	Options json.RawMessage `json:"options,omitempty"`
}

type TimeRange struct {
	From string `json:"from"`
	To   string `json:"to"`
}

type svcStat struct {
	Spans  int `json:"spans"`
	Errors int `json:"errors"`
}

// traceSpan is a span as /api/spans/trace gives it, but its start and name (spanOfTrace's).
type traceSpan struct {
	TraceID   string         `json:"trace_id"`
	SpanID    string         `json:"span_id"`
	ParentID  string         `json:"parent_id"`
	Dur       int64          `json:"dur"`
	Kind      string         `json:"kind"`
	Status    string         `json:"status"`
	StatusMsg string         `json:"status_message"`
	Scope     string         `json:"scope_name"`
	Attrs     map[string]any `json:"span"`
	Resource  map[string]any `json:"resource"`
	Events    []struct {
		T     int64          `json:"t"`
		Name  string         `json:"name"`
		Attrs map[string]any `json:"attrs"`
	} `json:"events"`
	Links []struct {
		TraceID string `json:"trace_id"`
		SpanID  string `json:"span_id"`
	} `json:"links"`
}

type serviceGraph struct {
	Nodes []struct {
		ID      string  `json:"id"`
		Virtual bool    `json:"virtual"`
		Rate    float64 `json:"rate"`
		P95     float64 `json:"p95"`
	} `json:"nodes"`
	Edges []struct {
		Source string `json:"source"`
		Target string `json:"target"`
	} `json:"edges"`
}

// A cluster's times (docs/cluster.md): a lease lasts 15 seconds, and an instance up 30 seconds gets back the server
// sources it's the first choice for.
const (
	leaseFor  = 15 * time.Second
	settleFor = 30 * time.Second
)
