package cli

import (
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/ilyachch/mnemonic/internal/platform/fs"
	"github.com/ilyachch/mnemonic/internal/testutil"
	"github.com/stretchr/testify/require"
)

func TestReadmeQuickStart(t *testing.T) {
	readme, err := os.ReadFile("../../../README.md")
	require.NoError(t, err)
	lines := strings.Split(strings.ReplaceAll(string(readme), "\r\n", "\n"), "\n")

	t.Chdir(testutil.CleanEnvForTest(t))
	t.Setenv("MNEMONIC_PROJECT", "")
	t.Setenv("MNEMONIC_READ_ONLY", "")

	// Check the documented commands without handing Markdown to a shell.
	run := func(args ...string) string {
		t.Helper()
		words := make([]string, 1, len(args)+1)
		words[0] = "mnemonic"
		for _, arg := range args {
			if strings.Contains(arg, " ") {
				arg = strconv.Quote(arg)
			}
			words = append(words, arg)
		}
		command := strings.Join(words, " ")
		require.Contains(t, lines, command)
		result := executeCommand(args...)
		require.NoError(t, result.Err, "%s: %s", command, result.Stderr)
		return result.Stdout
	}

	run("project", "init", "personal", "--description", "My personal thoughts and logs")
	run("project", "init", "my-repo", "--local")
	require.Contains(t, lines, "export MNEMONIC_PROJECT=my-repo")
	t.Setenv("MNEMONIC_PROJECT", "my-repo")
	run("notes", "create", "--title", "Deployment Guide", "--tag", "ops", "--tag", "reference")
	run("notes", "edit", "deployment-guide", "--append", "- [todo] verify rollback procedure.")
	require.NoError(t, fs.AtomicWriteFile("body.txt", []byte("New body text\n"), 0o600))
	run("notes", "edit", "deployment-guide", "--body-file", "body.txt")
	require.Contains(t, run("notes", "show", "deployment-guide"), "New body text")
}
