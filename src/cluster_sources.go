package unidash

// A server source's $UNIDASH_STATE folder follows it around the cluster: the instance running it copies the folder's
// files into unidash_source_files when they change and once the source has stopped, and the next instance to run it
// writes them back before starting it. The scheduler keeps its alerts' states there. Each file is in rows of up to
// sourcePart bytes, so neither side holds a big file in memory. Copies run on goroutines of their own, one at a time
// for a source and sourceCopies at a time in all, so a big folder never holds up placing sources (cluster_live.go).
// Outside cluster mode none of this runs.

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// sourceSaveEvery is how often a running source's folder is looked at for changes: placeLoop looks on its rounds, a
// second (liveEvery) apart, and this is a little less, so their timing doesn't skip one.
var sourceSaveEvery = 900 * time.Millisecond

const (
	sourceFolderMax = 64 << 20 // the most of a folder copied, unless ClusterSettings.FolderMax says otherwise
	sourcePart      = 1 << 20  // bytes of a file in one row
	sourceCopies    = 2        // folder copies at once, either way, so a Pi isn't flooded
)

// folderMax is the most bytes of a source's folder that are copied to follow it.
func (c ClusterSettings) folderMax() int64 {
	if c.FolderMax > 0 {
		return c.FolderMax
	}
	return sourceFolderMax
}

type fileSig struct {
	size int64
	mod  time.Time
}

// sourceFolders is what this instance copied of the folders of the sources it runs.
type sourceFolders struct {
	mu      sync.Mutex
	saved   map[string]map[string]fileSig // source → its files as last copied, either way
	tooBig  map[string]bool               // sources whose folder was too big to copy, as logged
	busy    map[string]chan struct{}      // source → full while its folder is being copied, either way
	copying map[string]bool               // sources a saveRunning goroutine is on
	slots   chan struct{}                 // full while sourceCopies copies run

	loads   map[string]chan error    // only place's: folders being written back, and how it went
	leaving map[string]chan struct{} // only place's: sources handed over, closed once their folder is copied
	wake    chan struct{}            // wakes placeLoop once a folder is written back
}

func (f *sourceFolders) init() {
	f.saved, f.tooBig, f.busy, f.copying = map[string]map[string]fileSig{}, map[string]bool{}, map[string]chan struct{}{}, map[string]bool{}
	f.slots, f.loads, f.leaving, f.wake = make(chan struct{}, sourceCopies), map[string]chan error{}, map[string]chan struct{}{}, make(chan struct{}, 1)
}

// lock waits until name's folder isn't being copied and a copy slot is free, unless ctx ends first; it says whether
// it got them. unlock gives them back.
func (f *sourceFolders) lock(ctx context.Context, name string) bool {
	f.mu.Lock()
	b := f.busy[name]
	if b == nil {
		b = make(chan struct{}, 1)
		f.busy[name] = b
	}
	f.mu.Unlock()
	select {
	case b <- struct{}{}:
	case <-ctx.Done():
		return false
	}
	select {
	case f.slots <- struct{}{}:
		return true
	case <-ctx.Done():
		<-b
		return false
	}
}

func (f *sourceFolders) unlock(name string) {
	<-f.slots
	f.mu.Lock()
	b := f.busy[name]
	f.mu.Unlock()
	<-b
}

// leaseCtx ends once this instance may no longer hold lease, following its renewals, or when the server stops.
func (c *cluster) leaseCtx(lease string) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(c.s.ctx)
	go func() {
		for {
			c.mu.Lock()
			left := time.Until(c.held[lease])
			c.mu.Unlock()
			if left <= 0 {
				cancel()
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(left):
			}
		}
	}()
	return ctx, cancel
}

// scanFolder lists the files under dir, by path with / between folders, and adds up their sizes.
func scanFolder(dir string) (map[string]fileSig, int64) {
	files, size := map[string]fileSig{}, int64(0)
	filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return nil
		}
		info, err := d.Info()
		if rel, rerr := filepath.Rel(dir, path); err == nil && rerr == nil {
			files[filepath.ToSlash(rel)] = fileSig{info.Size(), info.ModTime()}
			size += info.Size()
		}
		return nil
	})
	return files, size
}

// loadSource writes the source's folder as last copied over this instance's, before the source starts here. A
// source never copied keeps the folder this instance has, if any.
func (s *Server) loadSource(name string) error {
	ctx, cancel := context.WithTimeout(s.ctx, time.Minute)
	defer cancel()
	f := &s.cluster.live.folders
	if !f.lock(ctx, name) {
		return ctx.Err()
	}
	defer f.unlock(name)
	rows, err := s.pg.QueryContext(ctx, `SELECT path, data FROM unidash_source_files WHERE source = $1 ORDER BY path, part`, name)
	if err != nil {
		return err
	}
	defer rows.Close()
	if !rows.Next() {
		f.mu.Lock()
		delete(f.saved, name) // its first copy has it all
		f.mu.Unlock()
		return rows.Err()
	}
	dir := s.stateDir(name)
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	// A failure leaves the folder part written, and the source not started: the next try starts over.
	var out *os.File // the file the rows go to
	defer func() {
		if out != nil {
			out.Close()
		}
	}()
	for more := true; more; more = rows.Next() {
		var p string
		var data []byte
		if err := rows.Scan(&p, &data); err != nil {
			return err
		}
		if p == "" || !filepath.IsLocal(p) { // "" stands for the folder itself, so an empty one counts as copied
			continue
		}
		if path := filepath.Join(dir, filepath.FromSlash(p)); out == nil || out.Name() != path {
			if out != nil {
				if err := out.Close(); err != nil {
					return err
				}
			}
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				return err
			}
			if out, err = os.Create(path); err != nil {
				return err
			}
		}
		if _, err := out.Write(data); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if out != nil {
		err, out = out.Close(), nil
		if err != nil {
			return err
		}
	}
	files, _ := scanFolder(dir)
	f.mu.Lock()
	f.saved[name] = files
	f.mu.Unlock()
	return nil
}

// loaded writes back the source's folder on a goroutine of its own, started on the first call, and says once it's
// done, and how it went.
func (s *Server) loaded(name string) (bool, error) {
	f := &s.cluster.live.folders
	ch := f.loads[name]
	if ch == nil {
		ch = make(chan error, 1)
		f.loads[name] = ch
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			ch <- s.loadSource(name)
			select {
			case f.wake <- struct{}{}:
			default:
			}
		}()
	}
	select {
	case err := <-ch:
		delete(f.loads, name)
		return true, err
	default:
		return false, nil
	}
}

// saveRunning copies what changed in a running source's folder on a goroutine of its own, unless one is already on
// it, until this instance may no longer hold the source's lease.
func (s *Server) saveRunning(name string) {
	f := &s.cluster.live.folders
	f.mu.Lock()
	on := f.copying[name]
	f.copying[name] = true
	f.mu.Unlock()
	if on {
		return
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		ctx, cancel := s.cluster.leaseCtx("module:" + name)
		s.saveSource(ctx, name)
		cancel()
		f.mu.Lock()
		delete(f.copying, name)
		f.mu.Unlock()
	}()
}

// saveSource copies what changed in the source's folder since its last copy. ctx ends when the lease the source
// runs under may be another instance's.
func (s *Server) saveSource(ctx context.Context, name string) {
	f := &s.cluster.live.folders
	if f.lock(ctx, name) {
		s.copyFolder(ctx, name)
		f.unlock(name)
	}
}

// copyFolder is saveSource for a caller that has the folder locked.
func (s *Server) copyFolder(ctx context.Context, name string) {
	f := &s.cluster.live.folders
	dir := s.stateDir(name)
	now, size := scanFolder(dir)
	var most int64
	exists := false
	s.st.view(func(st *State) { most, exists = st.Cluster.folderMax(), st.Instances[name] != nil })
	if !exists { // removed while this copy waited for the lock: dropSource has gone, or goes, so nothing comes back
		return
	}
	f.mu.Lock()
	said := f.tooBig[name]
	if size > most {
		f.tooBig[name] = true
	} else {
		delete(f.tooBig, name)
	}
	was, copied := f.saved[name]
	f.mu.Unlock()
	if size > most {
		if !said {
			log.Printf("source %s: its folder holds %d bytes, over the %d copied to the database (Settings → Cluster): an instance it moves to starts with what it has there", name, size, most)
		}
		return
	}
	var put, gone []string
	for p, sig := range now {
		if !copied || was[p] != sig {
			put = append(put, p)
		}
	}
	for p := range was {
		if _, ok := now[p]; !ok {
			gone = append(gone, p)
		}
	}
	if copied && len(put)+len(gone) == 0 {
		return
	}
	err := func() error {
		tx, err := s.pg.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if !copied { // the first copy from here replaces whatever was there
			if _, err := tx.ExecContext(ctx, `DELETE FROM unidash_source_files WHERE source = $1`, name); err != nil {
				return err
			}
			put = append(put, "")
		}
		for _, p := range put {
			if _, err := tx.ExecContext(ctx, `DELETE FROM unidash_source_files WHERE source = $1 AND path = $2`, name, p); err != nil {
				return err
			}
			if err := saveFile(ctx, tx, name, p, dir); errors.Is(err, fs.ErrNotExist) {
				continue // gone meanwhile: the next look drops it
			} else if err != nil {
				return err
			}
		}
		for _, p := range gone {
			if _, err := tx.ExecContext(ctx, `DELETE FROM unidash_source_files WHERE source = $1 AND path = $2`, name, p); err != nil {
				return err
			}
		}
		return tx.Commit()
	}()
	if err != nil {
		log.Printf("source %s: copying its folder to the database: %v", name, err)
		return
	}
	f.mu.Lock()
	f.saved[name] = now
	f.mu.Unlock()
}

// saveFile copies the file p of a source's folder dir into rows of up to sourcePart bytes; p "" is the folder itself,
// a row with no data.
func saveFile(ctx context.Context, tx *sql.Tx, name, p, dir string) error {
	ins := func(part int, data []byte) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO unidash_source_files (source, path, part, data) VALUES ($1, $2, $3, $4)`, name, p, part, data)
		return err
	}
	if p == "" {
		return ins(0, []byte{})
	}
	in, err := os.Open(filepath.Join(dir, filepath.FromSlash(p)))
	if err != nil {
		return err
	}
	defer in.Close()
	buf := make([]byte, sourcePart)
	for part := 0; ; part++ {
		n, err := io.ReadFull(in, buf)
		if err == io.EOF && part > 0 {
			return nil
		} else if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
			return err
		}
		if err := ins(part, buf[:n]); err != nil {
			return err
		}
		if n < len(buf) {
			return nil
		}
	}
}

// saveStopped copies the source's folder once it has stopped here (done), unless ctx ends first, when the lease it ran
// under may go to another instance. A later run here starts from the database again.
func (s *Server) saveStopped(ctx context.Context, name string, done <-chan struct{}) {
	f := &s.cluster.live.folders
	defer func() {
		f.mu.Lock()
		delete(f.saved, name)
		f.mu.Unlock()
	}()
	if done == nil { // it wasn't running
		closed := make(chan struct{})
		close(closed)
		done = closed
	}
	select {
	case <-done:
		if !f.lock(ctx, name) {
			log.Printf("source %s: its folder wasn't copied before its lease could go to another instance", name)
			return
		}
		s.copyFolder(ctx, name)
		f.unlock(name)
	case <-ctx.Done():
		log.Printf("source %s: it didn't stop before its lease could go to another instance, so its folder wasn't copied", name)
	}
}

// dropSource forgets the folder of a source that was removed, after a copy of it under way.
func (s *Server) dropSource(name string) {
	ctx, cancel := context.WithTimeout(s.ctx, 5*time.Second)
	defer cancel()
	f := &s.cluster.live.folders
	if !f.lock(ctx, name) {
		log.Printf("source %s: forgetting its folder in the database: %v", name, ctx.Err())
		return
	}
	defer f.unlock(name)
	if _, err := s.pg.ExecContext(ctx, `DELETE FROM unidash_source_files WHERE source = $1`, name); err != nil {
		log.Printf("source %s: forgetting its folder in the database: %v", name, err)
	}
	f.mu.Lock()
	delete(f.saved, name)
	f.mu.Unlock()
}

func (s *Server) runnerDone(name string) <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r := s.runners[name]; r != nil {
		return r.done
	}
	return nil
}
