package main

// A server source's $UNIDASH_STATE folder follows it around the cluster: the instance running it copies the folder's
// files into unidash_source_files when they change and once the source has stopped, and the next instance to run it
// writes them back before starting it. The scheduler keeps its alerts' states there. Outside cluster mode none of
// this runs.

import (
	"context"
	"errors"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"
)

var sourceSaveEvery = 5 * time.Second // how often a running source's folder is looked at for changes

// shortcut: a folder over 8 MB isn't copied, and stays on the instance that ran the source, as before clusters;
// send files in parts if sources need bigger folders to follow them.
const sourceFolderMax = 8 << 20

type fileSig struct {
	size int64
	mod  time.Time
}

// sourceFolders is what this instance copied of the folders of the sources it runs.
type sourceFolders struct {
	mu     sync.Mutex                    // held while copying, so copies of a folder don't overlap
	saved  map[string]map[string]fileSig // source → its files as last copied, either way
	tooBig map[string]bool               // sources whose folder was too big to copy, as logged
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
	ctx, cancel := context.WithTimeout(s.ctx, 10*time.Second)
	defer cancel()
	rows, err := s.pg.QueryContext(ctx, `SELECT path, data FROM unidash_source_files WHERE source = $1`, name)
	if err != nil {
		return err
	}
	files := map[string][]byte{}
	for rows.Next() {
		var p string
		var data []byte
		if err := rows.Scan(&p, &data); err != nil {
			rows.Close()
			return err
		}
		files[p] = data
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	f := &s.cluster.live.folders
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(files) == 0 {
		delete(f.saved, name) // its first copy has it all
		return nil
	}
	dir := s.stateDir(name)
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	for p, data := range files {
		if p != "" && filepath.IsLocal(p) { // "" stands for the folder itself, so an empty one counts as copied
			if err := writeAtomic(filepath.Join(dir, filepath.FromSlash(p)), data); err != nil {
				return err
			}
		}
	}
	f.saved[name], _ = scanFolder(dir)
	return nil
}

// saveSource copies what changed in the source's folder since its last copy. ctx ends when the lease the source
// runs under may be another instance's.
func (s *Server) saveSource(ctx context.Context, name string) {
	f := &s.cluster.live.folders
	f.mu.Lock()
	defer f.mu.Unlock()
	dir := s.stateDir(name)
	now, size := scanFolder(dir)
	if size > sourceFolderMax {
		if !f.tooBig[name] {
			log.Printf("source %s: its folder holds %d bytes, over the %d copied to the database: an instance it moves to starts with what it has there", name, size, sourceFolderMax)
			f.tooBig[name] = true
		}
		return
	}
	delete(f.tooBig, name)
	was, copied := f.saved[name]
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
			data := []byte{}
			if p != "" {
				b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(p)))
				if errors.Is(err, fs.ErrNotExist) {
					continue // gone meanwhile: the next look drops it
				} else if err != nil {
					return err
				}
				data = b
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO unidash_source_files (source, path, data) VALUES ($1, $2, $3)
				ON CONFLICT (source, path) DO UPDATE SET data = excluded.data`, name, p, data); err != nil {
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
	f.saved[name] = now
}

// saveStopped copies the source's folder once it has stopped here (done), if that's before until, when the lease it
// ran under may go to another instance. A later run here starts from the database again.
func (s *Server) saveStopped(name string, done <-chan struct{}, until time.Time) {
	ctx, cancel := context.WithDeadline(context.Background(), until)
	defer cancel()
	if done == nil { // it wasn't running
		closed := make(chan struct{})
		close(closed)
		done = closed
	}
	select {
	case <-done:
		s.saveSource(ctx, name)
	case <-ctx.Done():
		log.Printf("source %s: it didn't stop before its lease could go to another instance, so its folder wasn't copied", name)
	}
	f := &s.cluster.live.folders
	f.mu.Lock()
	delete(f.saved, name)
	f.mu.Unlock()
}

// dropSource forgets the folder of a source that was removed.
func (s *Server) dropSource(name string) {
	ctx, cancel := context.WithTimeout(s.ctx, 5*time.Second)
	defer cancel()
	if _, err := s.pg.ExecContext(ctx, `DELETE FROM unidash_source_files WHERE source = $1`, name); err != nil {
		log.Printf("source %s: forgetting its folder in the database: %v", name, err)
	}
	f := &s.cluster.live.folders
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
