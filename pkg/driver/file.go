package driver

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
)

// Spool copies r, which has to have exactly size bytes, to a temporary file, which
// the caller closes and removes.
func Spool(ctx context.Context, r io.Reader, size int64) (_ *os.File, err error) {
	f, err := os.CreateTemp("", "replicator-upload-*")
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			_ = f.Close()
			_ = os.Remove(f.Name())
		}
	}()
	n, err := io.Copy(f, io.LimitReader(ctxReader{ctx, r}, size+1))
	if err != nil {
		return nil, err
	}
	if n != size {
		return nil, errors.New("the file is not of the size it should be")
	}
	_, err = f.Seek(0, io.SeekStart)
	return f, err
}

type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (r ctxReader) Read(b []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(b)
}

// CheckFilename fails unless name is that of a file, without a path, that can
// stand in a header.
func CheckFilename(name string) error {
	if name == "" || name == "." || name == ".." || len(name) > 255 ||
		strings.ContainsFunc(name, func(r rune) bool { return r < ' ' || r == 0x7f || r == '/' || r == '\\' }) {
		return Invalid("not the name of a file")
	}
	return nil
}
