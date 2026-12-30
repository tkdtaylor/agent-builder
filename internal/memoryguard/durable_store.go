package memoryguard

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
)

// DefaultCompactThreshold is the default number of journal mutations after which
// DurableStore automatically compacts snapshot.json and truncates journal.jsonl.
const DefaultCompactThreshold = 256

// DurableStore is a generic, memory-guard-gated, crash-safe cross-session memory
// store (ADR 065, task 172). Unlike MemoryGuardStore, it is durable: every write
// is gated through Client.ValidateWrite AND persisted to an append-only, fsync'd
// JSONL journal (with snapshot/compaction), so state survives a process restart;
// every read is gated through Client.ValidateRead and fails closed on denial,
// never returning a value the guard just rejected.
//
// The crash-safe journal mechanics mirror internal/runstore's FileStore,
// reimplemented locally because internal/memoryguard must stay a stdlib-only leaf
// (F-012) and cannot import internal/runstore.
//
// On-disk layout under dir:
//
//	journal.jsonl  append-only, one durableLine per line, 0600, fsync'd per Put/Delete.
//	snapshot.json  a compacted map[key]durableEntry, written atomically by Compact.
//
// P must be JSON round-trippable.
type DurableStore[P any] struct {
	mu               sync.Mutex
	client           *Client
	identity         string
	dir              string
	index            map[string]durableEntry[P]
	renameFunc       func(oldpath, newpath string) error
	compactThreshold int
	journalOps       int
	syncedDaemonGen  uint64
}

// durableEntry is the in-memory value plus the memory-guard stored_id handle
// (needed for VerifyDelete on Delete) and exact-key read token.
type durableEntry[P any] struct {
	Value     P      `json:"value"`
	StoredID  string `json:"stored_id,omitempty"`
	ReadToken string `json:"read_token,omitempty"`
	Identity  string `json:"identity,omitempty"`
}

// durableLine is one journal record. Deleted marks a tombstone.
type durableLine[P any] struct {
	Key       string `json:"key"`
	Value     P      `json:"value,omitempty"`
	StoredID  string `json:"stored_id,omitempty"`
	ReadToken string `json:"read_token,omitempty"`
	Identity  string `json:"identity,omitempty"`
	Deleted   bool   `json:"deleted,omitempty"`
}

const (
	durableJournalName  = "journal.jsonl"
	durableSnapshotName = "snapshot.json"
	durableTmpName      = "snapshot.json.tmp"
	durableFileMode     = 0o600
	durableDirMode      = 0o700
)

// NewDurableStore opens (creating if absent) dir and rebuilds the in-memory index
// by replaying snapshot.json then journal.jsonl, mirroring runstore.NewFileStore's
// crash-safety rules: a truncated final journal line (crash mid-append) is tolerated
// and dropped; a malformed line earlier, or a malformed snapshot, fails loud.
func NewDurableStore[P any](client *Client, identity, dir string) (*DurableStore[P], error) {
	if err := os.MkdirAll(dir, durableDirMode); err != nil {
		return nil, fmt.Errorf("memoryguard durable: create dir %q: %w", dir, err)
	}
	if client != nil {
		client.setStoreDirIfUnset(dir)
	}
	s := &DurableStore[P]{
		client:           client,
		identity:         identity,
		dir:              dir,
		index:            make(map[string]durableEntry[P]),
		renameFunc:       os.Rename,
		compactThreshold: DefaultCompactThreshold,
	}
	if err := s.loadSnapshot(); err != nil {
		return nil, err
	}
	if err := s.replayJournal(); err != nil {
		return nil, err
	}
	return s, nil
}

// SetCompactThreshold sets the journal-operation threshold for automatic compaction.
// Values <= 0 disable automatic compaction (manual Compact still works).
func (s *DurableStore[P]) SetCompactThreshold(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.compactThreshold = n
}

// WithCompactThreshold configures the automatic compaction threshold and returns s.
func (s *DurableStore[P]) WithCompactThreshold(n int) *DurableStore[P] {
	s.SetCompactThreshold(n)
	return s
}

func (s *DurableStore[P]) journalPath() string  { return filepath.Join(s.dir, durableJournalName) }
func (s *DurableStore[P]) snapshotPath() string { return filepath.Join(s.dir, durableSnapshotName) }
func (s *DurableStore[P]) tmpPath() string      { return filepath.Join(s.dir, durableTmpName) }

func (s *DurableStore[P]) apply(line durableLine[P]) {
	if line.Deleted {
		delete(s.index, line.Key)
		return
	}
	s.index[line.Key] = durableEntry[P]{
		Value:     line.Value,
		StoredID:  line.StoredID,
		ReadToken: line.ReadToken,
		Identity:  line.Identity,
	}
}

func (s *DurableStore[P]) loadSnapshot() error {
	data, err := os.ReadFile(s.snapshotPath())
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("memoryguard durable: read snapshot %q: %w", s.snapshotPath(), err)
	}
	if len(data) == 0 {
		return nil
	}
	var snap map[string]durableEntry[P]
	if jsonErr := json.Unmarshal(data, &snap); jsonErr != nil {
		return fmt.Errorf("memoryguard durable: parse snapshot %q: %w (snapshot may be corrupted)", s.snapshotPath(), jsonErr)
	}
	for k, e := range snap {
		s.index[k] = e
	}
	return nil
}

func (s *DurableStore[P]) replayJournal() error {
	data, err := os.ReadFile(s.journalPath())
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("memoryguard durable: read journal %q: %w", s.journalPath(), err)
	}
	if len(data) == 0 {
		return nil
	}
	finalNewline := data[len(data)-1] == '\n'
	lines := strings.Split(string(data), "\n")
	if finalNewline && len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	for i, line := range lines {
		isLast := i == len(lines)-1
		tolerate := isLast && !finalNewline
		if strings.TrimSpace(line) == "" {
			continue
		}
		var rec durableLine[P]
		if jsonErr := json.Unmarshal([]byte(line), &rec); jsonErr != nil {
			if tolerate {
				break
			}
			return fmt.Errorf("memoryguard durable: parse journal %q line %d: %w (journal may be corrupted)", s.journalPath(), i+1, jsonErr)
		}
		s.apply(rec)
		s.journalOps++
	}
	return nil
}

// appendLine marshals line and appends it as one fsync'd 0600 JSONL line.
func (s *DurableStore[P]) appendLine(line durableLine[P]) error {
	data, err := json.Marshal(line)
	if err != nil {
		return fmt.Errorf("memoryguard durable: marshal line for key %q: %w", line.Key, err)
	}
	data = append(data, '\n')
	f, err := os.OpenFile(s.journalPath(), os.O_APPEND|os.O_CREATE|os.O_WRONLY, durableFileMode)
	if err != nil {
		return fmt.Errorf("memoryguard durable: open journal %q: %w", s.journalPath(), err)
	}
	if _, werr := f.Write(data); werr != nil {
		_ = f.Close()
		return fmt.Errorf("memoryguard durable: append journal %q: %w", s.journalPath(), werr)
	}
	if serr := f.Sync(); serr != nil {
		_ = f.Close()
		return fmt.Errorf("memoryguard durable: fsync journal %q: %w", s.journalPath(), serr)
	}
	if cerr := f.Close(); cerr != nil {
		return fmt.Errorf("memoryguard durable: close journal %q: %w", s.journalPath(), cerr)
	}
	return nil
}

func sanitizeKeyToken(key string) string {
	var b strings.Builder
	b.Grow(len(key))
	for i := 0; i < len(key); i++ {
		ch := key[i]
		if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '-' || ch == '_' {
			b.WriteByte(ch)
		} else {
			b.WriteByte('_')
		}
	}
	return b.String()
}

func newReadToken(key string) (string, error) {
	var rnd [8]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return "", fmt.Errorf("memoryguard durable: generate read token: %w", err)
	}
	return "mgkey__" + sanitizeKeyToken(key) + "__" + hex.EncodeToString(rnd[:]) + "__", nil
}

// syncEphemeralDaemonLocked re-registers replayed entries only when talking to a
// managed memory-guard serve binary that lacks persistent storage flags and wrote
// no files to its persistent directory. Entries whose ReadToken is already live in
// the current daemon handle (e.g. written by another DurableStore sharing Client)
// are linked in place without calling ValidateWrite a second time.
func (s *DurableStore[P]) syncEphemeralDaemonLocked() error {
	if s.client == nil || len(s.index) == 0 {
		return nil
	}
	h, err := s.client.currentManagedDaemon()
	if err != nil {
		return err
	}
	if h == nil || !h.ephemeral || s.syncedDaemonGen == h.gen {
		if h != nil {
			s.syncedDaemonGen = h.gen
		}
		return nil
	}

	keys := make([]string, 0, len(s.index))
	for k := range s.index {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	for _, k := range keys {
		entry := s.index[k]
		if entry.ReadToken != "" {
			if liveSID, ok := h.lookupToken(entry.ReadToken); ok {
				if entry.StoredID != liveSID {
					entry.StoredID = liveSID
					s.index[k] = entry
				}
				continue
			}
		}
		entryJSON, merr := json.Marshal(entry.Value)
		if merr != nil {
			return fmt.Errorf("memoryguard durable: marshal entry %q for daemon sync: %w", k, merr)
		}
		token := entry.ReadToken
		if token == "" {
			tok, terr := newReadToken(k)
			if terr != nil {
				return terr
			}
			token = tok
		}
		writerID := entry.Identity
		if writerID == "" {
			writerID = s.identity
		}
		newSID, werr := s.client.ValidateWrite(token+"\n"+string(entryJSON), writerID)
		if werr != nil {
			return werr
		}
		h.recordToken(token, newSID)
		entry.StoredID = newSID
		entry.ReadToken = token
		entry.Identity = writerID
		s.index[k] = entry
	}
	s.syncedDaemonGen = h.gen
	return nil
}

// Put gates value through the memory-guard write-gate FIRST while holding s.mu so
// the memory-guard server ordering and the local journal/index ordering cannot
// diverge under concurrent writes. On denial it returns ErrWriteGateDenied (wrapped)
// and writes NOTHING to disk.
func (s *DurableStore[P]) Put(key string, value P) error {
	entryJSON, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("memoryguard durable: serialise value for key %q: %w", key, err)
	}
	readToken, err := newReadToken(key)
	if err != nil {
		return err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.syncEphemeralDaemonLocked(); err != nil {
		return fmt.Errorf("memoryguard durable: write-gate for key %q: %w", key, err)
	}

	prev, existed := s.index[key]

	storedID, err := s.client.ValidateWrite(readToken+"\n"+string(entryJSON), s.identity)
	if err != nil {
		return fmt.Errorf("memoryguard durable: write-gate for key %q: %w", key, err)
	}
	if h := s.client.peekManagedDaemon(); h != nil {
		h.recordToken(readToken, storedID)
		if s.syncedDaemonGen == 0 {
			s.syncedDaemonGen = h.gen
		}
	}
	if existed && prev.StoredID != "" && prev.StoredID != storedID {
		s.client.retireSuperseded(prev.ReadToken, prev.StoredID)
	}

	line := durableLine[P]{
		Key:       key,
		Value:     value,
		StoredID:  storedID,
		ReadToken: readToken,
		Identity:  s.identity,
	}
	if aerr := s.appendLine(line); aerr != nil {
		return aerr
	}
	s.apply(line)
	s.journalOps++
	if s.compactThreshold > 0 && s.journalOps >= s.compactThreshold {
		if cerr := s.compactLocked(); cerr != nil {
			return cerr
		}
	}
	return nil
}

// StoredID returns the memory-guard stored_id handle recorded for key on its last
// Put, and whether the key is present. Used by callers (and tests) that need the
// opaque handle; not gated (it returns no memory content, only the handle).
func (s *DurableStore[P]) StoredID(key string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.index[key]
	if !ok {
		return "", false
	}
	return e.StoredID, true
}

// Keys returns the sorted list of non-deleted keys currently present in the
// durable index. It returns key metadata only (never entry content), so callers
// must still call Get to read values through the memory-guard read-gate.
func (s *DurableStore[P]) Keys() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	keys := make([]string, 0, len(s.index))
	for k := range s.index {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// Get gates the read through the memory-guard read-gate using the entry's exact
// scoped read token. A key that was never written returns (zero, false, nil)
// WITHOUT a gate call. A present key is gated: on ErrReadGateDenied it returns
// (zero, false, wrapped err), NEVER the cached value; on allow it honors any
// redacted JSON content returned by memory-guard.
func (s *DurableStore[P]) Get(key string) (P, bool, error) {
	var zero P

	s.mu.Lock()
	_, ok := s.index[key]
	if !ok {
		s.mu.Unlock()
		return zero, false, nil
	}
	if err := s.syncEphemeralDaemonLocked(); err != nil {
		s.mu.Unlock()
		return zero, false, fmt.Errorf("memoryguard durable: read-gate for key %q: %w", key, err)
	}
	entry, ok := s.index[key]
	s.mu.Unlock()

	if !ok {
		return zero, false, nil
	}

	query := entry.ReadToken
	if query == "" {
		query = key
	}
	contentRedacted, _, err := s.client.ValidateRead(query, s.identity)
	if err != nil {
		return zero, false, fmt.Errorf("memoryguard durable: read-gate for key %q: %w", key, err)
	}

	val, rerr := resolveReadValue(entry.ReadToken, entry.Value, contentRedacted)
	if rerr != nil {
		return zero, false, fmt.Errorf("memoryguard durable: read-gate for key %q: %w", key, rerr)
	}
	return val, true, nil
}

func resolveReadValue[P any](readToken string, cached P, contentRedacted string) (P, error) {
	var zero P
	if contentRedacted == "" || contentRedacted == "ok" {
		return cached, nil
	}
	if strings.Contains(contentRedacted, "mgkey__") {
		if readToken == "" {
			return zero, fmt.Errorf("%w: unexpected scoped read response", ErrReadGateDenied)
		}
		prefix := readToken + "\n"
		idx := strings.LastIndex(contentRedacted, prefix)
		if idx < 0 {
			return zero, fmt.Errorf("%w: key token mismatch in read response", ErrReadGateDenied)
		}
		payload := contentRedacted[idx+len(prefix):]
		if next := strings.Index(payload, "\nmgkey__"); next >= 0 {
			payload = payload[:next]
		}
		var redacted P
		if err := json.Unmarshal([]byte(strings.TrimSpace(payload)), &redacted); err != nil {
			return zero, fmt.Errorf("%w: invalid redacted payload: %v", ErrReadGateDenied, err)
		}
		return redacted, nil
	}
	var redacted P
	if err := json.Unmarshal([]byte(contentRedacted), &redacted); err == nil {
		return redacted, nil
	}
	return cached, nil
}

// Delete calls VerifyDelete on the entry's stored_id BEFORE erasing StoredID on
// transient transport errors, so a retried Delete after a socket recovery still
// verifies the original StoredID. On clean confirmation or genuine tamper
// (ErrTamperDetected), the entry is durably tombstoned and evicted from memory.
func (s *DurableStore[P]) Delete(key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	entry, ok := s.index[key]
	if !ok {
		return nil
	}
	if err := s.syncEphemeralDaemonLocked(); err != nil {
		return fmt.Errorf("memoryguard durable: delete-verify for key %q: %w", key, err)
	}
	entry = s.index[key]

	verifyErr := s.client.VerifyDelete(entry.StoredID)
	if verifyErr != nil && !errors.Is(verifyErr, ErrTamperDetected) {
		return fmt.Errorf("memoryguard durable: delete-verify for key %q: %w", key, verifyErr)
	}
	if h := s.client.peekManagedDaemon(); h != nil {
		h.forgetToken(entry.ReadToken)
	}

	if aerr := s.appendLine(durableLine[P]{Key: key, Deleted: true}); aerr != nil {
		if verifyErr != nil {
			return fmt.Errorf("memoryguard durable: delete-verify for key %q: %w", key, verifyErr)
		}
		return aerr
	}
	delete(s.index, key)
	s.journalOps++
	if s.compactThreshold > 0 && s.journalOps >= s.compactThreshold {
		if cerr := s.compactLocked(); cerr != nil && verifyErr == nil {
			return cerr
		}
	}

	if verifyErr != nil {
		return fmt.Errorf("memoryguard durable: delete-verify for key %q: %w", key, verifyErr)
	}
	return nil
}

// Compact atomically snapshots the current index to snapshot.json (temp + fsync +
// rename + parent-dir fsync) and truncates the journal, mirroring
// runstore.FileStore.Compact. On any error before the rename, the prior
// snapshot/journal are left untouched.
func (s *DurableStore[P]) Compact() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.compactLocked()
}

func (s *DurableStore[P]) compactLocked() error {
	data, err := json.MarshalIndent(s.index, "", "  ")
	if err != nil {
		return fmt.Errorf("memoryguard durable: marshal snapshot: %w", err)
	}
	tmp := s.tmpPath()
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, durableFileMode)
	if err != nil {
		return fmt.Errorf("memoryguard durable: open snapshot temp %q: %w", tmp, err)
	}
	if _, werr := f.Write(data); werr != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return fmt.Errorf("memoryguard durable: write snapshot temp %q: %w", tmp, werr)
	}
	if serr := f.Sync(); serr != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return fmt.Errorf("memoryguard durable: fsync snapshot temp %q: %w", tmp, serr)
	}
	if cerr := f.Close(); cerr != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("memoryguard durable: close snapshot temp %q: %w", tmp, cerr)
	}
	if rerr := s.renameFunc(tmp, s.snapshotPath()); rerr != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("memoryguard durable: rename snapshot into place: %w", rerr)
	}
	if derr := syncDurableDir(s.dir); derr != nil {
		return fmt.Errorf("memoryguard durable: fsync dir %q after rename: %w", s.dir, derr)
	}
	if terr := os.Truncate(s.journalPath(), 0); terr != nil && !os.IsNotExist(terr) {
		return fmt.Errorf("memoryguard durable: truncate journal after compact: %w", terr)
	}
	s.journalOps = 0
	return nil
}

func syncDurableDir(dir string) error {
	df, err := os.Open(dir) //nolint:gosec
	if err != nil {
		return err
	}
	syncErr := df.Sync()
	closeErr := df.Close()
	if syncErr != nil && !errors.Is(syncErr, syscall.EINVAL) {
		return syncErr
	}
	return closeErr
}

// Close closes the underlying client if it implements io.Closer.
func (s *DurableStore[P]) Close() error {
	if s == nil || s.client == nil {
		return nil
	}
	return s.client.Close()
}
