// Package assetversion derives the cache-busting version for embedded static
// assets from their contents.
//
// Templates append ?v=<version> to /static URLs that browsers and the edge
// cache for a long time. Hashing the sources makes that version change exactly
// when an asset changes, so it can no longer drift from the files (the old
// hand-maintained constant had to be bumped in the same commit as every
// web/static edit).
package assetversion

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"sort"
	"strings"
)

// Length is the number of hex characters exposed from the SHA-256 digest. 6
// hex characters (24 bits) distinguish static trees while keeping the shell
// gzip budget flat; collisions across a handful of releases are negligible.
const Length = 6

// Sum returns a deterministic fingerprint of every regular file under fsys.
// Paths are sorted, and each file contributes its relative path, a NUL byte and
// its contents to the SHA-256 digest. The result is the first Length hex
// characters.
//
// The .gz and .br siblings are skipped: they are generated build artifacts, so
// including them would make the version depend on the compression toolchain
// instead of the source. File mtimes are never used, so a fresh checkout
// produces the same value.
func Sum(fsys fs.FS) (string, error) {
	var paths []string
	err := fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		if strings.HasSuffix(p, ".gz") || strings.HasSuffix(p, ".br") {
			return nil
		}
		paths = append(paths, p)
		return nil
	})
	if err != nil {
		return "", fmt.Errorf("assetversion: walk static files: %w", err)
	}
	sort.Strings(paths)

	h := sha256.New()
	for _, name := range paths {
		if _, err := io.WriteString(h, name); err != nil {
			return "", fmt.Errorf("assetversion: hash %s: %w", name, err)
		}
		if _, err := h.Write([]byte{0}); err != nil {
			return "", fmt.Errorf("assetversion: hash %s: %w", name, err)
		}
		f, err := fsys.Open(name)
		if err != nil {
			return "", fmt.Errorf("assetversion: open %s: %w", name, err)
		}
		_, copyErr := io.Copy(h, f)
		closeErr := f.Close()
		if copyErr != nil {
			return "", fmt.Errorf("assetversion: hash %s: %w", name, copyErr)
		}
		if closeErr != nil {
			return "", fmt.Errorf("assetversion: close %s: %w", name, closeErr)
		}
	}
	return hex.EncodeToString(h.Sum(nil))[:Length], nil
}
