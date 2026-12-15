// Package rootfile provides temporary files confined to an os.Root.
package rootfile

import (
	"crypto/rand"
	"os"
	"path/filepath"
)

// CreateTemp exclusively creates a private temporary file in dir within root.
// The returned name is relative to root and must be removed by the caller.
func CreateTemp(root *os.Root, dir string) (*os.File, string, error) {
	name := filepath.Join(dir, ".photo-copy-"+rand.Text()+".tmp")
	file, err := root.OpenFile(name, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0600)
	return file, name, err
}
