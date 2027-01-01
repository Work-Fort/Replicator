package service

import (
	"archive/zip"
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"image/jpeg"
	"image/png"
	"io"
	"regexp"
)

// unknownType is the type of bytes that confirm no other.
const unknownType = "application/octet-stream"

// detectContentType says what a stored file is, by its bytes only. A type
// that a link may show in place (inlineTypes) needs the file's structure to
// fit, not just its first bytes. Whatever is not recognised is unknownType.
func detectContentType(r io.ReaderAt, size int64) string {
	all := func() io.Reader { return io.NewSectionReader(r, 0, size) }
	head := make([]byte, 512)
	n, _ := io.ReadFull(all(), head)
	head = head[:n]
	switch {
	case bytes.HasPrefix(head, []byte("\x89PNG\r\n\x1a\n")):
		if _, err := png.DecodeConfig(all()); err == nil {
			return "image/png"
		}
	case bytes.HasPrefix(head, []byte("\xff\xd8\xff")):
		if _, err := jpeg.DecodeConfig(all()); err == nil {
			return "image/jpeg"
		}
	case len(head) >= 12 && string(head[4:8]) == "ftyp":
		if isMP4(r, size) {
			return "video/mp4"
		}
	case bytes.HasPrefix(head, []byte("PK\x03\x04")):
		if is3MF(r, size) {
			return "model/3mf"
		}
	case bytes.HasPrefix(head, []byte("ISO-10303-21;")):
		return "model/step"
	case isSTL(r, size, head):
		return "model/stl"
	case isGCode(all()):
		return "text/x.gcode"
	}
	return unknownType
}

// isMP4 reports whether the file is a row of whole MP4 boxes that starts with
// the type of an MP4 video and has a movie in it.
func isMP4(r io.ReaderAt, size int64) bool {
	const maxBoxes = 100_000
	movie := false
	at := int64(0)
	for range maxBoxes {
		if at == size {
			return movie
		}
		var h [16]byte
		if n, _ := r.ReadAt(h[:], at); n < 8 {
			return false
		}
		length, header := int64(binary.BigEndian.Uint32(h[:4])), int64(8)
		switch length {
		case 0: // up to the end of the file
			length = size - at
		case 1: // a 64-bit length follows
			length, header = int64(binary.BigEndian.Uint64(h[8:])), 16
		}
		if length < header || length > size-at {
			return false
		}
		switch string(h[4:8]) {
		case "ftyp":
			switch string(h[8:12]) {
			case "isom", "iso2", "iso4", "iso5", "iso6", "mp41", "mp42", "avc1", "M4V ":
			default:
				return false
			}
		case "moov":
			movie = true
		}
		at += length
	}
	return false
}

// budgetReader fails once more than left bytes were read, so that a hostile
// archive cannot fill the memory with its directory.
type budgetReader struct {
	r    io.ReaderAt
	left int
}

func (b *budgetReader) ReadAt(p []byte, off int64) (int, error) {
	if b.left -= len(p); b.left < 0 {
		return 0, errors.New("too much to read")
	}
	return b.r.ReadAt(p, off)
}

func is3MF(r io.ReaderAt, size int64) bool {
	z, err := zip.NewReader(&budgetReader{r, 4 << 20}, size)
	if err != nil {
		return false
	}
	types, model := false, false
	for _, f := range z.File {
		types = types || f.Name == "[Content_Types].xml"
		model = model || f.Name == "3D/3dmodel.model"
	}
	return types && model
}

// isSTL knows a binary STL by its length, which follows from its number of
// triangles, and a text one by its first and last words.
func isSTL(r io.ReaderAt, size int64, head []byte) bool {
	if len(head) >= 84 && size == 84+50*int64(binary.LittleEndian.Uint32(head[80:84])) {
		return true
	}
	if !bytes.HasPrefix(head, []byte("solid")) || !bytes.Contains(head, []byte("facet normal")) {
		return false
	}
	tail := make([]byte, min(size, 512))
	n, _ := r.ReadAt(tail, size-int64(len(tail)))
	return bytes.Contains(tail[:n], []byte("endsolid"))
}

var gcodeCommand = regexp.MustCompile(`^[GMT][0-9]+(\.[0-9]+)?([ \t;*]|$)`)

// isGCode reports whether the first line that is no comment is a G-code
// command. The comments before it can be long: they hold the previews.
func isGCode(r io.Reader) bool {
	lines := bufio.NewScanner(io.LimitReader(r, 4<<20))
	for lines.Scan() {
		line := bytes.TrimSpace(lines.Bytes())
		if bytes.IndexByte(line, 0) >= 0 {
			return false
		}
		if len(line) > 0 && line[0] != ';' {
			return gcodeCommand.Match(line)
		}
	}
	return false
}
