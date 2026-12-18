package service

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jixoai/desk/go/internal/cu/cdp"
	"github.com/jixoai/desk/go/internal/cu/desktop"
	"github.com/jixoai/desk/go/internal/cu/profile"
	"github.com/jixoai/desk/go/internal/cu/secure"
)

const (
	snapshotTTL      = 30 * time.Second
	frameTTL         = 10 * time.Minute
	frameMaxCount    = 200
	frameMaxBytes    = 256 << 20
	snapshotLimit    = 512
	inlineFrameLimit = 2 << 20

	// defaultSemanticMemoryBudget bounds all retained semantic payloads, not
	// per snapshot. The per-snapshot cap is cdp.DefaultMaxResponseBytes (8 MiB).
	defaultSemanticMemoryBudget = 64 << 20
	// defaultObserveResponseBytes is the contract's whole observe response cap.
	defaultObserveResponseBytes = 8 << 20
)

// frameMeta is the wire metadata for one captured frame.
type frameMeta struct {
	Mode       string
	Mime       string
	Width      int
	Height     int
	Bytes      int
	SHA256     string
	Path       string
	URL        string
	DataBase64 string
	ExpiresAt  time.Time
}

func (f *frameMeta) wire() map[string]any {
	switch f.Mode {
	case "file":
		return map[string]any{
			"mode":       "file",
			"mime":       f.Mime,
			"width":      f.Width,
			"height":     f.Height,
			"bytes":      f.Bytes,
			"sha256":     f.SHA256,
			"path":       f.Path,
			"url":        f.URL,
			"expires_at": f.ExpiresAt.UTC().Format(time.RFC3339),
		}
	case "inline":
		return map[string]any{
			"mode":        "inline",
			"mime":        f.Mime,
			"width":       f.Width,
			"height":      f.Height,
			"bytes":       f.Bytes,
			"sha256":      f.SHA256,
			"data_base64": f.DataBase64,
		}
	default:
		return map[string]any{
			"mode":   "none",
			"mime":   nil,
			"width":  0,
			"height": 0,
			"bytes":  0,
			"sha256": nil,
		}
	}
}

func noFrameMeta() *frameMeta { return &frameMeta{Mode: "none"} }

type frameFile struct {
	Path      string
	Mime      string
	Width     int
	Height    int
	Bytes     int
	SHA256    string
	CreatedAt time.Time
	ExpiresAt time.Time
}

// frameStore writes and evicts frames on disk.
type frameStore struct {
	mu      sync.Mutex
	dir     string
	now     func() time.Time
	entries map[string]*frameFile
}

func newFrameStore(dir string, now func() time.Time) *frameStore {
	store := &frameStore{dir: dir, now: now, entries: map[string]*frameFile{}}
	store.scan()
	store.cleanupLocked()
	return store
}

func (f *frameStore) scan() {
	entries, err := os.ReadDir(f.dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasPrefix(entry.Name(), "snap_") {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		id := strings.TrimSuffix(strings.TrimSuffix(entry.Name(), ".jpg"), ".png")
		mime := "image/jpeg"
		if strings.HasSuffix(entry.Name(), ".png") {
			mime = "image/png"
		}
		f.entries[id] = &frameFile{
			Path:      filepath.Join(f.dir, entry.Name()),
			Mime:      mime,
			Bytes:     int(info.Size()),
			CreatedAt: info.ModTime(),
			ExpiresAt: info.ModTime().Add(frameTTL),
		}
	}
}

// write stores frame bytes for snapshotID and returns the meta.
func (f *frameStore) write(snapshotID, format string, data []byte, width, height int) (*frameMeta, error) {
	ext := ".jpg"
	mime := "image/jpeg"
	if format == "png" {
		ext = ".png"
		mime = "image/png"
	}
	path := filepath.Join(f.dir, snapshotID+ext)
	if err := secure.WriteFileAtomic(path, data); err != nil {
		return nil, err
	}
	digest := sha256.Sum256(data)
	now := f.now().UTC()
	file := &frameFile{
		Path:      path,
		Mime:      mime,
		Width:     width,
		Height:    height,
		Bytes:     len(data),
		SHA256:    hex.EncodeToString(digest[:]),
		CreatedAt: now,
		ExpiresAt: now.Add(frameTTL),
	}
	f.mu.Lock()
	f.entries[snapshotID] = file
	f.cleanupLocked()
	f.mu.Unlock()
	return &frameMeta{
		Mode:      "file",
		Mime:      mime,
		Width:     width,
		Height:    height,
		Bytes:     len(data),
		SHA256:    file.SHA256,
		Path:      path,
		ExpiresAt: file.ExpiresAt,
	}, nil
}

func (f *frameStore) get(snapshotID string) (*frameFile, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	file, ok := f.entries[snapshotID]
	if !ok {
		return nil, false
	}
	if !f.now().Before(file.ExpiresAt) {
		delete(f.entries, snapshotID)
		_ = os.Remove(file.Path)
		return nil, false
	}
	return file, true
}

func (f *frameStore) cleanup() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cleanupLocked()
}

func (f *frameStore) cleanupLocked() {
	now := f.now()
	type aged struct {
		id   string
		file *frameFile
	}
	all := make([]aged, 0, len(f.entries))
	total := 0
	for id, file := range f.entries {
		if !now.Before(file.ExpiresAt) {
			delete(f.entries, id)
			_ = os.Remove(file.Path)
			continue
		}
		all = append(all, aged{id: id, file: file})
		total += file.Bytes
	}
	if len(all) <= frameMaxCount && total <= frameMaxBytes {
		return
	}
	sort.Slice(all, func(i, j int) bool { return all[i].file.CreatedAt.Before(all[j].file.CreatedAt) })
	for _, item := range all {
		if len(f.entries) <= frameMaxCount && total <= frameMaxBytes {
			break
		}
		delete(f.entries, item.id)
		_ = os.Remove(item.file.Path)
		total -= item.file.Bytes
	}
}

// profileSnapshot is the immutable profile state stored with a snapshot.
type profileSnapshot struct {
	Kind             string
	ID               string
	Version          int
	DocumentRevision int
	Tier             int
	Specificity      int
	Observe          []string
	Act              []string
	Constraints      *profile.Constraints
	Fallback         *profile.Fallback
}

func (p profileSnapshot) wire() map[string]any {
	return map[string]any{
		"kind":              p.Kind,
		"id":                p.ID,
		"version":           p.Version,
		"document_revision": p.DocumentRevision,
		"tier":              p.Tier,
		"specificity":       p.Specificity,
	}
}

type snapshotRecord struct {
	ID             string
	Version        int64
	CreatedAt      time.Time
	ExpiresAt      time.Time
	Profile        profileSnapshot
	Observers      []string
	Target         desktop.Window
	TargetIdentity profile.WindowTarget
	CaptureBounds  desktop.Rect
	Monitors       []desktop.Monitor
	Frame          *frameMeta
	Semantic       *cdp.Snapshot
	SemanticBytes  int64
	CDPHandle      *cdp.Handle
}

// snapshotStore keeps snapshots in process memory for the 30 second window.
// semanticBudget bounds the aggregate semantic payload across all retained
// snapshots so an observe loop cannot pin hundreds of MiB.
type snapshotStore struct {
	mu             sync.Mutex
	now            func() time.Time
	next           int64
	records        map[string]*snapshotRecord
	order          []string
	semanticBudget int64
	semanticBytes  int64
}

func newSnapshotStore(now func() time.Time, semanticBudget int64) *snapshotStore {
	if semanticBudget <= 0 {
		semanticBudget = defaultSemanticMemoryBudget
	}
	return &snapshotStore{
		now:            now,
		records:        map[string]*snapshotRecord{},
		semanticBudget: semanticBudget,
	}
}

func (s *snapshotStore) reserveVersion() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.next++
	return s.next
}

func (s *snapshotStore) add(record *snapshotRecord) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if record.Version == 0 {
		s.next++
		record.Version = s.next
	} else if record.Version > s.next {
		s.next = record.Version
	}
	if record.ExpiresAt.IsZero() {
		record.ExpiresAt = record.CreatedAt.Add(snapshotTTL)
	}
	record.SemanticBytes = semanticSize(record.Semantic)
	s.records[record.ID] = record
	s.order = append(s.order, record.ID)
	s.semanticBytes += record.SemanticBytes
	s.enforceLimitsLocked(record.ID)
}

func (s *snapshotStore) enforceLimitsLocked(keep string) {
	for len(s.records) > snapshotLimit || s.semanticBytes > s.semanticBudget {
		oldest := ""
		for _, id := range s.order {
			if _, ok := s.records[id]; ok {
				oldest = id
				break
			}
		}
		if oldest == "" {
			return
		}
		if oldest == keep && len(s.records) == 1 {
			// A single snapshot larger than the configured budget is kept; the
			// per-snapshot cap and the response budget already bound it.
			return
		}
		s.removeLocked(oldest)
	}
}

func (s *snapshotStore) removeLocked(id string) {
	record, ok := s.records[id]
	if !ok {
		return
	}
	delete(s.records, id)
	s.semanticBytes -= record.SemanticBytes
	for index, value := range s.order {
		if value == id {
			s.order = append(s.order[:index], s.order[index+1:]...)
			break
		}
	}
}

func semanticSize(snapshot *cdp.Snapshot) int64 {
	if snapshot == nil {
		return 0
	}
	raw, err := json.Marshal(snapshot)
	if err != nil {
		return 0
	}
	return int64(len(raw))
}

func (s *snapshotStore) get(id string) (*snapshotRecord, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	record, ok := s.records[id]
	if !ok {
		return nil, false
	}
	if !s.now().Before(record.ExpiresAt) {
		s.removeLocked(id)
		return nil, false
	}
	return record, true
}

func (s *snapshotStore) pruneExpired() {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	kept := s.order[:0]
	for _, id := range s.order {
		record, ok := s.records[id]
		if !ok {
			continue
		}
		if !now.Before(record.ExpiresAt) {
			delete(s.records, id)
			s.semanticBytes -= record.SemanticBytes
			continue
		}
		kept = append(kept, id)
	}
	s.order = kept
}

func newSnapshotID() (string, error) {
	var raw [12]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("generate snapshot id: %w", err)
	}
	return "snap_" + hex.EncodeToString(raw[:]), nil
}
