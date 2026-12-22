package pipeline

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/julienhmmt/dockerdownloader/pkg/bundle"
)

// writeSizedTar writes a file of exactly size bytes and returns an entry for it.
func writeSizedTar(t *testing.T, dir, name string, size int) bundle.ImageEntry {
	t.Helper()
	path := filepath.Join(dir, name)
	require.NoError(t, os.WriteFile(path, make([]byte, size), 0o600))
	return bundle.ImageEntry{TarPath: path, SourceRef: name, DestRef: name}
}

func TestCheckOutputSpace(t *testing.T) {
	orig := statFreeBytes
	t.Cleanup(func() { statFreeBytes = orig })

	const mib = 1 << 20
	work := t.TempDir()
	entries := []bundle.ImageEntry{
		writeSizedTar(t, work, "a.tar", 3*mib),
		writeSizedTar(t, work, "b.tar", 2*mib),
	}
	out := filepath.Join(t.TempDir(), "archives") // does not exist yet

	t.Run("enough space passes and creates output dir", func(t *testing.T) {
		pl := newTestPipeline(&fakeSaver{}, 1)
		pl.cfg.MinFreeDiskMB = 1
		pl.cfg.OutputDir = out
		statFreeBytes = func(string) (uint64, error) { return 6 * mib, nil }
		assert.NoError(t, pl.checkOutputSpace(entries))
		assert.DirExists(t, out)
	})

	t.Run("exactly enough space passes", func(t *testing.T) {
		pl := newTestPipeline(&fakeSaver{}, 1)
		pl.cfg.MinFreeDiskMB = 1
		pl.cfg.OutputDir = out
		statFreeBytes = func(string) (uint64, error) { return 5 * mib, nil }
		assert.NoError(t, pl.checkOutputSpace(entries))
	})

	t.Run("not enough space fails with sizes", func(t *testing.T) {
		pl := newTestPipeline(&fakeSaver{}, 1)
		pl.cfg.MinFreeDiskMB = 1
		pl.cfg.OutputDir = out
		statFreeBytes = func(string) (uint64, error) { return 4 * mib, nil }
		err := pl.checkOutputSpace(entries)
		assert.ErrorContains(t, err, "insufficient disk space in "+out+" for bundle")
		assert.ErrorContains(t, err, "4 MiB free, need about 5 MiB")
	})

	t.Run("disabled threshold skips check", func(t *testing.T) {
		pl := newTestPipeline(&fakeSaver{}, 1)
		pl.cfg.MinFreeDiskMB = 0
		pl.cfg.OutputDir = out
		statFreeBytes = func(string) (uint64, error) { return 0, nil }
		assert.NoError(t, pl.checkOutputSpace(entries))
	})

	t.Run("stat error skips check", func(t *testing.T) {
		pl := newTestPipeline(&fakeSaver{}, 1)
		pl.cfg.MinFreeDiskMB = 1
		pl.cfg.OutputDir = out
		statFreeBytes = func(string) (uint64, error) { return 0, errors.New("unsupported") }
		assert.NoError(t, pl.checkOutputSpace(entries))
	})

	t.Run("missing tarball skips check", func(t *testing.T) {
		pl := newTestPipeline(&fakeSaver{}, 1)
		pl.cfg.MinFreeDiskMB = 1
		pl.cfg.OutputDir = out
		statFreeBytes = func(string) (uint64, error) { return 0, nil }
		missing := []bundle.ImageEntry{{TarPath: filepath.Join(work, "gone.tar")}}
		assert.NoError(t, pl.checkOutputSpace(missing))
	})
}

func TestBundle_InsufficientOutputSpaceFailsBeforeCreate(t *testing.T) {
	orig := statFreeBytes
	t.Cleanup(func() { statFreeBytes = orig })
	statFreeBytes = func(string) (uint64, error) { return 0, nil }

	pl := newTestPipeline(&fakeSaver{}, 1)
	pl.cfg.MinFreeDiskMB = 1
	pl.cfg.OutputDir = filepath.Join(t.TempDir(), "out")
	pl.cfg.BundleName = "prod"
	entries := []bundle.ImageEntry{writeSizedTar(t, t.TempDir(), "a.tar", 1024)}

	_, err := pl.Bundle(context.Background(), entries, nil)
	assert.ErrorContains(t, err, "insufficient disk space")
	assert.NoFileExists(t, filepath.Join(pl.cfg.OutputDir, "prod-bundle.tar.gz"))
}
