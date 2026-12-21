package app

import (
	"path/filepath"
	"testing"
)

func TestResolveDir(t *testing.T) {
	root := t.TempDir()
	abs := t.TempDir()
	if got, want := resolveDir(root, "web"), filepath.Join(root, "web"); got != want {
		t.Errorf("relative: got %q, want %q", got, want)
	}
	// An absolute dir passes config validation, so it must be used as written
	// and not glued onto the project root.
	if got := resolveDir(root, abs); got != abs {
		t.Errorf("absolute: got %q, want %q", got, abs)
	}
}
