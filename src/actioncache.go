package unidash

import (
	"slices"
	"strings"
	"sync"
	"time"
)

// actionCache keeps the answers of data actions that declare "cache" (queries, like a data source's) for that many
// seconds, by feed, action and arguments, so a dashboard open on many screens asks the source once per refresh.
type actionCache struct {
	mu    sync.Mutex
	m     map[string]cachedAnswer
	bytes int
}

type cachedAnswer struct {
	out   string
	until time.Time
}

const actionCacheMax = 64 << 20 // bytes of answers kept, at most

// cacheFor is how long a feed's action answers may be reused: 0 for most.
func (s *Server) cacheFor(feedID, action string) time.Duration {
	m := s.manifest(s.moduleOf(feedID))
	if m == nil {
		return 0
	}
	return m.cacheFor(action)
}

// actionKey is the same for the same feed, action and arguments, whatever their order.
func actionKey(feed, action string, args map[string]string) string {
	kv := []string{feed, action}
	for k, v := range args {
		kv = append(kv, k+"="+v)
	}
	slices.Sort(kv[2:])
	return strings.Join(kv, "\x00") // arguments can't hold NUL
}

func (c *actionCache) get(key string) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	a, ok := c.m[key]
	if !ok || time.Now().After(a.until) {
		return "", false
	}
	return a.out, true
}

func (c *actionCache) put(key, out string, ttl time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	// shortcut: when full it starts over, fresh answers too; an LRU if many dashboards share one server's cache
	if c.m == nil || c.bytes+len(out) > actionCacheMax {
		c.m, c.bytes = map[string]cachedAnswer{}, 0
	}
	if old, ok := c.m[key]; ok {
		c.bytes -= len(old.out)
	}
	c.m[key] = cachedAnswer{out, time.Now().Add(ttl)}
	c.bytes += len(out)
}
