package markdownstore

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"testing"
	"time"

	"github.com/ilyachch/mnemonic/internal/format/markdown"
	"github.com/ilyachch/mnemonic/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStoreCreateEditAndDelete(t *testing.T) {
	testutil.CleanEnvForTest(t)
	root := t.TempDir()
	stateDir := t.TempDir()
	indexPath := filepath.Join(stateDir, "index.sqlite")
	store := Store{RootDir: root, StateDir: stateDir, IndexPath: indexPath}

	created, err := store.Create(CreateInput{
		Title: "Auth migration",
		Body:  []byte("## Summary\n"),
		Now: func() time.Time {
			return time.Date(2026, time.June, 2, 12, 34, 56, 0, time.UTC)
		},
		UUID: func() string {
			return "550e8400-e29b-41d4-a716-446655440000"
		},
	})
	require.NoError(t, err)
	assert.Equal(t, "auth-migration", created.Slug)
	assert.Equal(t, "auth-migration.md", created.Path)

	db := openSeedIndex(t, indexPath)
	defer func() { _ = db.Close() }()
	seedIndexedNoteFromPath(t, db, filepath.Join(root, created.Path), created.Path)

	edited, err := store.Edit(EditInput{
		Selector: created.Slug,
		Append:   []byte("Next step"),
		Now: func() time.Time {
			return time.Date(2026, time.June, 2, 12, 35, 56, 0, time.UTC)
		},
	})
	require.NoError(t, err)
	assert.NotEqual(t, created.ContentHash, edited.ContentHash)

	edited, err = store.Edit(EditInput{
		Selector: created.Slug,
		Set: map[string]string{
			"summary": "Plan for migrating auth system",
		},
		Now: func() time.Time {
			return time.Date(2026, time.June, 2, 12, 36, 56, 0, time.UTC)
		},
	})
	require.NoError(t, err)

	showSummary, err := store.Show(created.Slug)
	require.NoError(t, err)
	assert.Equal(t, "Plan for migrating auth system", showSummary.Note.Summary)

	summaryData, err := os.ReadFile(filepath.Join(root, "auth-migration.md"))
	require.NoError(t, err)
	assert.Contains(t, string(summaryData), "summary: Plan for migrating auth system\n")

	show, err := store.Show(created.Slug)
	require.NoError(t, err)
	assert.Equal(t, "Auth migration", show.Note.Title)
	assert.Equal(t, "## Summary\nNext step", string(show.Note.Body))
	assert.Equal(t, edited.ContentHash, show.ContentHash)
	data, err := os.ReadFile(filepath.Join(root, "auth-migration.md"))
	require.NoError(t, err)
	assert.Equal(t, data, show.RawMarkdown)
	assert.Equal(t, HashBytes(data), show.ContentHash)

	result, err := store.Delete(DeleteInput{
		Selector: created.Slug,
		Now: func() time.Time {
			return time.Date(2026, time.June, 2, 15, 4, 5, 0, time.UTC)
		},
	})
	require.NoError(t, err)
	assert.Equal(t, "trash", result.Mode)
	assert.NotEmpty(t, result.TrashPath)

	_, err = os.Stat(filepath.Join(root, "auth-migration.md"))
	assert.True(t, os.IsNotExist(err))
}

// staleIdentityFixture sets up a store whose index still points at a note
// that has been replaced on disk by a different note (a different UUID).
// It returns the store, the note path, and the impostor content now on disk.
func staleIdentityFixture(t *testing.T) (Store, string, []byte) {
	t.Helper()
	testutil.CleanEnvForTest(t)

	const staleNoteID = "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa"
	const impostorNoteID = "bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb"

	root := t.TempDir()
	stateDir := t.TempDir()
	indexPath := filepath.Join(stateDir, "index.sqlite")
	store := Store{RootDir: root, StateDir: stateDir, IndexPath: indexPath}

	db := openSeedIndex(t, indexPath)
	seedIndexedNote(t, db, markdown.Note{
		MnemonicNoteID: staleNoteID,
		Title:          "Stale Note",
		Slug:           "stale-note",
	}, "note.md")
	_ = db.Close()

	impostor := []byte("---\n" +
		"mnemonic_note_id: " + impostorNoteID + "\n" +
		"slug: impostor-note\n" +
		"title: Impostor Note\n" +
		"---\n" +
		"# Impostor Note\n")
	require.NoError(t, os.WriteFile(filepath.Join(root, "note.md"), impostor, 0o644))

	return store, filepath.Join(root, "note.md"), impostor
}

func TestStoreEditRejectsReplacedNoteIdentity(t *testing.T) {
	store, notePath, impostor := staleIdentityFixture(t)

	_, err := store.Edit(EditInput{
		Selector: "stale-note",
		Append:   []byte("should not apply"),
		Now:      noteTime,
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "reindex", "error must explain how to recover")

	data, rerr := os.ReadFile(notePath)
	require.NoError(t, rerr)
	assert.Equal(t, string(impostor), string(data), "the replacement file must remain untouched")
}

func TestStoreTrashDeleteRejectsReplacedNoteIdentity(t *testing.T) {
	store, notePath, impostor := staleIdentityFixture(t)

	_, err := store.Delete(DeleteInput{
		Selector: "stale-note",
		Now:      noteTime,
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "reindex")

	data, rerr := os.ReadFile(notePath)
	require.NoError(t, rerr)
	assert.Equal(t, string(impostor), string(data), "the replacement file must remain untouched")
}

func TestStoreHardDeleteRejectsReplacedNoteIdentity(t *testing.T) {
	store, notePath, impostor := staleIdentityFixture(t)

	_, err := store.Delete(DeleteInput{
		Selector: "stale-note",
		Hard:     true,
		Yes:      true,
		Now:      noteTime,
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "reindex")

	data, rerr := os.ReadFile(notePath)
	require.NoError(t, rerr)
	assert.Equal(t, string(impostor), string(data), "the replacement file must remain untouched")
}

func TestStoreDeleteIfMatchRejectsHashChangedAfterRead(t *testing.T) {
	testutil.CleanEnvForTest(t)
	root := t.TempDir()
	stateDir := t.TempDir()
	indexPath := filepath.Join(stateDir, "index.sqlite")
	store := Store{RootDir: root, StateDir: stateDir, IndexPath: indexPath}

	created, err := store.Create(CreateInput{
		Title: "Guarded note",
		Body:  []byte("## Summary\n"),
		Now:   noteTime,
		UUID:  func() string { return "550e8400-e29b-41d4-a716-446655440060" },
	})
	require.NoError(t, err)

	db := openSeedIndex(t, indexPath)
	seedIndexedNoteFromPath(t, db, filepath.Join(root, created.Path), created.Path)
	_ = db.Close()

	// The caller reads the hash, then an edit lands before the delete request
	// reaches the store: the confirmed hash is now stale.
	edited, err := store.Edit(EditInput{
		Selector: created.Slug,
		Append:   []byte("Changed after read"),
		Now:      func() time.Time { return noteTime().Add(time.Minute) },
	})
	require.NoError(t, err)
	require.NotEqual(t, created.ContentHash, edited.ContentHash)

	notePath := filepath.Join(root, created.Path)

	t.Run("stale hash blocks trash deletion", func(t *testing.T) {
		_, err := store.Delete(DeleteInput{
			Selector: created.Slug,
			IfMatch:  created.ContentHash,
			Now:      noteTime,
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "hash mismatch")
		_, statErr := os.Stat(notePath)
		require.NoError(t, statErr, "the note must remain on disk")
	})

	t.Run("stale hash blocks hard deletion", func(t *testing.T) {
		_, err := store.Delete(DeleteInput{
			Selector: created.Slug,
			IfMatch:  created.ContentHash,
			Hard:     true,
			Yes:      true,
			Now:      noteTime,
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "hash mismatch")
		_, statErr := os.Stat(notePath)
		require.NoError(t, statErr, "the note must remain on disk")
	})

	t.Run("matching hash deletes", func(t *testing.T) {
		result, err := store.Delete(DeleteInput{
			Selector: created.Slug,
			IfMatch:  edited.ContentHash,
			Now:      noteTime,
		})
		require.NoError(t, err)
		assert.Equal(t, "trash", result.Mode)
		_, statErr := os.Stat(notePath)
		assert.True(t, os.IsNotExist(statErr))
	})
}

func TestMoveNoteToTrashMovesNoteAndPreservesContent(t *testing.T) {
	testutil.CleanEnvForTest(t)
	dir := t.TempDir()
	absPath := filepath.Join(dir, "note.md")
	trashPath := filepath.Join(dir, ".trash", "note.deleted-20260602T120000Z.md")
	require.NoError(t, os.MkdirAll(filepath.Dir(trashPath), 0o755))

	content := []byte("# Important note\n")
	require.NoError(t, os.WriteFile(absPath, content, 0o644))

	require.NoError(t, moveNoteToTrash(absPath, trashPath))

	_, err := os.Stat(absPath)
	require.True(t, os.IsNotExist(err), "the original must be removed")
	got, err := os.ReadFile(trashPath)
	require.NoError(t, err)
	assert.Equal(t, string(content), string(got), "the trashed note must keep its content")
}

func TestMoveNoteToTrashRefusesToOverwriteExistingEntry(t *testing.T) {
	testutil.CleanEnvForTest(t)
	dir := t.TempDir()
	absPath := filepath.Join(dir, "note.md")
	trashPath := filepath.Join(dir, "note.deleted-20260602T120000Z.md")

	require.NoError(t, os.WriteFile(absPath, []byte("new note\n"), 0o644))
	existing := []byte("pre-existing trash entry\n")
	require.NoError(t, os.WriteFile(trashPath, existing, 0o644))

	err := moveNoteToTrash(absPath, trashPath)
	require.Error(t, err, "must not overwrite an existing trash entry")

	got, readErr := os.ReadFile(trashPath)
	require.NoError(t, readErr)
	assert.Equal(t, string(existing), string(got), "the existing trash entry must be untouched")

	_, statErr := os.Stat(absPath)
	require.NoError(t, statErr, "the original note must remain after a failed move")
}

func TestDurableCopyFileCopiesContent(t *testing.T) {
	testutil.CleanEnvForTest(t)
	dir := t.TempDir()
	src := filepath.Join(dir, "src.md")
	dst := filepath.Join(dir, "dst.md")
	content := []byte("payload\n")
	require.NoError(t, os.WriteFile(src, content, 0o644))

	require.NoError(t, durableCopyFile(src, dst))

	got, err := os.ReadFile(dst)
	require.NoError(t, err)
	assert.Equal(t, string(content), string(got))

	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	assert.Len(t, entries, 2, "no temp files may be left behind")
}

func TestDurableCopyFileLeavesSourceIntactWhenDestinationExists(t *testing.T) {
	testutil.CleanEnvForTest(t)
	dir := t.TempDir()
	src := filepath.Join(dir, "src.md")
	dst := filepath.Join(dir, "dst.md")
	require.NoError(t, os.WriteFile(src, []byte("source\n"), 0o644))
	existing := []byte("existing destination\n")
	require.NoError(t, os.WriteFile(dst, existing, 0o644))

	err := durableCopyFile(src, dst)
	require.Error(t, err)

	got, readErr := os.ReadFile(dst)
	require.NoError(t, readErr)
	assert.Equal(t, string(existing), string(got), "the destination must not be overwritten")

	srcGot, srcErr := os.ReadFile(src)
	require.NoError(t, srcErr)
	assert.Equal(t, "source\n", string(srcGot), "the source must remain untouched")

	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	assert.Len(t, entries, 2, "no temp files may be left behind")
}

func TestStoreTrashDeletePreservesContentForRecovery(t *testing.T) {
	testutil.CleanEnvForTest(t)
	root := t.TempDir()
	stateDir := t.TempDir()
	indexPath := filepath.Join(stateDir, "index.sqlite")
	store := Store{RootDir: root, StateDir: stateDir, IndexPath: indexPath}

	created, err := store.Create(CreateInput{
		Title: "Recoverable note",
		Body:  []byte("## Summary\n"),
		Now:   noteTime,
		UUID:  func() string { return "550e8400-e29b-41d4-a716-446655440062" },
	})
	require.NoError(t, err)

	db := openSeedIndex(t, indexPath)
	seedIndexedNoteFromPath(t, db, filepath.Join(root, created.Path), created.Path)
	_ = db.Close()

	original, err := os.ReadFile(filepath.Join(root, created.Path))
	require.NoError(t, err)

	result, err := store.Delete(DeleteInput{
		Selector: created.Slug,
		Now:      noteTime,
	})
	require.NoError(t, err)
	require.Equal(t, "trash", result.Mode)

	_, statErr := os.Stat(filepath.Join(root, created.Path))
	require.True(t, os.IsNotExist(statErr), "the original must be removed")

	trashed, err := os.ReadFile(result.TrashPath)
	require.NoError(t, err)
	assert.Equal(t, string(original), string(trashed), "the note must be recoverable from trash")
}

func TestStoreResolveSelectorPrecedenceFromIndex(t *testing.T) {
	testutil.CleanEnvForTest(t)
	indexPath := filepath.Join(t.TempDir(), "index.sqlite")
	store := Store{IndexPath: indexPath}
	db := openSeedIndex(t, indexPath)
	defer func() { _ = db.Close() }()

	seedIndexedNote(t, db, markdown.Note{
		MnemonicNoteID: "11111111-1111-1111-1111-111111111111",
		Title:          "UUID Note",
		Slug:           "uuid-note",
	}, "uuid.md")
	seedIndexedNote(t, db, markdown.Note{
		MnemonicNoteID: "22222222-2222-2222-2222-222222222222",
		Title:          "Slug Note",
		Slug:           "slug-note",
	}, "slug.md")
	seedIndexedNote(t, db, markdown.Note{
		MnemonicNoteID: "33333333-3333-3333-3333-333333333333",
		Title:          "Path Note",
		Slug:           "path-note",
	}, filepath.ToSlash(filepath.Join("folder", "path.md")))
	seedIndexedNote(t, db, markdown.Note{
		MnemonicNoteID: "44444444-4444-4444-4444-444444444444",
		Title:          "Exact Title",
		Slug:           "exact-title-slug",
	}, "title.md")
	seedIndexedNote(t, db, markdown.Note{
		MnemonicNoteID: "55555555-5555-5555-5555-555555555555",
		Title:          "Normalized Title",
		Slug:           "custom-slug",
	}, "normalized.md")

	cases := []struct {
		name     string
		selector string
		wantPath string
	}{
		{name: "uuid", selector: "11111111-1111-1111-1111-111111111111", wantPath: "uuid.md"},
		{name: "slug", selector: "slug-note", wantPath: "slug.md"},
		{name: "path", selector: filepath.Join("folder", "path.md"), wantPath: filepath.ToSlash(filepath.Join("folder", "path.md"))},
		{name: "title", selector: "Exact Title", wantPath: "title.md"},
		{name: "windows path", selector: `folder\path.md`, wantPath: "folder/path.md"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := store.Resolve(tc.selector)
			require.NoError(t, err)
			assert.Equal(t, tc.wantPath, got.Path)
		})
	}
}

func TestStoreResolveMissingIndex(t *testing.T) {
	testutil.CleanEnvForTest(t)
	store := Store{IndexPath: filepath.Join(t.TempDir(), "missing.sqlite")}

	_, err := store.Resolve("slug-note")
	require.EqualError(t, err, "index missing; run `mnemonic project reindex` before resolving")
}

func TestStoreResolveNotFoundAndAmbiguous(t *testing.T) {
	testutil.CleanEnvForTest(t)
	indexPath := filepath.Join(t.TempDir(), "index.sqlite")
	store := Store{IndexPath: indexPath}
	db := openSeedIndex(t, indexPath)
	defer func() { _ = db.Close() }()

	seedIndexedNote(t, db, markdown.Note{
		MnemonicNoteID: "66666666-6666-6666-6666-666666666666",
		Title:          "Shared Title",
		Slug:           "shared-one",
	}, "shared-one.md")
	seedIndexedNote(t, db, markdown.Note{
		MnemonicNoteID: "77777777-7777-7777-7777-777777777777",
		Title:          "Shared Title",
		Slug:           "shared-two",
	}, "shared-two.md")

	_, err := store.Resolve("missing")
	require.EqualError(t, err, `note "missing" not found`)

	_, err = store.Resolve("Shared Title")
	require.EqualError(t, err, `note selector "Shared Title" matches multiple notes`)
}

func TestStoreListAndWalkIgnoreTrash(t *testing.T) {
	testutil.CleanEnvForTest(t)
	root := t.TempDir()
	store := Store{RootDir: root, StateDir: t.TempDir()}

	note := markdown.Note{
		MnemonicNoteID: "550e8400-e29b-41d4-a716-446655440000",
		Title:          "Auth Migration",
		Slug:           "auth-migration",
		Body:           []byte("# Heading\n"),
	}
	rendered, err := markdown.RenderNote(note)
	require.NoError(t, err)

	writeTestFile(t, filepath.Join(root, "projects", "auth.md"), rendered)
	writeTestFile(t, filepath.Join(root, ".trash", "projects", "deleted.md"), rendered)

	paths, err := store.Walk()
	require.NoError(t, err)
	sort.Strings(paths)
	assert.Equal(t, []string{"projects/auth.md"}, paths)

	got, err := store.List()
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, "projects/auth.md", got[0].Path)
	assert.Equal(t, HashBytes(rendered), got[0].ContentHash)
}

func TestStoreListPreservesPathOrder(t *testing.T) {
	testutil.CleanEnvForTest(t)
	root := t.TempDir()
	store := Store{RootDir: root, StateDir: t.TempDir()}

	noteA := renderedListTestNote(t, "a-id", "Alpha", "alpha", noteTime())
	noteB := renderedListTestNote(t, "b-id", "Bravo", "bravo", noteTime())
	writeTestFile(t, filepath.Join(root, "b.md"), noteB)
	writeTestFile(t, filepath.Join(root, "a.md"), noteA)

	got, err := store.List()
	require.NoError(t, err)
	require.Len(t, got, 2)
	assert.Equal(t, []string{"a.md", "b.md"}, []string{got[0].Path, got[1].Path})
}

func TestStoreListReturnsParseError(t *testing.T) {
	testutil.CleanEnvForTest(t)
	root := t.TempDir()
	store := Store{RootDir: root, StateDir: t.TempDir()}

	writeTestFile(t, filepath.Join(root, "good.md"), renderedListTestNote(t, "good-id", "Good", "good", noteTime()))
	writeTestFile(t, filepath.Join(root, "bad.md"), []byte("---\nslug: broken\n"))

	_, err := store.List()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "bad.md")
}

func renderedListTestNote(t testing.TB, noteID, title, slug string, now time.Time) []byte {
	t.Helper()

	rendered, err := markdown.RenderNote(markdown.Note{
		MnemonicNoteID: noteID,
		Title:          title,
		Slug:           slug,
		Body:           []byte("# " + title + "\n"),
	})
	require.NoError(t, err)
	return rendered
}

var benchmarkListNotes []NoteSummary

func BenchmarkStoreListSequentialVsParallel(b *testing.B) {
	for _, size := range []int{100, 1000, 10000} {
		b.Run(strconv.Itoa(size), func(b *testing.B) {
			b.StopTimer()
			root := b.TempDir()
			store := Store{RootDir: root, StateDir: b.TempDir()}
			seedListBenchmarkVault(b, root, size)
			b.StartTimer()

			b.Run("sequential", func(b *testing.B) {
				b.ReportAllocs()
				b.ResetTimer()
				for i := 0; i < b.N; i++ {
					notes, err := listSequential(store)
					require.NoError(b, err)
					benchmarkListNotes = notes
				}
			})

			b.Run("parallel", func(b *testing.B) {
				b.ReportAllocs()
				b.ResetTimer()
				for i := 0; i < b.N; i++ {
					notes, err := store.List()
					require.NoError(b, err)
					benchmarkListNotes = notes
				}
			})
		})
	}
}

func listSequential(store Store) ([]NoteSummary, error) {
	root := store.rootDir()
	if root == "" {
		return nil, errors.New("root directory is required")
	}

	paths, err := store.Walk()
	if err != nil {
		return nil, err
	}
	sort.Strings(paths)

	notes := make([]NoteSummary, 0, len(paths))
	for _, relPath := range paths {
		absPath := filepath.Join(root, filepath.FromSlash(relPath))
		data, err := os.ReadFile(absPath)
		if err != nil {
			return nil, fmt.Errorf("read note %q: %w", relPath, err)
		}

		note, err := markdown.ParseNote(data)
		if err != nil {
			return nil, fmt.Errorf("parse note %q: %w", relPath, err)
		}
		if note.MnemonicNoteID == "" {
			return nil, fmt.Errorf("note %q is missing mnemonic_note_id", relPath)
		}

		notes = append(notes, NoteSummary{
			NoteID:      note.MnemonicNoteID,
			Slug:        note.EffectiveSlug(),
			Title:       note.Title,
			Path:        relPath,
			UpdatedAt:   noteTime().UTC().Format(time.RFC3339),
			ContentHash: HashBytes(data),
		})
	}

	return notes, nil
}

func seedListBenchmarkVault(b testing.TB, root string, size int) {
	b.Helper()

	now := noteTime()
	for i := 0; i < size; i++ {
		path := filepath.Join(root, fmt.Sprintf("%05d.md", i))
		writeTestFile(b, path, renderedListTestNote(b, fmt.Sprintf("note-%05d", i), fmt.Sprintf("Note %05d", i), fmt.Sprintf("note-%05d", i), now))
	}
}

func noteTime() time.Time {
	return time.Date(2026, time.June, 2, 10, 0, 0, 0, time.UTC)
}

func writeTestFile(t testing.TB, path string, content []byte) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, content, 0o644))
}

func openSeedIndex(t *testing.T, indexPath string) *sql.DB {
	t.Helper()

	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(indexPath)+"?mode=rwc")
	require.NoError(t, err)
	require.NoError(t, db.Ping())
	_, err = db.Exec(`CREATE TABLE IF NOT EXISTS notes (
		note_id TEXT PRIMARY KEY,
		project_id TEXT NOT NULL,
		slug TEXT NOT NULL,
		rel_path TEXT NOT NULL,
		title TEXT NOT NULL,
		content_hash TEXT NOT NULL,
		created_at TEXT NOT NULL,
		updated_at TEXT NOT NULL
	)`)
	require.NoError(t, err)
	return db
}

func seedIndexedNoteFromPath(t *testing.T, db *sql.DB, path, relPath string) {
	t.Helper()

	data, err := os.ReadFile(path)
	require.NoError(t, err)

	note, err := markdown.ParseNote(data)
	require.NoError(t, err)
	seedIndexedNote(t, db, note, filepath.ToSlash(relPath))
}

func seedIndexedNote(t *testing.T, db *sql.DB, note markdown.Note, relPath string) {
	t.Helper()

	_, err := db.Exec(
		`INSERT INTO notes(note_id, project_id, slug, rel_path, title, content_hash, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		note.MnemonicNoteID, "kb-1", note.EffectiveSlug(), relPath, note.Title, "hash-"+note.MnemonicNoteID,
		noteTime().UTC().Format(time.RFC3339), noteTime().UTC().Format(time.RFC3339),
	)
	require.NoError(t, err)
}
