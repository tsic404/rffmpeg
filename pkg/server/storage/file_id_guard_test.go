package storage

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// OpenFile joins the caller's id into files/, so a traversal id would read
// any file the process can open. Only lowercase sha256 hex ids are valid.
func TestOpenFileRejectsInvalidFileID(t *testing.T) {
	base := t.TempDir()
	store, err := New(filepath.Join(base, "store"))
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	secretPath := filepath.Join(base, "store", "secret.txt")
	if err := os.WriteFile(secretPath, []byte("outside files/"), 0o644); err != nil {
		t.Fatalf("write secret: %v", err)
	}

	if f, err := store.OpenFile("../secret.txt"); err == nil {
		f.Close()
		t.Fatal("OpenFile opened a file outside files/ via a traversal id")
	}

	// The legitimate content-hash id still opens.
	_, _, checksum, err := store.SaveFileByContent(strings.NewReader("payload"))
	if err != nil {
		t.Fatalf("SaveFileByContent: %v", err)
	}
	f, err := store.OpenFile(checksum)
	if err != nil {
		t.Fatalf("OpenFile(%q): %v", checksum, err)
	}
	f.Close()
}

// OpenOutput matches on filepath.Base, so it would serve any file under
// output/ whose name the caller guessed; only assigned output UUIDs may open.
func TestOpenOutputRejectsInvalidOutputID(t *testing.T) {
	store, err := New(t.TempDir())
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	if _, _, err := store.SaveOutput("job-1", "not-a-uuid", strings.NewReader("data")); err != nil {
		t.Fatalf("SaveOutput: %v", err)
	}
	if f, err := store.OpenOutput("not-a-uuid"); err == nil {
		f.Close()
		t.Fatal("OpenOutput opened a file whose name is not an output UUID")
	}

	const outputID = "123e4567-e89b-12d3-a456-426614174000"
	if _, _, err := store.SaveOutput("job-1", outputID, strings.NewReader("data")); err != nil {
		t.Fatalf("SaveOutput: %v", err)
	}
	f, err := store.OpenOutput(outputID)
	if err != nil {
		t.Fatalf("OpenOutput(%q): %v", outputID, err)
	}
	f.Close()
}
