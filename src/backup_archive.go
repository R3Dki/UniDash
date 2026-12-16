package unidash

// A backup as one file, to download, upload, and copy off-site (backup_offsite.go): a tar.gz of the backup's folder,
// unidash-backup.json first, then logdb.sqlite, logs.sqlite and settings/…. With encryption on (off by default) the
// whole tar.gz is encrypted with the passphrase: a key derivation (Argon2id by default, or scrypt or PBKDF2-SHA256) makes
// a key from it and a random salt, and a cipher (AES-256-GCM by default, or XChaCha20-Poly1305) seals it in 64 KiB
// chunks, each numbered and the last one marked, so a chunk can't be changed, moved, dropped or cut off without the
// file failing to open. The header names the algorithms and their parameters, so a file opens whatever the setting
// is now, and another algorithm only needs a new id:
//
//	"unidash-encrypted-backup-v2\n" | kdf id (1) | cipher id (1) | params length (uint16) | params | salt (16) | key check (16) | chunks…
//
// Files from before (v1) are PBKDF2-SHA256 and AES-256-GCM, and still open:
//
//	"unidash-encrypted-backup-v1\n" | salt (16) | iterations (uint32) | key check (16) | chunks…
//
// Backups in the backups folder stay as they are, unencrypted. An upload or off-site copy is read into a new backup
// folder, checked file by file, and only listed once all of it was read and checked: a wrong passphrase, a damaged
// file or a file that isn't a backup leaves nothing behind, and nothing is restored until the admin restores it.

import (
	"archive/tar"
	"bufio"
	"cmp"
	"compress/gzip"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"syscall"
	"time"

	"golang.org/x/crypto/argon2"
	"golang.org/x/crypto/chacha20poly1305"
	"golang.org/x/crypto/scrypt"
)

// BackupEncryption encrypts downloaded and off-site backups with a passphrase. Off by default.
type BackupEncryption struct {
	Enabled    bool   `json:"enabled"`
	Passphrase string `json:"passphrase,omitempty"` // never sent to browsers
	KDF        string `json:"kdf,omitempty"`        // for new files: "argon2id" (also ""), "scrypt" or "pbkdf2-sha256"
	Cipher     string `json:"cipher,omitempty"`     // for new files: "aes-256-gcm" (also "") or "xchacha20-poly1305"
}

const (
	backupFormat   = 1 // of the archive; a newer one is refused
	manifestName   = "unidash-backup.json"
	encMagic       = "unidash-encrypted-backup-v1\n" // and v2, of the same length
	encChunk       = 64 << 10
	encIter        = 600_000 // PBKDF2-SHA256 rounds, as OWASP advises in 2023+
	encHeaderLen   = len(encMagic) + 16 + 4 + 16
	minPassphrase  = 12
	maxBackupBytes = 64 << 30 // the most an uploaded backup may hold, unpacked; less when the disk has less room
)

type backupManifest struct {
	Format  int    `json:"format"`
	Name    string `json:"name"`    // the backup's name where it was made
	Version string `json:"version"` // of UniDash that made it
	Time    int64  `json:"time"`
}

// archivePathRe is every file a backup may hold.
var archivePathRe = regexp.MustCompile(`^(logdb\.sqlite|logs\.sqlite|settings/(state\.json|tls\.key|tls\.crt|audit\.sqlite)|settings/backgrounds/[A-Za-z0-9_-][A-Za-z0-9._-]{0,127})$`)

// A badBackup error says what's wrong with a file sent as a backup (400, not 500).
type badBackup struct{ msg string }

func (e *badBackup) Error() string { return e.msg }

func bad(format string, a ...any) error { return &badBackup{fmt.Sprintf(format, a...)} }

var errPassphrase = bad("the passphrase is wrong: this backup was encrypted with another one")

// ---- encryption

const encMagic2 = "unidash-encrypted-backup-v2\n"

// A backupKDF makes the 32-byte key from a passphrase, a salt and its parameters, as the header stores them.
type backupKDF struct {
	id     byte
	params []byte // what new files get
	key    func(pass string, salt, params []byte) ([]byte, error)
}

// backupKDFs by setting name. The parameters a file names are checked, so an uploaded one can't ask for days or
// gigabytes. Argon2id's are RFC 9106's second choice, 64 MiB, 3 passes and 4 lanes: 35 ms on a desktop, about a
// second on a Raspberry Pi (estimated: 10–30 times slower at this).
var backupKDFs = map[string]backupKDF{
	"pbkdf2-sha256": {1, binary.BigEndian.AppendUint32(nil, encIter), func(pass string, salt, p []byte) ([]byte, error) {
		if len(p) != 4 || binary.BigEndian.Uint32(p) < 1000 || binary.BigEndian.Uint32(p) > 50_000_000 {
			return nil, bad("this encrypted backup is damaged")
		}
		return pbkdf2.Key(sha256.New, pass, salt, int(binary.BigEndian.Uint32(p)), 32)
	}},
	"argon2id": {2, []byte{0, 0, 0, 3, 0, 1, 0, 0, 4}, func(pass string, salt, p []byte) ([]byte, error) { // passes, KiB (uint32), lanes
		if len(p) != 9 {
			return nil, bad("this encrypted backup is damaged")
		}
		t, m, l := binary.BigEndian.Uint32(p), binary.BigEndian.Uint32(p[4:]), p[8]
		if t < 1 || t > 100 || m < 8*uint32(l) || m > 1<<20 || l < 1 || l > 64 {
			return nil, bad("this encrypted backup is damaged or asks for more than 1 GiB to open")
		}
		return argon2.IDKey([]byte(pass), salt, t, m, l, 32), nil
	}},
	"scrypt": {3, []byte{16, 0, 0, 0, 8, 0, 0, 0, 1}, func(pass string, salt, p []byte) ([]byte, error) { // log2 N, r, p (uint32): 64 MiB
		if len(p) != 9 {
			return nil, bad("this encrypted backup is damaged")
		}
		n, r, par := p[0], binary.BigEndian.Uint32(p[1:]), binary.BigEndian.Uint32(p[5:])
		if n < 10 || n > 22 || r < 1 || r > 32 || par < 1 || par > 16 || 128*uint64(r)<<n > 1<<30 {
			return nil, bad("this encrypted backup is damaged or asks for more than 1 GiB to open")
		}
		return scrypt.Key([]byte(pass), salt, 1<<n, int(r), int(par), 32)
	}},
}

// backupCiphers by setting name: both take a 32-byte key and add 16 bytes to each chunk.
var backupCiphers = map[string]struct {
	id   byte
	aead func(key []byte) cipher.AEAD
}{
	"aes-256-gcm":        {1, gcm},
	"xchacha20-poly1305": {2, func(key []byte) cipher.AEAD { a, _ := chacha20poly1305.NewX(key); return a }},
}

// backupKeys turns a derived key into the key chunks are sealed with and the check that tells a wrong passphrase.
func backupKeys(k []byte) (key, check []byte) {
	return hmacSHA256(k, "unidash backup encryption"), hmacSHA256(k, "unidash backup key check")[:16]
}

func gcm(key []byte) cipher.AEAD {
	block, _ := aes.NewCipher(key) // 32 bytes always
	aead, _ := cipher.NewGCM(block)
	return aead
}

// chunkNonce numbers a chunk: its number first, the last byte 1 for the last one. The key is new for every file.
func chunkNonce(size int, n uint64, last bool) []byte {
	nonce := make([]byte, size)
	binary.BigEndian.PutUint64(nonce, n)
	if last {
		nonce[size-1] = 1
	}
	return nonce
}

// encWriter encrypts what's written to it; Close writes the last chunk (it doesn't close w).
type encWriter struct {
	w    io.Writer
	aead cipher.AEAD
	ad   []byte // the header, bound to every chunk
	buf  []byte
	n    uint64
}

// newEncWriter encrypts with e's passphrase and algorithms.
func newEncWriter(w io.Writer, e BackupEncryption) (*encWriter, error) {
	kdf, ok := backupKDFs[cmp.Or(e.KDF, "argon2id")]
	ciph, ok2 := backupCiphers[cmp.Or(e.Cipher, "aes-256-gcm")]
	if !ok || !ok2 {
		return nil, errors.New("unknown backup encryption algorithm")
	}
	salt := make([]byte, 16)
	rand.Read(salt)
	k, err := kdf.key(e.Passphrase, salt, kdf.params)
	if err != nil {
		return nil, err
	}
	key, check := backupKeys(k)
	hdr := append([]byte(encMagic2), kdf.id, ciph.id)
	hdr = binary.BigEndian.AppendUint16(hdr, uint16(len(kdf.params)))
	hdr = append(append(append(hdr, kdf.params...), salt...), check...)
	if _, err := w.Write(hdr); err != nil {
		return nil, err
	}
	return &encWriter{w: w, aead: ciph.aead(key), ad: hdr, buf: make([]byte, 0, encChunk)}, nil
}

func (e *encWriter) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 {
		if len(e.buf) == encChunk { // full, and more follows: not the last chunk
			if err := e.flush(false); err != nil {
				return 0, err
			}
		}
		k := copy(e.buf[len(e.buf):encChunk], p)
		e.buf, p = e.buf[:len(e.buf)+k], p[k:]
	}
	return n, nil
}

func (e *encWriter) flush(last bool) error {
	_, err := e.w.Write(e.aead.Seal(nil, chunkNonce(e.aead.NonceSize(), e.n, last), e.buf, e.ad))
	e.n++
	e.buf = e.buf[:0]
	return err
}

func (e *encWriter) Close() error { return e.flush(true) }

// decReader reads what encWriter wrote. It fails unless every chunk opens, in order, through the last one.
type decReader struct {
	r     *bufio.Reader
	aead  cipher.AEAD
	ad    []byte
	n     uint64
	chunk []byte
	out   []byte
	done  bool
}

func newDecReader(r *bufio.Reader, pass string) (*decReader, error) {
	short := bad("this isn't an encrypted UniDash backup, or it's cut short")
	hdr := make([]byte, len(encMagic)+4)
	if _, err := io.ReadFull(r, hdr); err != nil {
		return nil, short
	}
	var salt, params, check []byte
	kdf, aead := backupKDFs["pbkdf2-sha256"], gcm
	switch string(hdr[:len(encMagic)]) {
	case encMagic: // v1: salt, iterations, check
		hdr = append(hdr, make([]byte, encHeaderLen-len(hdr))...)
		if _, err := io.ReadFull(r, hdr[len(encMagic)+4:]); err != nil {
			return nil, short
		}
		salt, params, check = hdr[len(encMagic):len(encMagic)+16], hdr[len(encMagic)+16:len(encMagic)+20], hdr[len(encMagic)+20:]
	case encMagic2:
		kid, cid, n := hdr[len(encMagic)], hdr[len(encMagic)+1], int(binary.BigEndian.Uint16(hdr[len(encMagic)+2:]))
		hdr = append(hdr, make([]byte, n+32)...)
		if _, err := io.ReadFull(r, hdr[len(encMagic)+4:]); err != nil {
			return nil, short
		}
		rest := hdr[len(encMagic)+4:]
		params, salt, check = rest[:n], rest[n:n+16], rest[n+16:]
		kdf.key, aead = nil, nil
		for _, k := range backupKDFs {
			if k.id == kid {
				kdf = k
			}
		}
		for _, c := range backupCiphers {
			if c.id == cid {
				aead = c.aead
			}
		}
		if kdf.key == nil || aead == nil {
			return nil, bad("this backup was encrypted with an algorithm this UniDash doesn't know: update this server first")
		}
	default:
		return nil, short
	}
	k, err := kdf.key(pass, salt, params)
	if err != nil {
		return nil, err
	}
	key, want := backupKeys(k)
	if !hmac.Equal(check, want) {
		return nil, errPassphrase
	}
	a := aead(key)
	return &decReader{r: r, aead: a, ad: hdr, chunk: make([]byte, encChunk+a.Overhead())}, nil
}

func (d *decReader) Read(p []byte) (int, error) {
	for len(d.out) == 0 {
		if d.done {
			return 0, io.EOF
		}
		n, err := io.ReadFull(d.r, d.chunk)
		last := false
		switch {
		case err == io.EOF || err == io.ErrUnexpectedEOF:
			last = true
		case err != nil:
			return 0, err
		default:
			if _, err := d.r.Peek(1); err == io.EOF {
				last = true
			} else if err != nil {
				return 0, err
			}
		}
		pt, err := d.aead.Open(d.chunk[:0], chunkNonce(d.aead.NonceSize(), d.n, last), d.chunk[:n], d.ad)
		if err != nil {
			return 0, bad("this encrypted backup is damaged, cut short or was changed")
		}
		d.n++
		d.out, d.done = pt, last
	}
	k := copy(p, d.out)
	d.out = d.out[k:]
	return k, nil
}

// ---- writing

// openBackupFiles opens every file of a backup folder, by its path in the archive. Once open, they can be read to
// the end even if a prune deletes the backup meanwhile. The caller holds backupMu, and closes them.
func openBackupFiles(dir string) (files map[string]*os.File, names []string, err error) {
	files = map[string]*os.File{}
	err = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		rel = filepath.ToSlash(rel)
		if !archivePathRe.MatchString(rel) {
			return nil // nothing else belongs in a backup
		}
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		files[rel] = f
		names = append(names, rel)
		return nil
	})
	if err != nil {
		closeFiles(files)
	}
	return files, names, err
}

func closeFiles(files map[string]*os.File) {
	for _, f := range files {
		f.Close()
	}
}

// writeArchive writes the backup's files as one tar.gz, encrypted when e has a passphrase.
func writeArchive(w io.Writer, name string, files map[string]*os.File, names []string, e BackupEncryption) error {
	out := w
	var enc *encWriter
	if e.Passphrase != "" {
		var err error
		if enc, err = newEncWriter(w, e); err != nil {
			return err
		}
		out = enc
	}
	gz, _ := gzip.NewWriterLevel(out, gzip.BestSpeed) // SQLite pages pack well already at the fastest level
	tw := tar.NewWriter(gz)
	t, _ := time.ParseInLocation(backupTime, name[:len(backupTime)], time.Local)
	man, _ := json.Marshal(backupManifest{Format: backupFormat, Name: name, Version: version, Time: t.Unix()})
	if err := tw.WriteHeader(&tar.Header{Name: manifestName, Mode: 0o600, Size: int64(len(man)), ModTime: t, Typeflag: tar.TypeReg}); err != nil {
		return err
	}
	if _, err := tw.Write(man); err != nil {
		return err
	}
	for _, n := range names {
		f := files[n]
		fi, err := f.Stat()
		if err != nil {
			return err
		}
		if err := tw.WriteHeader(&tar.Header{Name: n, Mode: 0o600, Size: fi.Size(), ModTime: fi.ModTime(), Typeflag: tar.TypeReg}); err != nil {
			return err
		}
		if _, err := io.Copy(tw, f); err != nil {
			return err
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	if err := gz.Close(); err != nil {
		return err
	}
	if enc != nil {
		return enc.Close()
	}
	return nil
}

// archiveName is a backup's file name when downloaded or copied off-site.
func archiveName(name string, encrypted bool) string {
	if encrypted {
		return name + ".tar.gz.enc"
	}
	return name + ".tar.gz"
}

// encryption is what new archives are encrypted with: no passphrase when encryption is off.
func (s *Server) encryption() BackupEncryption {
	if e := s.backupSettings().Encryption; e.Enabled {
		return e
	}
	return BackupEncryption{}
}

// ---- reading

// importRoom is the most an imported backup may unpack to: maxBackupBytes, or what the disk has free less 1 GiB.
func (s *Server) importRoom() int64 {
	var st syscall.Statfs_t
	if syscall.Statfs(s.st.dir, &st) == nil {
		return max(min(maxBackupBytes, int64(st.Bavail)*int64(st.Bsize)-1<<30), 0)
	}
	return maxBackupBytes
}

// importArchive reads a backup file from r into a new backup "<now>-<reason>", checking all of it first. pass
// opens an encrypted one; "" tries the saved passphrase. A plain one is always taken, encryption on or off.
func (s *Server) importArchive(r io.Reader, pass, reason string) (backupInfo, error) {
	if err := os.MkdirAll(s.backupDir(), 0o750); err != nil {
		return backupInfo{}, err
	}
	tmp, err := os.MkdirTemp(s.backupDir(), ".import-") // not a backup's name, so never listed or pruned
	if err != nil {
		return backupInfo{}, err
	}
	defer os.RemoveAll(tmp)
	if err := s.unpackArchive(r, pass, tmp); err != nil {
		return backupInfo{}, err
	}
	backupMu.Lock()
	defer backupMu.Unlock()
	now := time.Now()
	name, err := s.freeBackupName(now.Format(backupTime)+"-"+reason, false)
	if err != nil {
		return backupInfo{}, err
	}
	if err := os.Rename(tmp, filepath.Join(s.backupDir(), name)); err != nil {
		return backupInfo{}, err
	}
	os.Chmod(filepath.Join(s.backupDir(), name), 0o750)
	return backupInfo{Name: name, Time: now.Unix(), Size: dirSize(filepath.Join(s.backupDir(), name)), Reason: reason,
		Settings: fileExists(filepath.Join(s.backupDir(), name, "settings", "state.json"))}, nil
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func (s *Server) unpackArchive(r io.Reader, pass, dst string) error {
	br := bufio.NewReaderSize(r, 64<<10)
	var in io.Reader = br
	if head, _ := br.Peek(len(encMagic)); string(head) == encMagic || string(head) == encMagic2 {
		if pass = cmp.Or(pass, s.backupSettings().Encryption.Passphrase); pass == "" {
			return bad("this backup is encrypted: give the passphrase it was made with")
		}
		d, err := newDecReader(br, pass)
		if err != nil {
			return err
		}
		in = d
	}
	gz, err := gzip.NewReader(in)
	if err != nil {
		return cmp.Or(asBad(err), bad("this isn't a UniDash backup file"))
	}
	room := s.importRoom()
	tr := tar.NewReader(gz)
	seen := map[string]bool{}
	var man *backupManifest
	var total int64
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return cmp.Or(asBad(err), bad("this backup file is damaged: %v", err))
		}
		if man == nil { // the manifest comes first
			if h.Name != manifestName || h.Typeflag != tar.TypeReg || h.Size > 64<<10 {
				return bad("this isn't a UniDash backup file")
			}
			man = new(backupManifest)
			b, err := io.ReadAll(tr)
			if err != nil {
				return cmp.Or(asBad(err), bad("this backup file is damaged: %v", err))
			}
			if json.Unmarshal(b, man) != nil || man.Format < 1 {
				return bad("this isn't a UniDash backup file")
			}
			if man.Format > backupFormat {
				return bad("this backup was made by a newer UniDash (%s): update this server first", man.Version)
			}
			continue
		}
		if h.Typeflag == tar.TypeDir && (h.Name == "settings/" || h.Name == "settings/backgrounds/") {
			continue
		}
		if h.Typeflag != tar.TypeReg {
			return bad("this backup holds %q, which isn't a plain file: links and special files are refused", h.Name)
		}
		if !archivePathRe.MatchString(h.Name) || seen[h.Name] {
			return bad("this backup holds %q, which doesn't belong in a backup", h.Name)
		}
		seen[h.Name] = true
		if total += h.Size; h.Size < 0 || total > room {
			return bad("this backup is larger than the %d GiB this server has room for", room>>30)
		}
		p := filepath.Join(dst, filepath.FromSlash(h.Name)) // safe: the name matched archivePathRe
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			return err
		}
		f, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		_, err = io.Copy(f, tr)
		if err == nil {
			err = f.Sync()
		}
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return cmp.Or(asBad(err), err)
		}
	}
	// Read on to the end, so gzip checks its checksum and an encrypted file's last chunk is opened.
	if n, err := io.Copy(io.Discard, io.LimitReader(gz, 1<<20)); err != nil || n == 1<<20 {
		return cmp.Or(asBad(err), bad("this backup file is damaged or has more after its end"))
	}
	switch {
	case man == nil:
		return bad("this isn't a UniDash backup file")
	case !seen["logdb.sqlite"]:
		return bad("this backup has no log database")
	}
	if seen["settings/state.json"] {
		b, err := os.ReadFile(filepath.Join(dst, "settings", "state.json"))
		if err == nil {
			_, err = parseState(b)
		}
		if err != nil {
			return bad("this backup's settings can't be read: %v", err)
		}
	}
	return nil
}

// asBad passes on the errors that say the file is wrong (a wrong passphrase, a damaged chunk, too large) as they
// are, and nil for the others.
func asBad(err error) error {
	var b *badBackup
	var tooBig *http.MaxBytesError
	if errors.As(err, &b) {
		return b
	}
	if errors.As(err, &tooBig) {
		return bad("this backup is larger than the %d GiB this server takes", tooBig.Limit>>30)
	}
	if errors.Is(err, gzip.ErrChecksum) || errors.Is(err, gzip.ErrHeader) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, tar.ErrHeader) {
		return bad("this backup file is damaged or cut short")
	}
	return nil
}

func importError(w http.ResponseWriter, err error) {
	var b *badBackup
	if errors.As(err, &b) {
		http.Error(w, b.msg, http.StatusBadRequest)
		return
	}
	http.Error(w, "import failed: "+err.Error(), http.StatusInternalServerError)
}

// ---- handlers

// downloadBackup sends a backup as one file, streamed: encrypted when encryption is on.
func (s *Server) downloadBackup(w http.ResponseWriter, r *http.Request) {
	if t := s.tokenOf(r); t != nil && t.Scope != "full" {
		http.Error(w, "a read-only token can't download backups: they hold the server's secrets", http.StatusForbidden)
		return
	}
	name := r.PathValue("name")
	dir := filepath.Join(s.backupDir(), name)
	backupMu.Lock()
	fi, err := os.Lstat(dir)
	var files map[string]*os.File
	var names []string
	if backupRe.MatchString(name) && err == nil && fi.IsDir() {
		files, names, err = openBackupFiles(dir)
	} else {
		err = errNotFound
	}
	backupMu.Unlock()
	if err != nil {
		if errors.Is(err, errNotFound) {
			http.Error(w, "no such backup", http.StatusNotFound)
		} else {
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
		return
	}
	defer closeFiles(files)
	enc := s.encryption()
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", `attachment; filename="unidash-`+archiveName(name, enc.Passphrase != "")+`"`)
	w.Header().Set("Cache-Control", "no-store")
	err = writeArchive(w, name, files, names, enc)
	user, _ := s.who(r)
	e := auditEntry{User: user, Device: device(r), What: "Downloaded backup " + name, OK: err == nil, Org: max(s.orgOf(r), 1)}
	if t := s.tokenOf(r); t != nil {
		e.Via = "token " + t.Name + " (" + t.ID + ")"
	}
	if err != nil {
		e.Error = err.Error()
	}
	s.logAudit(e) // a GET, which the audit middleware leaves out
	if err != nil {
		log.Printf("backup: download of %s: %v", name, err)
		panic(http.ErrAbortHandler) // the status is sent already: cut the connection, so the file is seen to be incomplete
	}
}

// uploadBackup takes a backup file as the request's body and adds it to the backups, to be restored from there.
func (s *Server) uploadBackup(w http.ResponseWriter, r *http.Request) {
	b, err := s.importArchive(http.MaxBytesReader(w, r.Body, s.importRoom()), r.Header.Get("X-Backup-Passphrase"), "uploaded")
	if err != nil {
		importError(w, err)
		return
	}
	writeJSON(w, b)
}

// putBackupEncryption turns encryption on with a passphrase ("" keeps the saved one), or off, which forgets it.
func (s *Server) putBackupEncryption(w http.ResponseWriter, r *http.Request) {
	var in BackupEncryption
	if !readJSON(w, r, &in) {
		return
	}
	err := s.st.update(func(st *State) error {
		if !in.Enabled {
			st.Backup.Encryption = BackupEncryption{}
			return nil
		}
		in.Passphrase = cmp.Or(in.Passphrase, st.Backup.Encryption.Passphrase)
		if err := in.check(); err != nil {
			return err
		}
		st.Backup.Encryption = in
		return nil
	})
	if err != nil {
		httpError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (e *BackupEncryption) check() error {
	if e.Enabled && len([]rune(e.Passphrase)) < minPassphrase {
		return fmt.Errorf("a passphrase needs at least %d characters", minPassphrase)
	}
	if len(e.Passphrase) > 1024 {
		return errors.New("the passphrase is too long")
	}
	if _, ok := backupKDFs[cmp.Or(e.KDF, "argon2id")]; !ok {
		return fmt.Errorf("the key derivation must be one of %v", slices.Sorted(maps.Keys(backupKDFs)))
	}
	if _, ok := backupCiphers[cmp.Or(e.Cipher, "aes-256-gcm")]; !ok {
		return fmt.Errorf("the cipher must be one of %v", slices.Sorted(maps.Keys(backupCiphers)))
	}
	return nil
}
