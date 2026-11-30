package repository

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/mod/modfile"
)

// TestGoMod_InstallableWithGoInstall checks that go.mod has no replace or
// exclude directives. `go install github.com/tommoulard/atteler/cmd/atteler@latest`
// refuses a module whose go.mod holds either one, so a single stray directive
// breaks installation for every user of a published tag.
func TestGoMod_InstallableWithGoInstall(t *testing.T) {
	t.Parallel()

	path := filepath.Join(repositoryRoot(t), "go.mod")
	data, err := os.ReadFile(path)
	require.NoError(t, err, "go.mod must be readable")

	file, err := modfile.Parse(path, data, nil)
	require.NoError(t, err, "go.mod must parse")

	assert.Empty(t, file.Replace, "go.mod must not contain replace directives: go install @version rejects them")
	assert.Empty(t, file.Exclude, "go.mod must not contain exclude directives: go install @version rejects them")
}
