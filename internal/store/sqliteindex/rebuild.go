package sqliteindex

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/ilyachch/mnemonic/internal/apperr"
	mnemonicfs "github.com/ilyachch/mnemonic/internal/platform/fs"
	"github.com/ilyachch/mnemonic/internal/store/markdownstore"
)

// RebuildResult summarizes a rebuild.
type RebuildResult struct {
	KBID         string `json:"kb_id"`
	NotesSeen    int    `json:"notes_seen"`
	NotesIndexed int    `json:"notes_indexed"`
	Status       string `json:"status"`
}

// Rebuild builds a fresh index database and swaps it into place.
func (s Store) Rebuild() (RebuildResult, error) {
	if err := s.validateIndexPath(); err != nil {
		return RebuildResult{}, err
	}
	if strings.TrimSpace(s.RootDir) == "" {
		return RebuildResult{}, errors.New("root dir is required")
	}

	guard, err := acquireRebuildLock(s.IndexPath)
	if err != nil {
		return RebuildResult{}, err
	}
	defer func() { _ = guard.Unlock() }()
	defer func() { _ = guard.Close() }()

	docs, errs, err := ScanNotes(s.RootDir)
	if err != nil {
		return RebuildResult{}, err
	}
	if len(errs) > 0 {
		return RebuildResult{}, errs[0]
	}

	tempPath := tempIndexPath(s.IndexPath)
	_ = os.Remove(tempPath)
	if err = os.MkdirAll(filepath.Dir(tempPath), 0o755); err != nil {
		return RebuildResult{}, err
	}

	db, err := openDB(tempPath)
	if err != nil {
		return RebuildResult{}, err
	}
	if err := ApplySchema(db); err != nil {
		_ = db.Close()
		_ = os.Remove(tempPath)
		return RebuildResult{}, err
	}
	if err := insertDocs(db, docs, s.KBID); err != nil {
		_ = db.Close()
		_ = os.Remove(tempPath)
		return RebuildResult{}, err
	}
	if err := quickCheckFile(tempPath); err != nil {
		_ = db.Close()
		_ = os.Remove(tempPath)
		return RebuildResult{}, err
	}
	// The published index is only ever read by searches and is replaced
	// wholesale by each rebuild, so it gains nothing from WAL. Finalize it as a
	// standalone database: switching to DELETE journal mode checkpoints the
	// write-ahead log and drops the -wal/-shm sidecars, so readers never need
	// shared-memory files and publication cannot race with a reader's WAL state.
	if _, err := db.Exec(`PRAGMA journal_mode=DELETE`); err != nil {
		_ = db.Close()
		_ = os.Remove(tempPath)
		return RebuildResult{}, apperr.Internal("finalize index database", err)
	}
	_ = db.Close()

	if err := os.MkdirAll(filepath.Dir(s.IndexPath), 0o755); err != nil {
		return RebuildResult{}, err
	}
	if err := publishIndex(tempPath, s.IndexPath); err != nil {
		_ = os.Remove(tempPath)
		return RebuildResult{}, err
	}
	return RebuildResult{
		KBID:         s.KBID,
		NotesSeen:    len(docs),
		NotesIndexed: len(docs),
		Status:       "ok",
	}, nil
}

func tempIndexPath(path string) string {
	return strings.TrimSuffix(path, ".sqlite") + ".new.sqlite"
}

// publishIndex atomically replaces the published index with the rebuilt
// database at tempPath. The live database file is never removed before its
// replacement is in place: stale WAL sidecars are dropped first, then the
// rebuilt database is renamed over the old one in a single atomic rename, so
// readers always observe a complete old or new index.
func publishIndex(tempPath, indexPath string) error {
	for _, sidecar := range []string{indexPath + "-wal", indexPath + "-shm"} {
		if err := os.Remove(sidecar); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	if err := os.Rename(tempPath, indexPath); err != nil {
		return err
	}
	return mnemonicfs.SyncDir(filepath.Dir(indexPath))
}

func insertDocs(db *sql.DB, docs []NoteDoc, kbid string) error {
	_, _, seenNorm, err := validateDocs(docs)
	if err != nil {
		return err
	}
	aliasMap := buildAliasMap(docs)
	tx, err := db.Begin()
	if err != nil {
		return apperr.Internal("begin index transaction", err)
	}
	defer func() { _ = tx.Rollback() }()
	for _, doc := range docs {
		if err := insertNoteDoc(tx, doc, kbid); err != nil {
			return apperr.Internal("insert note "+doc.NoteID+" into index", err)
		}
	}
	for _, doc := range docs {
		if err := insertDocLinks(tx, doc, docs, seenNorm, aliasMap); err != nil {
			return apperr.Internal("insert links of note "+doc.NoteID+" into index", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return apperr.Internal("commit index transaction", err)
	}
	return nil
}

func validateDocs(docs []NoteDoc) (seenNoteIDs, seenSlugs map[string]struct{}, seenNorm map[string]int, err error) {
	seenNoteIDs = make(map[string]struct{})
	seenSlugs = make(map[string]struct{})
	seenNorm = make(map[string]int)
	for _, doc := range docs {
		if _, ok := seenNoteIDs[doc.NoteID]; ok {
			return nil, nil, nil, fmt.Errorf("duplicate note_id %s", doc.NoteID)
		}
		seenNoteIDs[doc.NoteID] = struct{}{}
		if _, ok := seenSlugs[doc.Slug]; ok {
			return nil, nil, nil, fmt.Errorf("duplicate slug %s", doc.Slug)
		}
		seenSlugs[doc.Slug] = struct{}{}
		seenNorm[normalizeTitleSlug(doc.Title)]++
	}
	return
}

func insertNoteDoc(tx *sql.Tx, doc NoteDoc, kbid string) error {
	if _, err := tx.Exec(`INSERT INTO notes(note_id, project_id, slug, rel_path, title, content_hash, summary, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		doc.NoteID, kbid, doc.Slug, doc.RelPath, doc.Title, doc.ContentHash, doc.Summary, doc.CreatedAt, doc.UpdatedAt); err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO notes_fts(rowid, note_id, title, summary, tags, aliases, body) VALUES ((SELECT rowid FROM notes WHERE note_id = ?), ?, ?, ?, ?, ?, ?)`,
		doc.NoteID, doc.NoteID, doc.Title, doc.Summary, strings.Join(tagValues(doc), " "), strings.Join(doc.Aliases, " "), doc.SearchText); err != nil {
		return err
	}
	return insertNoteDetails(tx, doc)
}

func tagValues(doc NoteDoc) []string {
	values := make([]string, 0, len(doc.Tags))
	for _, tag := range doc.Tags {
		if tag.Value != "" {
			values = append(values, tag.Value)
		}
	}
	return values
}

func insertNoteDetails(tx *sql.Tx, doc NoteDoc) error {
	for _, tag := range doc.Tags {
		if tag.Value == "" {
			continue
		}
		if _, err := tx.Exec(`INSERT OR IGNORE INTO note_tags(note_id, tag) VALUES (?, ?)`, doc.NoteID, tag.Source+":"+tag.Value); err != nil {
			return err
		}
	}
	for _, alias := range doc.Aliases {
		if alias == "" {
			continue
		}
		if _, err := tx.Exec(`INSERT OR IGNORE INTO note_aliases(note_id, alias) VALUES (?, ?)`, doc.NoteID, alias); err != nil {
			return err
		}
	}
	for _, ob := range doc.Observations {
		if _, err := tx.Exec(`INSERT OR IGNORE INTO observations(observation_id, note_id, kind, value) VALUES (?, ?, ?, ?)`,
			markdownstore.HashBytes([]byte(doc.NoteID+ob.Content)), doc.NoteID, ob.Category, ob.Content); err != nil {
			return err
		}
	}
	return nil
}

func buildAliasMap(docs []NoteDoc) map[string]struct {
	noteID string
	count  int
} {
	m := make(map[string]struct {
		noteID string
		count  int
	})
	for _, doc := range docs {
		for _, alias := range doc.Aliases {
			if alias == "" {
				continue
			}
			entry := m[alias]
			entry.noteID = doc.NoteID
			entry.count++
			m[alias] = entry
		}
	}
	return m
}

func insertDocLinks(tx *sql.Tx, doc NoteDoc, docs []NoteDoc, seenNorm map[string]int, aliasMap map[string]struct {
	noteID string
	count  int
}) error {
	for _, link := range doc.Links {
		toID := sql.NullString{}
		isResolved := 0
		isAmbiguous := 0
		if resolved, resolvedOk, ambiguous := resolveLinkTarget(docs, seenNorm, aliasMap, link.RawTarget); resolvedOk {
			toID.Valid = true
			toID.String = resolved
			isResolved = 1
		} else if ambiguous {
			isAmbiguous = 1
		}
		if _, err := tx.Exec(`INSERT OR IGNORE INTO links(link_id, note_id, to_note_id, target, label, link_style, source_kind, relation_type, is_resolved, is_ambiguous, source_line) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			markdownstore.HashBytes([]byte(doc.NoteID+link.RawTarget+link.SourceKind+link.RelationType+strconv.Itoa(link.Line))),
			doc.NoteID, toID, link.RawTarget, link.Label, link.LinkStyle, link.SourceKind, link.RelationType, isResolved, isAmbiguous, link.Line); err != nil {
			return err
		}
	}
	return nil
}

func resolveLinkTarget(docs []NoteDoc, norms map[string]int, aliasMap map[string]struct {
	noteID string
	count  int
}, target string) (noteID string, resolved bool, ambiguous bool) {
	for _, doc := range docs {
		if doc.NoteID == target || doc.Slug == target || doc.RelPath == target || doc.Title == target {
			return doc.NoteID, true, false
		}
	}
	if entry, ok := aliasMap[target]; ok {
		if entry.count == 1 {
			return entry.noteID, true, false
		}
		return "", false, true
	}
	norm := normalizeTitleSlug(target)
	if norms[norm] > 1 {
		return "", false, true
	}
	if norms[norm] == 1 {
		for _, doc := range docs {
			if n := normalizeTitleSlug(doc.Title); n == norm {
				return doc.NoteID, true, false
			}
		}
	}
	return "", false, false
}

func quickCheckFile(path string) error {
	if strings.TrimSpace(path) == "" {
		return errors.New("path is required")
	}

	db, err := sql.Open(sqliteDriverName, path)
	if err != nil {
		return apperr.Corrupted("index database is corrupted", err)
	}
	defer func() { _ = db.Close() }()

	if err := db.Ping(); err != nil {
		return classifyCorruption(err)
	}

	var result string
	if err := db.QueryRow(`PRAGMA quick_check`).Scan(&result); err != nil {
		return classifyCorruption(err)
	}
	if result != "ok" {
		return apperr.Corrupted("index database is corrupted", fmt.Errorf("quick_check = %s", result))
	}
	return nil
}
