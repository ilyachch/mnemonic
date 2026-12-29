package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	clockpkg "github.com/ilyachch/mnemonic/internal/platform/clock"
	"github.com/stretchr/testify/require"

	"github.com/ilyachch/mnemonic/internal/format/markdown"
	"github.com/ilyachch/mnemonic/internal/testutil"
)

func TestNotesDeleteCommandDryRunShowsTrashPath(t *testing.T) {
	projectRoot := testutil.CleanEnvForTest(t)

	restoreClock := clockpkg.SetClock(testutil.NewClock(
		time.Date(2026, time.June, 2, 12, 34, 56, 0, time.UTC),
		"550e8400-e29b-41d4-a716-446655440000",
	))
	defer restoreClock()

	require.NoError(t, writeLocalProjectFixture(t, projectRoot, "personal"))
	restoreWD := chdirForNotesTest(t, projectRoot)
	defer restoreWD()

	initial := markdown.Note{
		MnemonicNoteID: "550e8400-e29b-41d4-a716-446655440000",
		Title:          "Auth migration",
		Slug:           "auth-migration",
		Body:           []byte("## Summary\n"),
	}
	rendered, err := markdown.RenderNote(initial)
	require.NoError(t, err)
	notePath := filepath.Join(projectRoot, ".mnemonic-memories", "personal", "auth-migration.md")
	require.NoError(t, os.MkdirAll(filepath.Dir(notePath), 0o755))
	require.NoError(t, os.WriteFile(notePath, rendered, 0o644))
	seedLocalProjectIndex(t, projectRoot, "550e8400-e29b-41d4-a716-446655440000",
		seededIndexNote{
			NoteID:      initial.MnemonicNoteID,
			Slug:        initial.Slug,
			Title:       initial.Title,
			RelPath:     "auth-migration.md",
			ContentHash: "seeded-auth-migration",
			CreatedAt:   time.Date(2026, time.June, 2, 12, 34, 56, 0, time.UTC),
			UpdatedAt:   time.Date(2026, time.June, 2, 12, 34, 56, 0, time.UTC),
		},
	)

	result := executeCommand("notes", "delete", "auth-migration", "--project", "personal", "--dry-run", "--json")
	require.NoError(t, result.Err, "stderr: %s", result.Stderr)
	var got struct {
		Mode        string `json:"mode"`
		TrashPath   string `json:"trash_path"`
		IndexStatus string `json:"index_status"`
		IndexError  string `json:"index_error"`
	}
	require.NoError(t, json.Unmarshal([]byte(result.Stdout), &got), "stdout: %s", result.Stdout)
	require.Contains(t, result.Stdout, `"index_status": "skipped"`)
	require.NotContains(t, result.Stdout, `"index_error"`)
	require.Equal(t, "trash", got.Mode)
	require.NotEmpty(t, got.TrashPath)
	require.Equal(t, "skipped", got.IndexStatus)
	require.Empty(t, got.IndexError)
	_, err = os.Stat(notePath)
	require.NoError(t, err)
	_, err = os.Stat(got.TrashPath)
	require.True(t, os.IsNotExist(err))
}

func TestNotesDeleteCommandEnforcesIfMatch(t *testing.T) {
	projectRoot := testutil.CleanEnvForTest(t)

	restoreClock := clockpkg.SetClock(testutil.NewClock(
		time.Date(2026, time.June, 2, 12, 34, 56, 0, time.UTC),
		"550e8400-e29b-41d4-a716-446655440000",
	))
	defer restoreClock()

	require.NoError(t, writeLocalProjectFixture(t, projectRoot, "personal"))
	restoreWD := chdirForNotesTest(t, projectRoot)
	defer restoreWD()

	initial := markdown.Note{
		MnemonicNoteID: "550e8400-e29b-41d4-a716-446655440000",
		Title:          "Auth migration",
		Slug:           "auth-migration",
		Body:           []byte("## Summary\n"),
	}
	rendered, err := markdown.RenderNote(initial)
	require.NoError(t, err)
	notePath := filepath.Join(projectRoot, ".mnemonic-memories", "personal", "auth-migration.md")
	require.NoError(t, os.MkdirAll(filepath.Dir(notePath), 0o755))
	require.NoError(t, os.WriteFile(notePath, rendered, 0o644))
	seedLocalProjectIndex(t, projectRoot, "550e8400-e29b-41d4-a716-446655440000",
		seededIndexNote{
			NoteID:      initial.MnemonicNoteID,
			Slug:        initial.Slug,
			Title:       initial.Title,
			RelPath:     "auth-migration.md",
			ContentHash: "seeded-auth-migration",
			CreatedAt:   time.Date(2026, time.June, 2, 12, 34, 56, 0, time.UTC),
			UpdatedAt:   time.Date(2026, time.June, 2, 12, 34, 56, 0, time.UTC),
		},
	)

	showResult := executeCommand("notes", "show", "auth-migration", "--project", "personal", "--json")
	require.NoError(t, showResult.Err, "stderr: %s", showResult.Stderr)
	var showGot struct {
		Note struct {
			ContentHash string `json:"content_hash"`
		} `json:"note"`
	}
	require.NoError(t, json.Unmarshal([]byte(showResult.Stdout), &showGot), "stdout: %s", showResult.Stdout)
	require.NotEmpty(t, showGot.Note.ContentHash)

	stale := executeCommand("notes", "delete", "auth-migration", "--project", "personal",
		"--if-match", "sha256:deadbeef", "--json")
	require.Error(t, stale.Err)
	require.Equal(t, 5, ExitCodeForError(stale.Err))
	_, err = os.Stat(notePath)
	require.NoError(t, err, "the note must remain on disk after a stale rejection")

	deleted := executeCommand("notes", "delete", "auth-migration", "--project", "personal",
		"--if-match", showGot.Note.ContentHash, "--json")
	require.NoError(t, deleted.Err, "stderr: %s", deleted.Stderr)
	_, err = os.Stat(notePath)
	require.True(t, os.IsNotExist(err))
}

func TestNotesDeleteCommandMovesNoteToTrash(t *testing.T) {
	projectRoot := testutil.CleanEnvForTest(t)

	restoreClock := clockpkg.SetClock(testutil.NewClock(
		time.Date(2026, time.June, 2, 12, 34, 56, 0, time.UTC),
		"550e8400-e29b-41d4-a716-446655440000",
	))
	defer restoreClock()

	require.NoError(t, writeLocalProjectFixture(t, projectRoot, "personal"))
	restoreWD := chdirForNotesTest(t, projectRoot)
	defer restoreWD()

	initial := markdown.Note{
		MnemonicNoteID: "550e8400-e29b-41d4-a716-446655440000",
		Title:          "Auth migration",
		Slug:           "auth-migration",
		Body:           []byte("## Summary\n"),
	}
	rendered, err := markdown.RenderNote(initial)
	require.NoError(t, err)
	notePath := filepath.Join(projectRoot, ".mnemonic-memories", "personal", "auth-migration.md")
	require.NoError(t, os.MkdirAll(filepath.Dir(notePath), 0o755))
	require.NoError(t, os.WriteFile(notePath, rendered, 0o644))
	seedLocalProjectIndex(t, projectRoot, "550e8400-e29b-41d4-a716-446655440000",
		seededIndexNote{
			NoteID:      initial.MnemonicNoteID,
			Slug:        initial.Slug,
			Title:       initial.Title,
			RelPath:     "auth-migration.md",
			ContentHash: "seeded-auth-migration",
			CreatedAt:   time.Date(2026, time.June, 2, 12, 34, 56, 0, time.UTC),
			UpdatedAt:   time.Date(2026, time.June, 2, 12, 34, 56, 0, time.UTC),
		},
	)

	result := executeCommand("notes", "delete", "auth-migration", "--project", "personal", "--json")
	require.NoError(t, result.Err, "stderr: %s", result.Stderr)
	var got struct {
		Mode        string `json:"mode"`
		Path        string `json:"path"`
		TrashPath   string `json:"trash_path"`
		IndexStatus string `json:"index_status"`
		IndexError  string `json:"index_error"`
	}
	require.NoError(t, json.Unmarshal([]byte(result.Stdout), &got), "stdout: %s", result.Stdout)
	require.Contains(t, result.Stdout, `"index_status": "ok"`)
	require.NotContains(t, result.Stdout, `"index_error"`)
	require.Equal(t, "trash", got.Mode)
	require.Equal(t, "auth-migration.md", got.Path)
	require.NotEmpty(t, got.TrashPath)
	require.Equal(t, "ok", got.IndexStatus)
	require.Empty(t, got.IndexError)
	_, err = os.Stat(notePath)
	require.True(t, os.IsNotExist(err))
	_, err = os.Stat(got.TrashPath)
	require.NoError(t, err)

	listResult := executeCommand("notes", "list", "--project", "personal", "--json")
	require.NoError(t, listResult.Err, "stderr: %s", listResult.Stderr)
	var listGot struct {
		Notes []any `json:"notes"`
	}
	require.NoError(t, json.Unmarshal([]byte(listResult.Stdout), &listGot), "stdout: %s", listResult.Stdout)
	require.Empty(t, listGot.Notes)
}

func TestNotesDeleteCommandHardRequiresYes(t *testing.T) {
	projectRoot := testutil.CleanEnvForTest(t)

	restoreClock := clockpkg.SetClock(testutil.NewClock(
		time.Date(2026, time.June, 2, 12, 34, 56, 0, time.UTC),
		"550e8400-e29b-41d4-a716-446655440000",
	))
	defer restoreClock()

	require.NoError(t, writeLocalProjectFixture(t, projectRoot, "personal"))
	restoreWD := chdirForNotesTest(t, projectRoot)
	defer restoreWD()

	initial := markdown.Note{
		MnemonicNoteID: "550e8400-e29b-41d4-a716-446655440000",
		Title:          "Auth migration",
		Slug:           "auth-migration",
		Body:           []byte("## Summary\n"),
	}
	rendered, err := markdown.RenderNote(initial)
	require.NoError(t, err)
	notePath := filepath.Join(projectRoot, ".mnemonic-memories", "personal", "auth-migration.md")
	require.NoError(t, os.MkdirAll(filepath.Dir(notePath), 0o755))
	require.NoError(t, os.WriteFile(notePath, rendered, 0o644))
	seedLocalProjectIndex(t, projectRoot, "550e8400-e29b-41d4-a716-446655440000",
		seededIndexNote{
			NoteID:      initial.MnemonicNoteID,
			Slug:        initial.Slug,
			Title:       initial.Title,
			RelPath:     "auth-migration.md",
			ContentHash: "seeded-auth-migration",
			CreatedAt:   time.Date(2026, time.June, 2, 12, 34, 56, 0, time.UTC),
			UpdatedAt:   time.Date(2026, time.June, 2, 12, 34, 56, 0, time.UTC),
		},
	)

	result := executeCommand("notes", "delete", "auth-migration", "--project", "personal", "--hard", "--json")
	require.Error(t, result.Err)
	require.Equal(t, 5, ExitCodeForError(result.Err))
	_, err = os.Stat(notePath)
	require.NoError(t, err)
}

func TestNotesDeleteCommandHardDeletesWhenConfirmed(t *testing.T) {
	projectRoot := testutil.CleanEnvForTest(t)

	restoreClock := clockpkg.SetClock(testutil.NewClock(
		time.Date(2026, time.June, 2, 12, 34, 56, 0, time.UTC),
		"550e8400-e29b-41d4-a716-446655440000",
	))
	defer restoreClock()

	require.NoError(t, writeLocalProjectFixture(t, projectRoot, "personal"))
	restoreWD := chdirForNotesTest(t, projectRoot)
	defer restoreWD()

	initial := markdown.Note{
		MnemonicNoteID: "550e8400-e29b-41d4-a716-446655440000",
		Title:          "Auth migration",
		Slug:           "auth-migration",
		Body:           []byte("## Summary\n"),
	}
	rendered, err := markdown.RenderNote(initial)
	require.NoError(t, err)
	notePath := filepath.Join(projectRoot, ".mnemonic-memories", "personal", "auth-migration.md")
	require.NoError(t, os.MkdirAll(filepath.Dir(notePath), 0o755))
	require.NoError(t, os.WriteFile(notePath, rendered, 0o644))
	seedLocalProjectIndex(t, projectRoot, "550e8400-e29b-41d4-a716-446655440000",
		seededIndexNote{
			NoteID:      initial.MnemonicNoteID,
			Slug:        initial.Slug,
			Title:       initial.Title,
			RelPath:     "auth-migration.md",
			ContentHash: "seeded-auth-migration",
			CreatedAt:   time.Date(2026, time.June, 2, 12, 34, 56, 0, time.UTC),
			UpdatedAt:   time.Date(2026, time.June, 2, 12, 34, 56, 0, time.UTC),
		},
	)

	result := executeCommand("notes", "delete", "auth-migration", "--project", "personal", "--hard", "--yes", "--json")
	require.NoError(t, result.Err, "stderr: %s", result.Stderr)
	var got struct {
		Mode string `json:"mode"`
		Path string `json:"path"`
	}
	require.NoError(t, json.Unmarshal([]byte(result.Stdout), &got), "stdout: %s", result.Stdout)
	require.Equal(t, "hard", got.Mode)
	require.Equal(t, "auth-migration.md", got.Path)
	_, err = os.Stat(notePath)
	require.True(t, os.IsNotExist(err))
	_, err = os.Stat(filepath.Join(projectRoot, ".trash"))
	require.True(t, os.IsNotExist(err))
}
