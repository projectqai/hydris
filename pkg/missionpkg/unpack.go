package missionpkg

import (
	"archive/zip"
	"context"
	"fmt"
	"io"
	"path"
	"strings"
)

type Unpacked struct {
	World     []byte
	Index     Index
	Logs      []byte
	Artifacts []Artifact
	// History is set for an MCAP pack holding recorded history.
	History *History
}

type Artifact struct {
	ID   string
	Data []byte
}

var maxDecompressedBytes int64 = 512 << 20 // 512 MB total inflated

// Unpack reads a zip mission pack or an MCAP diagnostic pack.
func Unpack(ctx context.Context, r io.ReaderAt, size int64) (Unpacked, error) {
	if IsMCAP(r) {
		return unpackMCAP(ctx, r, size)
	}
	var out Unpacked

	zr, err := zip.NewReader(r, size)
	if err != nil {
		return out, fmt.Errorf("missionpkg: not a zip mission pack: %w", err)
	}
	var inflated int64
	for _, f := range zr.File {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		if f.FileInfo().IsDir() {
			continue
		}
		name := path.Clean(f.Name)
		if strings.Contains(name, "..") || path.IsAbs(name) {
			return out, fmt.Errorf("missionpkg: unsafe entry %q", f.Name)
		}
		data, err := readEntry(f, &inflated)
		if err != nil {
			return out, err
		}
		if err := out.add(name, data); err != nil {
			return out, err
		}
	}
	return out, nil
}

func readEntry(f *zip.File, inflated *int64) ([]byte, error) {
	rc, err := f.Open()
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", f.Name, err)
	}
	defer rc.Close()
	remaining := maxDecompressedBytes - *inflated
	data, err := io.ReadAll(io.LimitReader(rc, remaining+1))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", f.Name, err)
	}
	if int64(len(data)) > remaining {
		return nil, fmt.Errorf("missionpkg: decompressed contents exceed %d byte limit", maxDecompressedBytes)
	}
	*inflated += int64(len(data))
	return data, nil
}
