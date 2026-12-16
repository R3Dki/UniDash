package unidash

// Leases (cluster mode): work that must run on one instance at a time, like recording rules, runs on the
// holder of its lease, a row of unidash_leases in PostgreSQL. A lease lasts leaseFor and is renewed every
// leaseEvery. The holder counts it as lost once it can't be sure of it, which is before the database lets
// another instance take it, so two instances never both do the work.

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"maps"
	"slices"
	"strings"
	"time"
)

var (
	leaseFor   = 15 * time.Second
	leaseEvery = 5 * time.Second
	// The floating address's lease (vip.go) is shorter, so it moves within seconds of its holder dying.
	vipLeaseFor   = 6 * time.Second
	vipLeaseEvery = 2 * time.Second
)

// leaseTimes is how long a lease lasts and how often it's renewed.
func leaseTimes(name string) (lasts, every time.Duration) {
	if strings.HasPrefix(name, "vip:") {
		return vipLeaseFor, vipLeaseEvery
	}
	return leaseFor, leaseEvery
}

// holds says whether this instance should do a lease's work. Outside cluster mode it always should.
func (s *Server) holds(name string) bool {
	c := s.cluster
	if c == nil {
		return true
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return time.Now().Before(c.held[name])
}

func (c *cluster) want(name string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, wasLate := c.late[name]
	delete(c.late, name)
	if wasLate || !slices.Contains(c.wanted, name) {
		delete(c.due, name) // a late one waited longer
		c.add(name)
	}
}

// wantLate is want for an instance that isn't the first choice: it tries only after the first choice had a
// whole lease to take it, and only once the lease has been out for a renewal.
func (c *cluster) wantLate(name string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.late[name]; !ok {
		c.late[name] = time.Now()
	}
	if !slices.Contains(c.wanted, name) {
		c.add(name)
	}
}

// add wants a lease, and wakes the lease loop to try for it now. The caller holds c.mu.
func (c *cluster) add(name string) {
	if c.s.drain.on.Load() && !strings.HasPrefix(name, "module:") { // drain.go: it gave these up for good
		return
	}
	if !slices.Contains(c.wanted, name) {
		c.wanted = append(c.wanted, name)
	}
	select {
	case c.poke <- struct{}{}:
	default:
	}
}

// forget stops wanting a lease, and says whether this instance had it. The caller holds c.mu.
func (c *cluster) forget(name string) bool {
	c.wanted = slices.DeleteFunc(c.wanted, func(n string) bool { return n == name })
	delete(c.late, name)
	delete(c.due, name)
	_, had := c.held[name]
	delete(c.held, name)
	return had
}

// drop stops wanting a lease, and gives it up if this instance holds it.
func (c *cluster) drop(name string) {
	c.mu.Lock()
	had := c.forget(name)
	c.mu.Unlock()
	if had && c.s.pg != nil {
		ctx, cancel := context.WithTimeout(c.s.ctx, 2*time.Second)
		defer cancel()
		c.s.pg.ExecContext(ctx, `DELETE FROM unidash_leases WHERE name = $1 AND holder = $2`, name, c.name)
	}
}

// handOver gives up a server source's lease to its first choice (cluster_live.go's place), which the database lets
// take it in sourceStop, as after a clean stop: by then the source has stopped here. Meanwhile nobody holds it, so
// this instance takes it again only as a late one.
func (c *cluster) handOver(name string) {
	c.mu.Lock()
	c.forget(name)
	c.mu.Unlock()
	ctx, cancel := context.WithTimeout(c.s.ctx, 2*time.Second)
	defer cancel()
	c.s.pg.ExecContext(ctx, `UPDATE unidash_leases SET holder = '', until = LEAST(until, now() + make_interval(secs => $3))
		WHERE name = $1 AND holder = $2`, name, c.name, sourceStop().Seconds())
}

func (c *cluster) leaseLoop() {
	made := false
	for {
		next := time.Now().Add(leaseEvery)
		if !made {
			// The lock, because instances starting together trip over each other's CREATE TABLE IF NOT EXISTS.
			_, err := c.s.pg.ExecContext(c.s.ctx, `DO $$ BEGIN
				PERFORM pg_advisory_xact_lock(hashtext('unidash_leases'));
				CREATE TABLE IF NOT EXISTS unidash_leases (name text PRIMARY KEY, holder text NOT NULL, until timestamptz NOT NULL);
				CREATE TABLE IF NOT EXISTS unidash_source_files (source text NOT NULL, path text NOT NULL, part integer NOT NULL,
					data bytea NOT NULL, PRIMARY KEY (source, path, part)); -- server sources' folders (cluster_sources.go), there before any module lease
				IF NOT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema = current_schema()
					AND table_name = 'unidash_source_files' AND column_name = 'part') THEN -- made before files went in parts
					ALTER TABLE unidash_source_files ADD COLUMN part integer NOT NULL DEFAULT 0, DROP CONSTRAINT unidash_source_files_pkey,
						ADD PRIMARY KEY (source, path, part);
				END IF;
			END $$`)
			if made = err == nil; !made && c.s.ctx.Err() == nil {
				log.Printf("cluster: leases: %v", err)
			}
		}
		if made {
			next = c.renew()
		}
		wait := time.NewTimer(time.Until(next))
		select {
		case <-c.s.ctx.Done():
			wait.Stop()
			c.release()
			return
		case <-wait.C:
		case <-c.poke:
			wait.Stop()
		}
	}
}

// renew takes or renews each wanted lease that's due, and returns when the next one is.
func (c *cluster) renew() time.Time {
	c.mu.Lock()
	names := slices.Clone(c.wanted)
	late := maps.Clone(c.late)
	due := maps.Clone(c.due)
	c.mu.Unlock()
	next := time.Now().Add(leaseEvery)
	for _, name := range names {
		start := time.Now()
		since, isLate := late[name]
		when := due[name]
		lasts, _ := leaseTimes(name)
		switch {
		case start.Before(when):
		case isLate && !c.s.holds(name) && start.Sub(since) < lasts:
			when = since.Add(lasts) // the first choice goes first
		default:
			when = c.try(name, start, isLate)
		}
		if when.Before(next) {
			next = when
		}
	}
	return next
}

// try takes or renews a lease, and returns when to try again: a lease held here in leaseEvery, one held elsewhere
// the moment it runs out, or in leaseEvery if it's given up sooner. The database's clock decides when a lease ran
// out; this instance counts its own from before it asked, so it stops first.
func (c *cluster) try(name string, start time.Time, isLate bool) time.Time {
	lasts, every := leaseTimes(name)
	out := 0.0 // how long the lease must have run out before this instance takes it
	if isLate {
		out = every.Seconds()
	}
	ctx, cancel := context.WithDeadline(c.s.ctx, start.Add(lasts))
	var holder string
	var left float64 // seconds until the lease runs out, by the database's clock
	err := c.s.pg.QueryRowContext(ctx, `WITH took AS (
			INSERT INTO unidash_leases (name, holder, until) VALUES ($1, $2, now() + make_interval(secs => $3))
			ON CONFLICT (name) DO UPDATE SET holder = excluded.holder, until = excluded.until
			WHERE unidash_leases.holder = excluded.holder OR unidash_leases.until < now() - make_interval(secs => $4)
			RETURNING holder, until)
		SELECT holder, extract(epoch FROM until - now())::float8 FROM took
		UNION ALL
		SELECT holder, extract(epoch FROM until - now())::float8 FROM unidash_leases WHERE name = $1 AND NOT EXISTS (SELECT 1 FROM took)`,
		name, c.name, lasts.Seconds(), out).Scan(&holder, &left)
	cancel()
	when := start.Add(every)
	c.mu.Lock()
	defer c.mu.Unlock()
	had := start.Before(c.held[name])
	c.dbDown = err != nil && !errors.Is(err, sql.ErrNoRows) && c.s.ctx.Err() == nil
	switch {
	case !slices.Contains(c.wanted, name): // dropped or handed over meanwhile
		return when
	case err == nil && holder == c.name:
		c.held[name] = start.Add(lasts)
		if !had {
			log.Printf("cluster: this instance now holds the %s lease", name)
		}
	case err == nil || errors.Is(err, sql.ErrNoRows): // another instance holds it, or took it just now
		delete(c.held, name)
		// A little after it runs out, as the database counts it out only once its time has passed.
		if at := time.Now().Add(time.Duration((left+out)*float64(time.Second)) + 10*time.Millisecond); err == nil && at.Before(when) {
			when = at
		}
	case c.s.ctx.Err() == nil:
		log.Printf("cluster: renewing the %s lease: %v", name, err) // it runs out at its time
	}
	c.due[name] = when
	return when
}

// release gives up this instance's leases when it stops, so others take them at once.
func (c *cluster) release() {
	c.mu.Lock()
	clear(c.held)
	c.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	c.s.pg.ExecContext(ctx, `DELETE FROM unidash_leases WHERE holder = $1 AND name NOT LIKE 'module:%'`, c.name)
	// Server sources may take a while to stop (cluster_live.go's place): their leases are free once they surely have.
	c.s.pg.ExecContext(ctx, `UPDATE unidash_leases SET until = now() + make_interval(secs => $2) WHERE holder = $1`, c.name, sourceStop().Seconds())
}

type leaseRow struct {
	Name   string `json:"name"`
	Holder string `json:"holder"`
	Until  int64  `json:"until"` // unix seconds
}

// leases lists every lease and its holder, for Settings → Cluster.
func (c *cluster) leases(ctx context.Context) ([]leaseRow, error) {
	out := []leaseRow{}
	if c.s.pg == nil {
		return out, nil
	}
	rows, err := c.s.pg.QueryContext(ctx, `SELECT name, holder, until FROM unidash_leases ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var l leaseRow
		var until time.Time
		if err := rows.Scan(&l.Name, &l.Holder, &until); err != nil {
			return nil, err
		}
		l.Until = until.Unix()
		out = append(out, l)
	}
	return out, rows.Err()
}
