package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRefuseUnexpectedOrBrokenBundle(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "camera.pem")
	if err := os.WriteFile(file, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"camera", "photo", "immich", "../camera", "true", ""} {
		err := install(dir, name, strings.NewReader("invalid"))
		if err == nil {
			t.Fatalf("accepted %q", name)
		}
		allowed := name == "camera" || name == "photo"
		if (err.Error() == "unknown service") == allowed {
			t.Fatalf("unexpected receiver policy for %q: %v", name, err)
		}
	}
	if data, err := os.ReadFile(file); err != nil || string(data) != "old" {
		t.Fatal("original changed")
	}
}
