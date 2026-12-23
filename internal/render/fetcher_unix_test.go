//go:build unix

package render

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
)

func TestFetcherRefusesUnservableFiles(t *testing.T) {
	dir := writeFiles(t, map[string]string{"sub/a.css": "", "big.css": ""})
	if err := syscall.Mkfifo(filepath.Join(dir, "fifo.css"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(filepath.Join(dir, "big.css"), maxAssetBytes+1); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	pkg := &packageFetcher{root: root}

	var want []string
	for _, name := range []string{"fifo.css", "sub", "big.css", "no.css"} {
		u := "http://" + packageHost + "/" + name
		want = append(want, u)
		if _, _, err := pkg.fetch(context.Background(), u); err == nil {
			t.Errorf("%s was served", name)
		}
	}
	if _, refused := pkg.diagnostics(); !slices.Equal(refused, want) {
		t.Errorf("refused = %q, want %q", refused, want)
	}
}
