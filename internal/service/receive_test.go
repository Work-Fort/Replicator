package service

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// receiveFixture is a ReceiveService over a stub printer and a stub spooler
// that share one journal.
type receiveFixture struct {
	printer *stubPrinter
	spool   *stubSpooler
	receive *ReceiveService
}

func newReceiveFixture() *receiveFixture {
	p := newStubPrinter()
	sp := &stubSpooler{log: p.log}
	var spooler domain.Spooler = sp
	var uploads domain.FileUploader = p
	return &receiveFixture{printer: p, spool: sp, receive: NewReceiveService(newPrints(p), uploads, spooler)}
}

func TestReceive(t *testing.T) {
	const gcode = "G28\nG1 X10 Y10\n"
	uploadRefused := errors.New("replicator: upload: HTTP 500")
	diskFull := errors.New("receiving the file: write /var/spool/replicator/upload-1: no space left on device")

	for _, tc := range []struct {
		name    string
		fixture func(*receiveFixture)
		body    io.Reader
		file    string

		wantSize     int64
		wantErr      error
		wantPublic   string
		wantCalls    []string
		wantProgress [][2]int64
		wantRemoved  int
	}{
		{
			name: "spooled, checked, uploaded, removed", body: strings.NewReader(gcode), file: "bracket.gcode",
			fixture:      func(f *receiveFixture) { f.printer.uploadSteps = [][2]int64{{8, 15}, {12, 15}, {15, 15}} },
			wantSize:     int64(len(gcode)),
			wantCalls:    []string{"spool", "status", "upload " + spoolPath + " as bracket.gcode", "remove"},
			wantProgress: [][2]int64{{8, 15}, {12, 15}, {15, 15}},
			wantRemoved:  1,
		},
		{
			name: "a name with spaces", body: strings.NewReader(gcode), file: "plate 1 (v2).gcode",
			wantSize:    int64(len(gcode)),
			wantCalls:   []string{"spool", "status", "upload " + spoolPath + " as plate 1 (v2).gcode", "remove"},
			wantRemoved: 1,
		},
		{
			name: "printing another file: uploaded", body: strings.NewReader(gcode), file: "bracket.gcode",
			fixture: func(f *receiveFixture) {
				f.printer.states, f.printer.sub, f.printer.file = []domain.MachineState{domain.StatePrinting}, domain.SubPrinting, "lid.gcode"
			},
			wantSize:    int64(len(gcode)),
			wantCalls:   []string{"spool", "status", "upload " + spoolPath + " as bracket.gcode", "remove"},
			wantRemoved: 1,
		},
		{
			name: "the file being printed: nothing uploaded, the file removed", body: strings.NewReader(gcode), file: "bracket.gcode",
			fixture: func(f *receiveFixture) {
				f.printer.states, f.printer.sub, f.printer.file = []domain.MachineState{domain.StatePrinting}, domain.SubPrinting, "bracket.gcode"
			},
			wantSize: int64(len(gcode)),
			wantErr:  domain.ErrBusy, wantPublic: "refusing to replace bracket.gcode: it is being printed",
			// One check.
			wantCalls:   []string{"spool", "status", "remove"},
			wantRemoved: 1,
		},
		{
			name: "the printer is busy: nothing uploaded, the file removed", body: strings.NewReader(gcode), file: "bracket.gcode",
			fixture: func(f *receiveFixture) {
				f.printer.states = []domain.MachineState{domain.StateUpdating}
			},
			wantSize: int64(len(gcode)),
			wantErr:  domain.ErrBusy, wantPublic: "printer is busy (updating )",
			wantCalls:   []string{"spool", "status", "remove"},
			wantRemoved: 1,
		},
		{
			name: "the status cannot be read: nothing uploaded, the file removed", body: strings.NewReader(gcode), file: "bracket.gcode",
			fixture:  func(f *receiveFixture) { f.printer.statusErr = domain.ErrConnectionLost },
			wantSize: int64(len(gcode)),
			wantErr:  domain.ErrConnectionLost, wantPublic: "the printer connection was lost during the request",
			wantCalls:   []string{"spool", "status", "remove"},
			wantRemoved: 1,
		},
		{
			name: "an empty file: the printer is not asked", body: strings.NewReader(""), file: "bracket.gcode",
			wantErr: domain.ErrInvalidInput, wantPublic: "bracket.gcode is empty",
			wantCalls:   []string{"spool", "remove"},
			wantRemoved: 1,
		},
		{
			name: "a name with a slash: nothing is read", body: strings.NewReader(gcode), file: "jobs/bracket.gcode",
			wantErr: domain.ErrInvalidInput, wantPublic: `file name "jobs/bracket.gcode": want a plain file name`,
			wantCalls: nil,
		},
		{
			name: "a name that climbs out: nothing is read", body: strings.NewReader(gcode), file: "../bracket.gcode",
			wantErr: domain.ErrInvalidInput, wantPublic: `file name "../bracket.gcode": want a plain file name`,
			wantCalls: nil,
		},
		{
			name: "a name with a backslash: nothing is read", body: strings.NewReader(gcode), file: `jobs\bracket.gcode`,
			wantErr: domain.ErrInvalidInput, wantPublic: `file name "jobs\\bracket.gcode": want a plain file name`,
			wantCalls: nil,
		},
		{
			name: "no name: nothing is read", body: strings.NewReader(gcode), file: "",
			wantErr: domain.ErrInvalidInput, wantPublic: `file name "": want a plain file name`,
			wantCalls: nil,
		},
		{
			name: "the spool fails: the printer is not asked", body: strings.NewReader(gcode), file: "bracket.gcode",
			fixture: func(f *receiveFixture) { f.spool.err = diskFull },
			wantErr: diskFull, wantPublic: domain.InternalMessage,
			wantCalls: []string{"spool"},
		},
		{
			name: "the client's stream breaks: the printer is not asked", file: "bracket.gcode",
			body:    io.MultiReader(strings.NewReader("G28\n"), iotest.ErrReader(io.ErrUnexpectedEOF)),
			wantErr: io.ErrUnexpectedEOF, wantPublic: domain.InternalMessage,
			wantCalls: []string{"spool"},
		},
		{
			name: "the upload fails: the file is removed", body: strings.NewReader(gcode), file: "bracket.gcode",
			fixture: func(f *receiveFixture) {
				f.printer.uploadSteps, f.printer.uploadErr = [][2]int64{{8, 15}}, uploadRefused
			},
			wantSize: int64(len(gcode)),
			wantErr:  uploadRefused, wantPublic: domain.InternalMessage,
			wantCalls:    []string{"spool", "status", "upload " + spoolPath + " as bracket.gcode", "remove"},
			wantProgress: [][2]int64{{8, 15}},
			wantRemoved:  1,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newReceiveFixture()
			if tc.fixture != nil {
				tc.fixture(f)
			}
			var progress [][2]int64
			size, err := f.receive.Receive(context.Background(), tc.body, tc.file, func(sent, total int64) {
				progress = append(progress, [2]int64{sent, total})
			})
			checkErr(t, err, tc.wantErr, tc.wantPublic)
			if size != tc.wantSize {
				t.Errorf("size %d, want %d", size, tc.wantSize)
			}
			checkCalls(t, "calls", f.printer.log.all(), tc.wantCalls)
			if !slices.Equal(progress, tc.wantProgress) {
				t.Errorf("progress %v, want %v", progress, tc.wantProgress)
			}
			if n := f.spool.removals(); n != tc.wantRemoved {
				t.Errorf("the spooled file was removed %d times, want %d", n, tc.wantRemoved)
			}
		})
	}
}

// What is uploaded is the file as it was spooled.
func TestReceiveSpoolsTheStream(t *testing.T) {
	f := newReceiveFixture()
	body := strings.Repeat("G1 X10 Y10\n", 1000)
	size, err := f.receive.Receive(context.Background(), iotest.OneByteReader(strings.NewReader(body)), "bracket.gcode", nil)
	if err != nil {
		t.Fatal(err)
	}
	if size != int64(len(body)) || string(f.spool.kept) != body {
		t.Errorf("size %d, spooled %d bytes, want the %d of the stream", size, len(f.spool.kept), len(body))
	}
	if ups := f.printer.uploads(); len(ups) != 1 || ups[0] != (upload{spoolPath, "bracket.gcode"}) {
		t.Errorf("uploads %+v, want the spooled file as bracket.gcode", ups)
	}
}

// A nil progress function is allowed.
func TestReceiveWithoutProgress(t *testing.T) {
	f := newReceiveFixture()
	f.printer.uploadSteps = [][2]int64{{2, 4}, {4, 4}}
	size, err := f.receive.Receive(context.Background(), strings.NewReader("G28\n"), "bracket.gcode", nil)
	if err != nil || size != 4 {
		t.Fatalf("size %d, err %v", size, err)
	}
	if n := f.spool.removals(); n != 1 {
		t.Errorf("the spooled file was removed %d times, want once", n)
	}
}
