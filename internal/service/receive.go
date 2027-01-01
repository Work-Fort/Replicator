package service

import (
	"context"
	"io"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// ReceiveService takes a file a client sends and passes it on to the
// printer. It is the daemon's side of an upload: the client streams the
// G-code to the daemon, and the daemon uploads it.
type ReceiveService struct {
	prints  *PrintService
	uploads domain.FileUploader
	spool   domain.Spooler
}

// NewReceiveService returns a ReceiveService that checks the printer with
// prints, keeps the incoming file with spool and sends it with uploads.
func NewReceiveService(prints *PrintService, uploads domain.FileUploader, spool domain.Spooler) *ReceiveService {
	return &ReceiveService{prints: prints, uploads: uploads, spool: spool}
}

// Receive reads the file from r and uploads it to the printer's internal
// storage as name. progress, if set, is called as the bytes go out to the
// printer. It returns the file's size. It uploads while the printer prints,
// but not over the file being printed (see PrintService.CheckUpload).
func (s *ReceiveService) Receive(ctx context.Context, r io.Reader, name string, progress func(sent, size int64)) (int64, error) {
	if name == "" || name != baseName(name) {
		return 0, domain.Invalidf("file name %q: want a plain file name", name)
	}
	// The whole file is taken in first: the printer wants its checksum
	// before the first byte, and the client is answered once, after it has
	// sent everything.
	path, size, remove, err := s.spool.Spool(ctx, r)
	if err != nil {
		return 0, err
	}
	defer remove()
	if size == 0 {
		return 0, domain.Invalidf("%s is empty", name)
	}
	if err := s.prints.CheckUpload(ctx, name); err != nil {
		return size, err
	}
	err = s.uploads.UploadFile(ctx, path, name, &domain.UploadOptions{Progress: func(sent, total int64) bool {
		if progress != nil {
			progress(sent, total)
		}
		return true
	}})
	return size, err
}

// baseName is the last element of a slash- or backslash-separated name.
func baseName(name string) string {
	for i := len(name) - 1; i >= 0; i-- {
		if name[i] == '/' || name[i] == '\\' {
			return name[i+1:]
		}
	}
	return name
}
