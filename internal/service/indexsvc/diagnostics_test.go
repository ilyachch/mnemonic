package indexsvc

import (
	"context"
	"os"
	"testing"

	"github.com/ilyachch/mnemonic/internal/format/markdown"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDiagnoseMissingIndexWarnsSkippedLinkCheck(t *testing.T) {
	svc, _ := newTestService(t)
	require.NoError(t, os.Remove(svc.Index.IndexPath))

	result, err := svc.Diagnose(context.Background(), DiagnoseInput{
		Kinds: []DiagnosticKind{KindUnresolvedLink},
	})
	require.NoError(t, err)

	require.NotEmpty(t, result.Skipped, "a missing index must produce an explicit warning")
	assert.Contains(t, result.Skipped[0].Reason, "reindex")
	assert.Contains(t, result.Skipped[0].Kinds, KindUnresolvedLink)
}

func TestDiagnoseUnreadableIndexWarnsSkippedLinkCheck(t *testing.T) {
	svc, _ := newTestService(t)
	// Replace the index with garbage so it exists but cannot be opened.
	require.NoError(t, os.WriteFile(svc.Index.IndexPath, []byte("not a database"), 0o644))

	result, err := svc.Diagnose(context.Background(), DiagnoseInput{
		Kinds: []DiagnosticKind{KindUnresolvedLink, KindAmbiguousLink},
	})
	require.NoError(t, err)

	require.NotEmpty(t, result.Skipped, "an unreadable index must produce an explicit warning")
	assert.Contains(t, result.Skipped[0].Reason, "reindex")
}

func TestDiagnoseHealthyIndexReportsLinkIssuesWithoutSkipping(t *testing.T) {
	svc, k := newTestService(t)
	require.NoError(t, writeNote(k.RootDir, markdown.Note{
		MnemonicNoteID: "550e8400-e29b-41d4-a716-446655440098",
		Title:          "Broken Link Note",
		Slug:           "broken-link-note",
		Body:           []byte("See [[nonexistent-target]].\n"),
	}))
	_, err := svc.Rebuild(context.Background())
	require.NoError(t, err)

	result, err := svc.Diagnose(context.Background(), DiagnoseInput{
		Kinds: []DiagnosticKind{KindUnresolvedLink},
	})
	require.NoError(t, err)

	assert.Empty(t, result.Skipped, "a healthy index must report a completed check, not a skip")
	var found bool
	for _, issue := range result.Issues {
		if issue.Kind == KindUnresolvedLink && issue.Target == "nonexistent-target" {
			found = true
		}
	}
	assert.True(t, found, "a broken link on a healthy index must be reported")
}

func TestDiagnoseMissingIndexKeepsFileChecksAvailable(t *testing.T) {
	svc, k := newTestService(t)
	require.NoError(t, os.Remove(svc.Index.IndexPath))
	require.NoError(t, writeNote(k.RootDir, markdown.Note{
		MnemonicNoteID: "550e8400-e29b-41d4-a716-446655440099",
		Title:          "Empty Body Note",
		Slug:           "empty-body-note",
		Body:           []byte(""),
	}))

	result, err := svc.Diagnose(context.Background(), DiagnoseInput{
		Kinds: []DiagnosticKind{KindEmptyBody, KindUnresolvedLink},
	})
	require.NoError(t, err)

	var foundEmptyBody bool
	for _, issue := range result.Issues {
		if issue.Kind == KindEmptyBody {
			foundEmptyBody = true
		}
	}
	assert.True(t, foundEmptyBody, "file-based checks must remain available without the index")
	require.NotEmpty(t, result.Skipped, "the skipped link check must still be reported")
}