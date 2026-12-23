package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadSpinloopRejectsOversizedLocalFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "Spinloop")
	if err := os.WriteFile(path, make([]byte, (1<<20)+1), 0o600); err != nil {
		t.Fatal(err)
	}
	_, _, err := readSpinloop("test", path)
	if err == nil {
		t.Fatal("readSpinloop accepted an oversized local Spinloop")
	}
	if !strings.Contains(err.Error(), "exceeds") {
		t.Errorf("error = %q, want a size diagnostic", err)
	}
}
