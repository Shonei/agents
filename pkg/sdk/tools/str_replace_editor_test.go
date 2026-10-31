package tools

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var testContest = `line 1
line 2
line 3
line 4
line 5
line 6
line 7
line 8
line 9
line 10
line 11
line 12
line 13
line 14
line 15
line 16
line 17
line 18
line 19
line 20
line 21`

func TestEditFile_replace(t *testing.T) {
	strReplaceEditor := &StrReplaceEditorTool{}

	path := filepath.Join(t.TempDir(), "test.txt")
	require.NoError(t, os.WriteFile(path, []byte(testContest), 0o600))

	input := map[string]interface{}{
		"command": "str_replace",
		"path":    path,
		"old_str": "line 4\nline 5\nline 6\nline 7\n",
		"new_str": "new\n",
	}

	result, err := strReplaceEditor.Call(input)
	require.NoError(t, err)
	assert.Contains(t, result, "Applied str_replace edit")

	updated, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Contains(t, string(updated), "line 3\nnew\nline 8")
}

func TestEditFile_replace_new_lines(t *testing.T) {
	strReplaceEditor := &StrReplaceEditorTool{}
	testContent := `package tools

import (
	"fmt"
	"strings"

	md "github.com/JohannesKaufmann/html-to-markdown"
	"github.com/Shonei/agents/pkg/utils"
)
`

	path := filepath.Join(t.TempDir(), "new_lines.txt")
	require.NoError(t, os.WriteFile(path, []byte(testContent), 0o600))

	input := map[string]interface{}{
		"command": "str_replace",
		"path":    path,
		"old_str": "\t\"fmt\"\n\t\"strings\"\n",
		"new_str": "\t\"fmt\"\n\t\"os\"\n\t\"strings\"\n",
	}

	result, err := strReplaceEditor.Call(input)
	require.NoError(t, err)
	assert.Contains(t, result, "Applied str_replace edit")

	updated, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Contains(t, string(updated), "\t\"fmt\"\n\t\"os\"\n\t\"strings\"\n")
}

func TestEditFile_insert(t *testing.T) {
	strReplaceEditor := &StrReplaceEditorTool{}

	path := filepath.Join(t.TempDir(), "insert.txt")
	require.NoError(t, os.WriteFile(path, []byte(testContest), 0o600))

	input := map[string]interface{}{
		"command":     "insert",
		"path":        path,
		"insert_line": 4,
		"new_str":     "new\n",
	}

	result, err := strReplaceEditor.Call(input)
	require.NoError(t, err)
	assert.Contains(t, result, "Applied insert edit")

	updated, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Contains(t, string(updated), "line 3\nnew\nline 4")
}

func TestEditFile_insert_negativeLine(t *testing.T) {
	strReplaceEditor := &StrReplaceEditorTool{}

	path := filepath.Join(t.TempDir(), "insert_neg.txt")
	require.NoError(t, os.WriteFile(path, []byte(testContest), 0o600))

	input := map[string]interface{}{
		"command":     "insert",
		"path":        path,
		"insert_line": -5,
		"new_str":     "new\n",
	}

	_, err := strReplaceEditor.Call(input)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "insert_line")
}
