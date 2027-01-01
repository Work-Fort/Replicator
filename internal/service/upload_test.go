package service

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// stubLocal is the host's files as a table: path to size. Any other path
// fails with err.
type stubLocal struct {
	sizes map[string]int64
	err   error
	asked []string
}

func (l *stubLocal) Size(_ context.Context, path string) (int64, error) {
	l.asked = append(l.asked, path)
	if n, ok := l.sizes[path]; ok {
		return n, nil
	}
	return 0, l.err
}

// stubStatus answers every status request with the same state.
type stubStatus struct {
	state domain.MachineState
	file  string // the file being printed
	err   error
}

func (s stubStatus) Status(context.Context) (*domain.Status, error) {
	if s.err != nil {
		return nil, s.err
	}
	st := &domain.Status{MachineStatus: domain.MachineStatus{Status: s.state}}
	st.PrintStatus.Filename = s.file
	return st, nil
}

func (s stubStatus) LatestStatus(context.Context) *domain.Status { return nil }

// stubUploads records uploads and reports each as two chunks of progress.
type stubUploads struct {
	uploads []upload
	err     error
}

func (u *stubUploads) UploadFile(_ context.Context, path, name string, opts *domain.UploadOptions) error {
	u.uploads = append(u.uploads, upload{path, name})
	if u.err != nil {
		return u.err
	}
	if opts != nil && opts.Progress != nil {
		opts.Progress(50, 100)
		opts.Progress(100, 100)
	}
	return nil
}

// newUploadService returns a JobService that has only the ports Upload
// uses: the local files, the printer's status (for the idle check) and the
// uploader.
func newUploadService(local domain.LocalFiles, status domain.StatusReader, uploads domain.FileUploader) *JobService {
	return NewJobService(JobConfig{Prints: NewPrintService(PrintConfig{Status: status}), Local: local, Uploads: uploads})
}

// Upload asks the Local port about the file (it never looks at the file
// system itself), then checks the printer takes it, then uploads.
func TestUpload(t *testing.T) {
	const gcode = "/work/out/bracket.gcode"
	var (
		missing    = domain.Invalidf("file /work/out/none.gcode does not exist or is unreadable")
		statusErr  = domain.ErrConnectionLost
		refusedErr = errors.New("replicator: upload: HTTP 500")
	)
	for _, tc := range []struct {
		name         string
		path, as     string
		local        stubLocal
		status       stubStatus
		uploadErr    error
		wantErr      error  // matched with errors.Is; nil: no error
		wantPublic   string // the client's text of the error
		want         Uploaded
		wantAsked    []string
		wantUploads  []upload
		wantProgress int
	}{
		{name: "file's own name", path: gcode,
			local: stubLocal{sizes: map[string]int64{gcode: 100}}, status: stubStatus{state: domain.StateIdle},
			want: Uploaded{Name: "bracket.gcode", Bytes: 100}, wantAsked: []string{gcode},
			wantUploads: []upload{{gcode, "bracket.gcode"}}, wantProgress: 2},
		{name: "another name", path: gcode, as: "plate 1.gcode",
			local: stubLocal{sizes: map[string]int64{gcode: 100}}, status: stubStatus{state: domain.StateIdle},
			want: Uploaded{Name: "plate 1.gcode", Bytes: 100}, wantAsked: []string{gcode},
			wantUploads: []upload{{gcode, "plate 1.gcode"}}, wantProgress: 2},
		{name: "relative path: Local is not asked", path: "out/bracket.gcode",
			local: stubLocal{sizes: map[string]int64{"out/bracket.gcode": 100}}, status: stubStatus{state: domain.StateIdle},
			wantErr: domain.ErrInvalidInput, wantPublic: `path "out/bracket.gcode" must be absolute`},
		{name: "Local's error is returned as it is", path: "/work/out/none.gcode",
			local: stubLocal{err: missing}, status: stubStatus{state: domain.StateIdle},
			wantErr: missing, wantPublic: "file /work/out/none.gcode does not exist or is unreadable",
			wantAsked: []string{"/work/out/none.gcode"}},
		{name: "printing another file: uploaded", path: gcode,
			local: stubLocal{sizes: map[string]int64{gcode: 100}}, status: stubStatus{state: domain.StatePrinting, file: "lid.gcode"},
			want: Uploaded{Name: "bracket.gcode", Bytes: 100}, wantAsked: []string{gcode},
			wantUploads: []upload{{gcode, "bracket.gcode"}}, wantProgress: 2},
		{name: "the name of the file being printed: nothing uploaded", path: gcode, as: "lid.gcode",
			local: stubLocal{sizes: map[string]int64{gcode: 100}}, status: stubStatus{state: domain.StatePrinting, file: "lid.gcode"},
			wantErr: domain.ErrBusy, wantPublic: "refusing to replace lid.gcode: it is being printed",
			want: Uploaded{Name: "lid.gcode", Bytes: 100}, wantAsked: []string{gcode}},
		{name: "printer busy: nothing uploaded", path: gcode,
			local: stubLocal{sizes: map[string]int64{gcode: 100}}, status: stubStatus{state: domain.StateHoming},
			wantErr: domain.ErrBusy, wantPublic: "printer is busy (homing )",
			want: Uploaded{Name: "bracket.gcode", Bytes: 100}, wantAsked: []string{gcode}},
		{name: "status fails: nothing uploaded", path: gcode,
			local: stubLocal{sizes: map[string]int64{gcode: 100}}, status: stubStatus{err: statusErr},
			wantErr: statusErr, wantPublic: "the printer connection was lost during the request",
			want: Uploaded{Name: "bracket.gcode", Bytes: 100}, wantAsked: []string{gcode}},
		{name: "upload fails", path: gcode,
			local: stubLocal{sizes: map[string]int64{gcode: 100}}, status: stubStatus{state: domain.StateIdle},
			uploadErr: refusedErr, wantErr: refusedErr, wantPublic: domain.InternalMessage,
			want: Uploaded{Name: "bracket.gcode", Bytes: 100}, wantAsked: []string{gcode},
			wantUploads: []upload{{gcode, "bracket.gcode"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			local, uploads := &tc.local, &stubUploads{err: tc.uploadErr}
			svc := newUploadService(local, tc.status, uploads)
			progress := 0
			got, err := svc.Upload(context.Background(), tc.path, tc.as, func(name string, sent, size int64) {
				progress++
				if name != tc.want.Name || size != 100 || sent > size {
					t.Errorf("progress(%q, %d, %d)", name, sent, size)
				}
			})
			if tc.wantErr == nil {
				if err != nil {
					t.Fatal(err)
				}
			} else {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("err %v, want %v", err, tc.wantErr)
				}
				if msg := domain.PublicMessage(err); msg != tc.wantPublic {
					t.Errorf("public message %q, want %q", msg, tc.wantPublic)
				}
			}
			if got != tc.want {
				t.Errorf("got %+v, want %+v", got, tc.want)
			}
			if !slices.Equal(local.asked, tc.wantAsked) {
				t.Errorf("Local asked about %q, want %q", local.asked, tc.wantAsked)
			}
			if !slices.Equal(uploads.uploads, tc.wantUploads) {
				t.Errorf("uploads %+v, want %+v", uploads.uploads, tc.wantUploads)
			}
			if progress != tc.wantProgress {
				t.Errorf("%d progress calls, want %d", progress, tc.wantProgress)
			}
		})
	}
}

// A nil progress function is allowed.
func TestUploadWithoutProgress(t *testing.T) {
	const gcode = "/work/out/bracket.gcode"
	uploads := &stubUploads{}
	svc := newUploadService(&stubLocal{sizes: map[string]int64{gcode: 100}}, stubStatus{state: domain.StateIdle}, uploads)
	got, err := svc.Upload(context.Background(), gcode, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if want := (Uploaded{Name: "bracket.gcode", Bytes: 100}); got != want || len(uploads.uploads) != 1 {
		t.Errorf("got %+v after %d uploads, want %+v after 1", got, len(uploads.uploads), want)
	}
}
