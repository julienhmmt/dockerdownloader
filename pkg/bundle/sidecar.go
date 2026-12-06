package bundle

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// SidecarPath returns the path of the out-of-band checksum file for a bundle:
// "<bundle>.sha256". It lives beside the archive, never inside it, so a
// tampered archive cannot also rewrite its own checksum.
func SidecarPath(bundlePath string) string {
	return bundlePath + ".sha256"
}

// hashFile returns the hex sha256 of the file at path, streamed.
func hashFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// writeSidecar writes "<sha256>  <base name>\n" (sha256sum -c format) to
// SidecarPath(bundlePath) via a temp file and rename, so a reader never sees a
// partial sidecar.
func writeSidecar(bundlePath string) error {
	sum, err := hashFile(bundlePath)
	if err != nil {
		return fmt.Errorf("hash bundle: %w", err)
	}
	sidecar := SidecarPath(bundlePath)
	tmp, err := os.CreateTemp(filepath.Dir(bundlePath), "."+filepath.Base(sidecar)+"-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	_, writeErr := fmt.Fprintf(tmp, "%s  %s\n", sum, filepath.Base(bundlePath))
	if closeErr := tmp.Close(); writeErr != nil || closeErr != nil {
		return errors.Join(writeErr, closeErr)
	}
	if err := os.Chmod(tmp.Name(), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), sidecar)
}

// checkSidecar verifies the archive's sha256 against SidecarPath(path) when
// that file exists. A missing sidecar is not an error: the in-archive checks
// still run, and the caller reports that the archive checksum was not checked.
func checkSidecar(path string) error {
	raw, err := os.ReadFile(SidecarPath(path))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read sidecar: %w", err)
	}
	want, _, ok := strings.Cut(strings.TrimRight(string(raw), "\n"), "  ")
	if !ok || len(want) != sha256.Size*2 {
		return fmt.Errorf("malformed sidecar %s: want \"<sha256>  <file>\"", SidecarPath(path))
	}
	if _, err := hex.DecodeString(want); err != nil {
		return fmt.Errorf("malformed sidecar %s: %w", SidecarPath(path), err)
	}
	got, err := hashFile(path)
	if err != nil {
		return fmt.Errorf("hash bundle: %w", err)
	}
	if got != strings.ToLower(want) {
		return fmt.Errorf("archive checksum mismatch: %s does not match %s; the bundle changed after it was written or the sidecar belongs to another bundle", path, SidecarPath(path))
	}
	return nil
}
