package spinloopsrc

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFetchLocalRejectsOversizedFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "Spinloop")
	if err := os.WriteFile(path, make([]byte, maxFetchSize+1), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := Fetch(path)
	if err == nil {
		t.Fatal("Fetch accepted an oversized local file")
	}
	if !strings.Contains(err.Error(), "exceeds") {
		t.Errorf("error = %q, want a size diagnostic", err)
	}
}

func TestFetchLocalAcceptsFileAtLimit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "preset.ini")
	if err := os.WriteFile(path, make([]byte, maxFetchSize), 0o600); err != nil {
		t.Fatal(err)
	}
	data, err := Fetch(path)
	if err != nil {
		t.Fatalf("Fetch rejected a file at the limit: %v", err)
	}
	if len(data) != maxFetchSize {
		t.Errorf("read %d bytes, want %d", len(data), maxFetchSize)
	}
}
