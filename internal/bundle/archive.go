// Package bundle encodes a bounded sequence of regular files. Original paths
// and application IDs are metadata, never extraction targets or tar names.
package bundle

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/klauspost/compress/zstd"
)

const MaxFiles = 4096
const MaxOverhead = 16 << 20

type Source struct {
	ID   string `json:"id"`
	Path string `json:"path"`
}
type Entry struct {
	Source
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}
type Manifest struct {
	TransferID    string  `json:"transfer_id"`
	Destination   string  `json:"destination"`
	Format        string  `json:"format"`
	Files         []Entry `json:"files"`
	Bytes         int64   `json:"bytes"`
	ArchiveBytes  int64   `json:"archive_bytes"`
	ArchiveSHA256 string  `json:"archive_sha256"`
}

func ValidFormat(format string) bool { return format == "tar" || format == "tar.zst" }
func ValidHash(d string) bool {
	_, err := hex.DecodeString(d)
	return len(d) == 64 && err == nil && strings.ToLower(d) == d
}

func ValidSource(f Source) bool {
	return f.ID != "" && len(f.ID) <= 128 && !strings.ContainsAny(f.ID, "\x00\r\n") &&
		len(f.Path) <= 1024 && fs.ValidPath(f.Path) && f.Path != "." && !strings.ContainsAny(f.Path, "\\:\x00\r\n")
}

func (m Manifest) Valid(maxFile, maxTotal int64) bool {
	if !ValidFormat(m.Format) || !ValidHash(m.TransferID) || !ValidHash(m.ArchiveSHA256) || m.ArchiveBytes <= 0 || m.ArchiveBytes > maxTotal+MaxOverhead || len(m.Files) == 0 || len(m.Files) > MaxFiles {
		return false
	}
	var total int64
	seen := map[string]bool{}
	for _, f := range m.Files {
		if !ValidSource(f.Source) || seen[f.ID] || !ValidHash(f.SHA256) || f.Size < 0 || f.Size > maxFile || f.Size > maxTotal-total {
			return false
		}
		seen[f.ID] = true
		total += f.Size
	}
	return total == m.Bytes
}

type ContextReader struct {
	Ctx context.Context
	R   io.Reader
}

func (r ContextReader) Read(p []byte) (int, error) {
	if err := r.Ctx.Err(); err != nil {
		return 0, err
	}
	return r.R.Read(p)
}

type cappedWriter struct {
	w    io.Writer
	left int64
}

func (w *cappedWriter) Write(p []byte) (int, error) {
	if int64(len(p)) > w.left {
		return 0, errors.New("archive exceeds limit")
	}
	n, err := w.w.Write(p)
	w.left -= int64(n)
	return n, err
}

func Name(index int) string { return fmt.Sprintf("%08d", index) }
func header(index int, size int64) *tar.Header {
	return &tar.Header{Name: Name(index), Size: size, Mode: 0600, Typeflag: tar.TypeReg, Format: tar.FormatUSTAR}
}

func openSource(root *os.Root, src Source) (*os.File, os.FileInfo, error) {
	if !ValidSource(src) {
		return nil, nil, errors.New("invalid source")
	}
	path, err := filepath.Localize(src.Path)
	if err != nil {
		return nil, nil, err
	}
	for part := path; part != "."; part = filepath.Dir(part) {
		info, e := root.Lstat(part)
		if e != nil {
			return nil, nil, e
		}
		if info.Mode()&os.ModeSymlink != 0 || (part == path && !info.Mode().IsRegular()) {
			return nil, nil, errors.New("source must be a regular file without symlinks")
		}
	}
	f, err := root.Open(path)
	if err != nil {
		return nil, nil, err
	}
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		f.Close()
		return nil, nil, errors.New("cannot stat source")
	}
	return f, info, nil
}

// Pack finishes the on-disk archive before the network transfer starts.
func Pack(ctx context.Context, root *os.Root, dst io.Writer, m *Manifest, files []Source, maxFile, maxTotal int64) error {
	if !ValidFormat(m.Format) || len(files) == 0 || len(files) > MaxFiles {
		return errors.New("invalid bundle")
	}
	digest := sha256.New()
	limit := maxTotal + MaxOverhead
	bounded := &cappedWriter{io.MultiWriter(dst, digest), limit}
	var w io.Writer = bounded
	var enc *zstd.Encoder
	if m.Format == "tar.zst" {
		var err error
		enc, err = zstd.NewWriter(w, zstd.WithEncoderLevel(zstd.SpeedFastest), zstd.WithEncoderConcurrency(1), zstd.WithWindowSize(1<<20))
		if err != nil {
			return err
		}
		w = enc
	}
	tw := tar.NewWriter(w)
	buf := make([]byte, 128<<10)
	for i, src := range files {
		if err := ctx.Err(); err != nil {
			return err
		}
		f, info, err := openSource(root, src)
		if err != nil {
			return err
		}
		size := info.Size()
		if size > maxFile || size > maxTotal-m.Bytes {
			f.Close()
			return errors.New("source exceeds limits")
		}
		h := sha256.New()
		err = tw.WriteHeader(header(i, size))
		if err == nil {
			_, err = io.CopyBuffer(io.MultiWriter(tw, h), ContextReader{ctx, io.LimitReader(f, size+1)}, buf)
		}
		after, statErr := f.Stat()
		closeErr := f.Close()
		if err != nil {
			return err
		}
		if closeErr != nil || statErr != nil || after.Size() != size || !info.ModTime().Equal(after.ModTime()) {
			return errors.New("source changed")
		}
		m.Files = append(m.Files, Entry{src, size, hex.EncodeToString(h.Sum(nil))})
		m.Bytes += size
	}
	if err := tw.Close(); err != nil {
		return err
	}
	if enc != nil {
		if err := enc.Close(); err != nil {
			return err
		}
	}
	m.ArchiveBytes = limit - bounded.left
	m.ArchiveSHA256 = hex.EncodeToString(digest.Sum(nil))
	if !m.Valid(maxFile, maxTotal) {
		return errors.New("invalid manifest")
	}
	return ctx.Err()
}

// Match the precise USTAR subset emitted by Pack, including header, padding,
// two zero blocks and EOF. No extended records, sparse files or links.
func Unpack(ctx context.Context, src io.Reader, dir string, m Manifest, maxFile, maxTotal int64) error {
	if !m.Valid(maxFile, maxTotal) {
		return errors.New("invalid manifest")
	}
	var r io.Reader = ContextReader{ctx, src}
	if m.Format == "tar.zst" {
		dec, err := zstd.NewReader(r, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxWindow(1<<20), zstd.WithDecoderMaxMemory(8<<20))
		if err != nil {
			return err
		}
		defer dec.Close()
		r = ContextReader{ctx, dec}
	}
	var zeros [1024]byte
	var scratch [1024]byte
	match := func(expected []byte) error {
		b := scratch[:len(expected)]
		if _, err := io.ReadFull(r, b); err != nil {
			return err
		}
		if !bytes.Equal(b, expected) {
			return errors.New("unexpected tar record")
		}
		return nil
	}
	buf := make([]byte, 128<<10)
	for i, entry := range m.Files {
		var hdr bytes.Buffer
		if err := tar.NewWriter(&hdr).WriteHeader(header(i, entry.Size)); err != nil {
			return err
		}
		if hdr.Len() != 512 {
			return errors.New("unsupported header")
		}
		if err := match(hdr.Bytes()); err != nil {
			return err
		}
		f, err := os.OpenFile(filepath.Join(dir, Name(i)), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		hash := sha256.New()
		n, err := io.CopyBuffer(io.MultiWriter(f, hash), io.LimitReader(r, entry.Size), buf)
		if err == nil {
			err = f.Sync()
		}
		if e := f.Close(); err == nil {
			err = e
		}
		if err != nil {
			return err
		}
		if n != entry.Size || hex.EncodeToString(hash.Sum(nil)) != entry.SHA256 {
			return errors.New("file integrity failure")
		}
		if err = match(zeros[:(-n)&511]); err != nil {
			return err
		}
	}
	if err := match(zeros[:]); err != nil {
		return err
	}
	if n, err := r.Read(scratch[:1]); n != 0 || err != io.EOF {
		return errors.New("trailing data or broken frame")
	}
	return ctx.Err()
}
