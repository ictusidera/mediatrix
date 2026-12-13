package bundle

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBundle(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	payload := bytes.Repeat([]byte("資料abc"), 200000)
	files := []Source{{"one", "test"}, {"two", "empty"}}
	for i, data := range [][]byte{payload, nil} {
		if err = root.WriteFile(files[i].Path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, format := range []string{"tar", "tar.zst"} {
		t.Run(format, func(t *testing.T) {
			m := Manifest{Format: format, TransferID: strings.Repeat("a", 64)}
			var buf bytes.Buffer
			const max = 4 << 20
			if err := Pack(t.Context(), root, &buf, &m, files, max, max); err != nil {
				t.Fatal(err)
			}
			if format == "tar.zst" && buf.Len() >= len(payload) {
				t.Fatal("compression ineffective")
			}
			dir := t.TempDir()
			if err := Unpack(t.Context(), bytes.NewReader(buf.Bytes()), dir, m, max, max); err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(filepath.Join(dir, Name(0)))
			if err != nil || !bytes.Equal(got, payload) {
				t.Fatal("changed content")
			}
			reject := func(data []byte, limit int64) {
				if err := Unpack(t.Context(), bytes.NewReader(data), t.TempDir(), m, max, limit); err == nil {
					t.Fatal("accepted invalid bundle")
				}
			}
			reject(buf.Bytes(), 100)
			reject(buf.Bytes()[:buf.Len()-1], max)
			reject(append(bytes.Clone(buf.Bytes()), 1), max)
			if format == "tar" {
				for _, name := range []string{"../escape", "/root", "C:/drive", Name(0)} {
					var bad bytes.Buffer
					tw := tar.NewWriter(&bad)
					if err := tw.WriteHeader(&tar.Header{Name: name, Linkname: "elsewhere", Typeflag: tar.TypeSymlink}); err != nil {
						t.Fatal(err)
					}
					tw.Close()
					reject(bad.Bytes(), max)
				}
			}
			m.Files[0].SHA256 = strings.Repeat("f", 64)
			reject(buf.Bytes(), max)
		})
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := Pack(ctx, root, io.Discard, &Manifest{Format: "tar"}, files, 1<<24, 1<<24); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	for _, path := range []string{"../x", "/abs", "x/../x", "a:b", "a\\b", "."} {
		if ValidSource(Source{"x", path}) {
			t.Fatal(path)
		}
	}
	if root.Symlink("test", "link") == nil {
		if err := Pack(t.Context(), root, io.Discard, &Manifest{Format: "tar"}, []Source{{"x", "link"}}, 1<<24, 1<<24); err == nil {
			t.Fatal("packed symlink")
		}
	}
}
