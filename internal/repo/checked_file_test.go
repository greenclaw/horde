package repo

import (
	"os"
	"path/filepath"
	"testing"

	"horde/internal/testkit"
)

// A symlink at the final component, as one swapped in after the path check would be, is refused by the open itself.
func TestOpenCheckedRefusesFinalSymlink(t *testing.T) {
	dir := t.TempDir()
	target, link := filepath.Join(dir, "target"), filepath.Join(dir, "link")
	testkit.Write(t, target, "x\n")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if f, err := OpenChecked(link, link, "--file"); err == nil {
		f.Close()
		t.Error("a final-component symlink was opened")
	}
	f, err := OpenChecked(target, target, "--file")
	if err != nil {
		t.Fatalf("regular file: %v", err)
	}
	f.Close()
}
