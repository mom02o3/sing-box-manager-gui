package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCloseActionDefaultsToRelease(t *testing.T) {
	path := filepath.Join(t.TempDir(), "close-action")
	if got := readDesktopCloseAction(path); got != closeRelease {
		t.Fatalf("missing file: got %q, want %q", got, closeRelease)
	}
	if err := os.WriteFile(path, []byte("minimize\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := readDesktopCloseAction(path); got != closeRelease {
		t.Fatalf("unknown value: got %q, want %q", got, closeRelease)
	}
	if got := (&desktopWindow{}).GetCloseAction(); got != closeRelease {
		t.Fatalf("unset binding: got %q, want %q", got, closeRelease)
	}
}

func TestSetCloseActionPersists(t *testing.T) {
	path := filepath.Join(t.TempDir(), "close-action")
	prefs := &desktopWindow{path: path, action: readDesktopCloseAction(path)}
	if err := prefs.SetCloseAction(closeHide); err != nil {
		t.Fatal(err)
	}
	if got := prefs.GetCloseAction(); got != closeHide {
		t.Fatalf("after set: got %q, want %q", got, closeHide)
	}
	if got := readDesktopCloseAction(path); got != closeHide {
		t.Fatalf("after reload: got %q, want %q", got, closeHide)
	}
	if err := prefs.SetCloseAction("minimize"); err == nil {
		t.Fatal("invalid action accepted")
	}
	if got := readDesktopCloseAction(path); got != closeHide {
		t.Fatalf("invalid action changed the file: got %q", got)
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("temporary files left behind: %v", entries)
	}
}
