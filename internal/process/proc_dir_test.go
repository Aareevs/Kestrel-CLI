package process

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestStartMissingDirNamesTheDirectory(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "nope")
	_, _, _, err := Start(Spec{Shell: "echo hi", Dir: missing})
	if err == nil {
		t.Fatal("expected an error for a missing working directory")
	}
	if strings.Contains(err.Error(), "/bin/sh") || !strings.Contains(err.Error(), missing) {
		t.Errorf("error should name the directory, not the shell: %v", err)
	}
}
