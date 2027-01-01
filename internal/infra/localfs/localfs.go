// Package localfs works with files on this host: the files a client is about
// to upload, and the uploads the daemon keeps on their way to the printer. It
// implements domain.LocalFiles and domain.Spooler, so the services never
// touch the file system themselves.
package localfs

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/Work-Fort/Replicator/internal/domain"
)

var _ domain.LocalFiles = Files{}

// Files is the host's file system.
type Files struct{}

// Size returns the size of the regular file at path.
func (Files) Size(_ context.Context, path string) (int64, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return 0, &domain.Error{Kind: domain.ErrInvalidInput, Msg: "file " + path + " does not exist or is unreadable", Cause: err}
	}
	if !fi.Mode().IsRegular() {
		return 0, domain.Invalidf("%s is not a regular file", path)
	}
	return fi.Size(), nil
}

var _ domain.Spooler = Spool{}

// Spool keeps incoming streams as temporary files in Dir (the system's
// temporary directory if empty).
type Spool struct {
	Dir string
}

// Spool writes r to a new file, readable by its owner only, and returns its
// path, its size and a function that removes it.
func (s Spool) Spool(_ context.Context, r io.Reader) (string, int64, func(), error) {
	if s.Dir != "" {
		if err := os.MkdirAll(s.Dir, 0o700); err != nil {
			return "", 0, nil, fmt.Errorf("spool directory: %w", err)
		}
	}
	f, err := os.CreateTemp(s.Dir, "upload-*")
	if err != nil {
		return "", 0, nil, fmt.Errorf("spool file: %w", err)
	}
	remove := func() { _ = os.Remove(f.Name()) }
	n, err := io.Copy(f, r)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		remove()
		return "", 0, nil, fmt.Errorf("receiving the file: %w", err)
	}
	return f.Name(), n, remove, nil
}

// Clean removes the files an earlier run left in Dir: uploads that were on
// their way when it ended. It does nothing without a Dir, which would be
// the system's shared temporary directory.
func (s Spool) Clean() error {
	if s.Dir == "" {
		return nil
	}
	left, err := filepath.Glob(filepath.Join(s.Dir, "upload-*"))
	if err != nil {
		return err
	}
	var errs []error
	for _, f := range left {
		if err := os.Remove(f); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

var _ domain.SaveDir = SaveDir{}

// SaveDir saves downloads in directories of this host.
type SaveDir struct{}

// Check fails unless dir is a directory.
func (SaveDir) Check(dir string) error {
	fi, err := os.Stat(dir)
	if err != nil {
		return &domain.Error{Kind: domain.ErrInvalidInput, Msg: dir + " does not exist or is unreadable", Cause: err}
	}
	if !fi.IsDir() {
		return domain.Invalidf("%s is not a directory", dir)
	}
	return nil
}

// Find returns the file "<stem>.<ext>" in dir (ext without a dot), or "".
func (SaveDir) Find(dir, stem string) (string, error) {
	des, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	for _, de := range des {
		ext, ok := strings.CutPrefix(de.Name(), stem+".")
		if ok && ext != "" && !strings.Contains(ext, ".") && !de.IsDir() {
			return filepath.Join(dir, de.Name()), nil
		}
	}
	return "", nil
}

// Create opens the hidden partial file ".<name>.part" in dir.
func (SaveDir) Create(dir, name string) (domain.PartialFile, error) {
	if name == "" || strings.ContainsAny(name, `/\`) || name == "." || name == ".." {
		return nil, domain.Invalidf("bad file name %q", name)
	}
	part := filepath.Join(dir, "."+name+".part")
	f, err := os.OpenFile(part, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return nil, err
	}
	return &partial{f: f, final: filepath.Join(dir, name)}, nil
}

type partial struct {
	f     *os.File
	final string
	done  bool
}

func (p *partial) Write(b []byte) (int, error) { return p.f.Write(b) }

func (p *partial) Commit() (string, error) {
	if p.done {
		return p.final, nil
	}
	p.done = true
	err := p.f.Close()
	if err == nil {
		err = os.Rename(p.f.Name(), p.final)
	}
	if err != nil {
		_ = os.Remove(p.f.Name())
		return "", err
	}
	return p.final, nil
}

func (p *partial) Abort() {
	if p.done {
		return
	}
	p.done = true
	_ = p.f.Close()
	_ = os.Remove(p.f.Name())
}
