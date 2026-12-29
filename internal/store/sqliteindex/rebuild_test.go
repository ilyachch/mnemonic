package sqliteindex

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/ilyachch/mnemonic/internal/store/markdownstore"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHashBytes(t *testing.T) {
	got := markdownstore.HashBytes([]byte("hello"))
	require.NotEmpty(t, got)
	assert.True(t, len(got) > 7, "expected sha256: prefix and hex")
	assert.True(t, got[:7] == "sha256:", "expected sha256: prefix, got %q", got[:7])

	// Deterministic
	got2 := markdownstore.HashBytes([]byte("hello"))
	assert.Equal(t, got, got2)

	// Different inputs produce different hashes
	got3 := markdownstore.HashBytes([]byte("world"))
	assert.NotEqual(t, got, got3)
}

func TestResolveLinkTarget_NotFound(t *testing.T) {
	aliasMap := make(map[string]struct {
		noteID string
		count  int
	})
	target, ok, ambiguous := resolveLinkTarget(nil, nil, aliasMap, "nonexistent")
	assert.False(t, ok)
	assert.False(t, ambiguous)
	assert.Empty(t, target)
}

func TestRebuildPopulatesTimestampsAndCreatedSinceSearchWorks(t *testing.T) {
	root := t.TempDir()
	stateDir := t.TempDir()
	indexPath := filepath.Join(stateDir, "index.sqlite")

	// Write a minimal-frontmatter note whose creation/update times must be
	// derived from the filesystem.
	notePath := filepath.Join(root, "recent.md")
	require.NoError(t, os.WriteFile(notePath, []byte("---\n"+
		"mnemonic_note_id: 550e8400-e29b-41d4-a716-446655440070\n"+
		"---\n"+
		"# Recent Note\n"+
		"Body content for the recent note.\n"), 0o644))

	// Set the file mtime to 1 minute ago so created_since "1h" matches.
	recent := time.Now().UTC().Add(-1 * time.Minute)
	require.NoError(t, os.Chtimes(notePath, recent, recent))

	store := Store{RootDir: root, StateDir: stateDir, IndexPath: indexPath, KBID: "test-kb"}

	result, err := store.Rebuild()
	require.NoError(t, err)
	require.Equal(t, "ok", result.Status)
	require.Equal(t, 1, result.NotesIndexed)

	// Verify the notes table has non-zero timestamps derived from the file.
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(indexPath)+"?mode=ro")
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	var createdAt, updatedAt int64
	require.NoError(t, db.QueryRow(`SELECT created_at, updated_at FROM notes WHERE note_id = ?`,
		"550e8400-e29b-41d4-a716-446655440070").Scan(&createdAt, &updatedAt))
	assert.Greater(t, createdAt, int64(0), "created_at must be populated")
	assert.Greater(t, updatedAt, int64(0), "updated_at must be populated")

	// Search with created_since "1h" — the note was created ~1 minute ago so
	// it must be found.
	hits, err := store.SearchAdvanced(db, SearchOptions{
		Queries:      []string{"recent"},
		CreatedSince: "1h",
		Limit:        10,
	}, time.Now().UTC())
	require.NoError(t, err)
	require.Len(t, hits, 1)
	assert.Equal(t, "recent-note", hits[0].Slug)
	assert.Equal(t, "Recent Note", hits[0].Title)
}

func testNoteDoc(id, slug, title, relPath string) NoteDoc {
	return NoteDoc{
		NoteID:      id,
		Slug:        slug,
		Title:       title,
		RelPath:     relPath,
		ContentHash: "sha256:testhash",
		CreatedAt:   1000,
		UpdatedAt:   2000,
		SearchText:  title,
	}
}

func TestInsertDocsPropagatesSQLErrorAndRollsBack(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "index.sqlite")
	db, err := openDB(dbPath)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	require.NoError(t, ApplySchema(db))

	// Simulate an unexpected SQL failure in a dependent table.
	_, err = db.Exec(`DROP TABLE note_tags`)
	require.NoError(t, err)

	doc := testNoteDoc("note-1", "note-one", "Note One", "note-one.md")
	doc.Tags = []tagRow{{Source: "inline", Value: "work"}}
	err = insertDocs(db, []NoteDoc{doc}, "kb-1")
	require.Error(t, err, "insertDocs must propagate SQL errors from dependent tables")

	var notes int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM notes`).Scan(&notes))
	assert.Zero(t, notes, "a failed population must roll back every insert")
}

func TestInsertDocsIgnoresExpectedDuplicates(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "index.sqlite")
	db, err := openDB(dbPath)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	require.NoError(t, ApplySchema(db))

	doc := testNoteDoc("note-1", "note-one", "Note One", "note-one.md")
	doc.Tags = []tagRow{{Source: "inline", Value: "work"}, {Source: "inline", Value: "work"}}
	doc.Aliases = []string{"dup-alias", "dup-alias"}
	doc.Observations = []observationRow{
		{Category: "idea", Content: "same content"},
		{Category: "idea", Content: "same content"},
	}
	doc.Links = []linkRow{
		{RawTarget: "other", SourceKind: "wiki", Line: 3},
		{RawTarget: "other", SourceKind: "wiki", Line: 3},
	}

	require.NoError(t, insertDocs(db, []NoteDoc{doc}, "kb-1"), "expected duplicates must not fail the population")

	counts := map[string]int{}
	for _, table := range []string{"notes", "notes_fts", "note_tags", "note_aliases", "observations", "links"} {
		var n int
		require.NoError(t, db.QueryRow("SELECT COUNT(*) FROM "+table).Scan(&n))
		counts[table] = n
	}
	assert.Equal(t, map[string]int{
		"notes": 1, "notes_fts": 1, "note_tags": 1, "note_aliases": 1, "observations": 1, "links": 1,
	}, counts)
}

func TestRebuildPublicationFailurePreservesExistingIndex(t *testing.T) {
	root := t.TempDir()
	stateDir := t.TempDir()
	indexPath := filepath.Join(stateDir, "index.sqlite")
	store := Store{RootDir: root, StateDir: stateDir, IndexPath: indexPath, KBID: "test-kb"}

	require.NoError(t, os.WriteFile(filepath.Join(root, "first.md"), []byte("---\nmnemonic_note_id: 550e8400-e29b-41d4-a716-4466554400a1\n---\n# First\n"), 0o644))
	result, err := store.Rebuild()
	require.NoError(t, err)
	require.Equal(t, 1, result.NotesIndexed)

	// A second note carrying the same identity makes the next rebuild fail
	// before the existing index is touched.
	require.NoError(t, os.WriteFile(filepath.Join(root, "second.md"), []byte("---\nmnemonic_note_id: 550e8400-e29b-41d4-a716-4466554400a1\n---\n# Second\n"), 0o644))
	_, err = store.Rebuild()
	require.Error(t, err)

	// The previous index must still be intact and queryable.
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(indexPath)+"?mode=ro")
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	var title string
	require.NoError(t, db.QueryRow(`SELECT title FROM notes WHERE note_id = ?`, "550e8400-e29b-41d4-a716-4466554400a1").Scan(&title))
	assert.Equal(t, "First", title)
}

func TestRebuildPublicationFailureKeepsOldIndexUsable(t *testing.T) {
	root := t.TempDir()
	stateDir := t.TempDir()
	indexPath := filepath.Join(stateDir, "index.sqlite")
	store := Store{RootDir: root, StateDir: stateDir, IndexPath: indexPath, KBID: "test-kb"}

	require.NoError(t, os.WriteFile(filepath.Join(root, "first.md"), []byte("---\nmnemonic_note_id: 550e8400-e29b-41d4-a716-4466554400b1\n---\n# First\n"), 0o644))
	_, err := store.Rebuild()
	require.NoError(t, err)

	// Block the WAL sidecar path with a non-empty directory so removing it
	// during publication fails with ENOTEMPTY.
	walPath := indexPath + "-wal"
	require.NoError(t, os.MkdirAll(walPath, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(walPath, "blocker"), []byte("x"), 0o644))

	require.NoError(t, os.WriteFile(filepath.Join(root, "second.md"), []byte("---\nmnemonic_note_id: 550e8400-e29b-41d4-a716-4466554400b2\n---\n# Second\n"), 0o644))
	_, err = store.Rebuild()
	require.Error(t, err, "publication must fail when sidecar cleanup fails")

	// No stale temporary database may be left behind.
	_, err = os.Stat(filepath.Join(stateDir, "index.new.sqlite"))
	assert.True(t, os.IsNotExist(err), "failed rebuild must clean up its temp database")

	// The previously published index must still be intact and queryable.
	require.NoError(t, os.RemoveAll(walPath))
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(indexPath)+"?mode=ro")
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	var title string
	require.NoError(t, db.QueryRow(`SELECT title FROM notes WHERE note_id = ?`, "550e8400-e29b-41d4-a716-4466554400b1").Scan(&title))
	assert.Equal(t, "First", title)
}

func TestPublishedIndexIsStandaloneWithoutWALSidecars(t *testing.T) {
	root := t.TempDir()
	stateDir := t.TempDir()
	indexPath := filepath.Join(stateDir, "index.sqlite")
	store := Store{RootDir: root, StateDir: stateDir, IndexPath: indexPath, KBID: "test-kb"}
	require.NoError(t, os.WriteFile(filepath.Join(root, "a.md"), []byte("---\nmnemonic_note_id: 550e8400-e29b-41d4-a716-446655440001\n---\n# A\n"), 0o644))
	_, err := store.Rebuild()
	require.NoError(t, err)

	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		_, err := os.Stat(indexPath + suffix)
		assert.True(t, os.IsNotExist(err), "published index must not keep %s sidecar", suffix)
	}
}

func TestRebuildPublicationKeepsConcurrentReadersServed(t *testing.T) {
	root := t.TempDir()
	stateDir := t.TempDir()
	indexPath := filepath.Join(stateDir, "index.sqlite")
	store := Store{RootDir: root, StateDir: stateDir, IndexPath: indexPath, KBID: "test-kb"}

	notePath := filepath.Join(root, "note.md")
	require.NoError(t, os.WriteFile(notePath, []byte("---\nmnemonic_note_id: 550e8400-e29b-41d4-a716-4466554400c1\n---\n# Version One\n"), 0o644))
	_, err := store.Rebuild()
	require.NoError(t, err)

	const readers = 4
	const rounds = 10
	var wg sync.WaitGroup
	failures := make(chan string, readers+rounds)
	stop := make(chan struct{})

	for i := 0; i < readers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				db, err := store.OpenReadonly()
				if err != nil {
					failures <- "open: " + err.Error()
					return
				}
				var count int
				err = db.QueryRow(`SELECT COUNT(*) FROM notes`).Scan(&count)
				closeErr := db.Close()
				if err != nil {
					failures <- "query: " + err.Error()
					return
				}
				if closeErr != nil {
					failures <- "close: " + closeErr.Error()
					return
				}
				if count < 1 {
					failures <- fmt.Sprintf("index reported %d notes", count)
					return
				}
			}
		}()
	}

	for i := 0; i < rounds; i++ {
		body := fmt.Sprintf("---\nmnemonic_note_id: 550e8400-e29b-41d4-a716-4466554400c1\n---\n# Version %d\n", i+2)
		require.NoError(t, os.WriteFile(notePath, []byte(body), 0o644))
		_, err := store.Rebuild()
		require.NoError(t, err)
	}
	close(stop)
	wg.Wait()
	close(failures)

	var msgs []string
	for m := range failures {
		msgs = append(msgs, m)
	}
	assert.Empty(t, msgs, "concurrent readers must never observe a missing or mixed index")
}

func TestRebuildPopulatesTimestampsFromLegacyFrontmatter(t *testing.T) {
	root := t.TempDir()
	stateDir := t.TempDir()
	indexPath := filepath.Join(stateDir, "index.sqlite")

	// A legacy note that still carries explicit YAML timestamps.
	notePath := filepath.Join(root, "legacy.md")
	require.NoError(t, os.WriteFile(notePath, []byte("---\n"+
		"mnemonic_note_id: 550e8400-e29b-41d4-a716-446655440071\n"+
		"title: Legacy Note\n"+
		"slug: legacy-note\n"+
		"created_at: 1741737600\n"+
		"updated_at: 1741824000\n"+
		"---\n"+
		"# Legacy Note\n"), 0o644))

	store := Store{RootDir: root, StateDir: stateDir, IndexPath: indexPath, KBID: "test-kb"}
	_, err := store.Rebuild()
	require.NoError(t, err)

	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(indexPath)+"?mode=ro")
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	var createdAt, updatedAt int64
	require.NoError(t, db.QueryRow(`SELECT created_at, updated_at FROM notes WHERE slug = ?`,
		"legacy-note").Scan(&createdAt, &updatedAt))
	assert.Equal(t, int64(1741737600), createdAt, "created_at should come from YAML frontmatter")
	assert.Equal(t, int64(1741824000), updatedAt, "updated_at should come from YAML frontmatter")
}
