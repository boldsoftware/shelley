package server

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
)

// probeHasVideo reports whether the media at path has a video stream. It
// reads the WebM and MP4 files Shelley's clients record itself, so that
// dictation works without FFmpeg, and asks ffprobe about anything else.
func probeHasVideo(ctx context.Context, path string, run mediaCommandRunner) (bool, error) {
	if video, known, err := sniffHasVideo(path); err != nil || known {
		return video, err
	}
	out, err := run(ctx, "ffprobe", "-v", "error", "-show_entries", "stream=codec_type", "-of", "json", path)
	if err != nil {
		return false, err
	}
	var probe struct {
		Streams []struct {
			CodecType string `json:"codec_type"`
		} `json:"streams"`
	}
	if err := json.Unmarshal(out, &probe); err != nil {
		return false, fmt.Errorf("parse ffprobe output: %w", err)
	}
	for _, stream := range probe.Streams {
		if stream.CodecType == "video" {
			return true, nil
		}
	}
	return false, nil
}

// sniffHasVideo reports whether the WebM or MP4 file at path has a video
// track. known is false unless the file is laid out as Shelley's clients
// record it, so that anything else is left to ffprobe.
func sniffHasVideo(path string) (video, known bool, err error) {
	f, err := os.Open(path)
	if err != nil {
		return false, false, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return false, false, err
	}
	var magic [12]byte
	if _, err := f.ReadAt(magic[:], 0); err != nil && !errors.Is(err, io.EOF) {
		return false, false, err
	}
	switch {
	case bytes.HasPrefix(magic[:], []byte{0x1a, 0x45, 0xdf, 0xa3}):
		// A recorder writes WebM tracks before any media, so they're near
		// the start.
		n := info.Size()
		if n > 1<<20 {
			n = 1 << 20
		}
		head := make([]byte, n)
		if _, err := f.ReadAt(head, 0); err != nil && !errors.Is(err, io.EOF) {
			return false, false, err
		}
		video, known = webmHasVideo(head)
	case string(magic[4:8]) == "ftyp":
		if mp4Brands[string(magic[8:12])] {
			video, known = mp4HasVideo(f, info.Size())
		}
	}
	return video, known, nil
}

// Matroska element IDs, as WebM uses them.
const (
	ebmlHeader    = 0x1a45dfa3
	ebmlDocType   = 0x4282
	ebmlSegment   = 0x18538067
	ebmlTracks    = 0x1654ae6b
	ebmlTrack     = 0xae
	ebmlTrackType = 0x83
	ebmlCluster   = 0x1f43b675
)

// webmHasVideo reads the track types from the start of a WebM file.
func webmHasVideo(b []byte) (video, known bool) {
	// The EBML header, then the Segment holding everything else.
	id, header, b, ok := ebmlNext(b)
	if !ok || id != ebmlHeader || !webmDocType(header) {
		return false, false
	}
	id, segment, _, _ := ebmlNext(b)
	if id != ebmlSegment {
		return false, false
	}
	for len(segment) > 0 {
		id, data, rest, ok := ebmlNext(segment)
		if !ok || id == ebmlCluster {
			return false, false
		}
		if id == ebmlTracks {
			return webmTracks(data)
		}
		segment = rest
	}
	return false, false
}

// webmDocType says whether an EBML header is WebM's.
func webmDocType(b []byte) bool {
	for len(b) > 0 {
		id, data, rest, ok := ebmlNext(b)
		if !ok {
			return false
		}
		if id == ebmlDocType {
			return string(data) == "webm"
		}
		b = rest
	}
	return false
}

// webmTracks reads the track types in a Tracks element, each of which must
// be audio or video.
func webmTracks(b []byte) (video, known bool) {
	for len(b) > 0 {
		id, track, rest, ok := ebmlNext(b)
		if !ok {
			return false, false
		}
		b = rest
		if id != ebmlTrack {
			continue
		}
		var typ byte // 1 is video, 2 audio.
		for len(track) > 0 {
			id, data, rest, ok := ebmlNext(track)
			if !ok {
				return false, false
			}
			track = rest
			if id == ebmlTrackType {
				if typ != 0 || len(data) != 1 || data[0] != 1 && data[0] != 2 {
					return false, false
				}
				typ = data[0]
			}
		}
		if typ == 0 {
			return false, false
		}
		video = video || typ == 1
		known = true
	}
	return video, known
}

// ebmlNext splits off the element at the start of b. An element of unknown
// size, as a live recording's Segment and Clusters are, or one that runs
// past the end of b holds the rest of b; ok is false if it isn't the
// outermost one.
func ebmlNext(b []byte) (id uint64, data, rest []byte, ok bool) {
	id, n, _ := ebmlVint(b, true)
	if n == 0 {
		return 0, nil, nil, false
	}
	size, m, unknown := ebmlVint(b[n:], false)
	if m == 0 {
		return 0, nil, nil, false
	}
	b = b[n+m:]
	if unknown || size > uint64(len(b)) {
		return id, b, nil, id == ebmlSegment
	}
	return id, b[:size], b[size:], true
}

// ebmlVint reads an EBML variable-length integer of n bytes, keeping its
// length marker for an element ID. unknown says all its bits were ones.
func ebmlVint(b []byte, marker bool) (v uint64, n int, unknown bool) {
	if len(b) == 0 || b[0] == 0 {
		return 0, 0, false
	}
	n = 1
	for b[0]&(0x80>>(n-1)) == 0 {
		n++
	}
	if len(b) < n {
		return 0, 0, false
	}
	v = uint64(b[0])
	if !marker {
		v &= 0xff >> n
	}
	unknown = v == 0xff>>n
	for _, c := range b[1:n] {
		v = v<<8 | uint64(c)
		unknown = unknown && c == 0xff
	}
	return v, n, unknown && !marker
}

// mp4Brands are the major brands of the MP4 files Shelley's clients
// record.
var mp4Brands = map[string]bool{"M4A ": true, "M4V ": true, "mp41": true, "mp42": true, "isom": true, "iso5": true, "iso6": true}

// mp4HasVideo reads the handlers of the tracks in an MP4 file of the given
// size: a track handled as "vide" is video. Any box a recorder wouldn't
// write, such as cover art, which ffprobe takes for video, makes it unknown.
func mp4HasVideo(f io.ReaderAt, size int64) (video, known bool) {
	w := &mp4Walker{f: f, budget: 1000}
	var moov mp4Box
	w.each(0, size, func(b mp4Box) bool {
		if b.typ == "moov" {
			moov = b
			return false
		}
		return true
	})
	if moov.typ == "" {
		return false, false
	}
	tracks := 0
	ok := w.each(moov.start, moov.end, func(b mp4Box) bool {
		switch b.typ {
		case "mvhd", "mvex":
			return true
		case "udta":
			return w.plainMetadata(b)
		case "meta":
			// Android notes its version here.
			return w.plainMetadata(b) &&
				w.handler(b, "keys", "ilst") == "mdta"
		case "trak":
			var mdia mp4Box
			if !w.only(b, &mdia, "mdia", "tkhd", "edts") {
				return false
			}
			switch w.handler(mdia, "mdhd", "minf") {
			case "vide":
				video = true
			case "soun":
			default:
				return false
			}
			tracks++
			return true
		}
		return false
	})
	return video, ok && tracks > 0
}

// mp4Box is an MP4 box: its type, and where its data starts and ends.
type mp4Box struct {
	typ        string
	start, end int64
}

// mp4Walker reads MP4 boxes, but only so many.
type mp4Walker struct {
	f      io.ReaderAt
	budget int
}

// each calls fn with each box from offset start to end, until fn returns
// false. It reports whether it got to end.
func (w *mp4Walker) each(start, end int64, fn func(mp4Box) bool) bool {
	for off := start; off < end; {
		w.budget--
		if w.budget < 0 || end-off < 8 {
			return false
		}
		var h [16]byte
		if _, err := w.f.ReadAt(h[:8], off); err != nil {
			return false
		}
		size, header := uint64(binary.BigEndian.Uint32(h[:4])), int64(8)
		switch size {
		case 0: // to the end
			size = uint64(end - off)
		case 1: // a 64-bit size follows
			if _, err := w.f.ReadAt(h[8:], off+8); err != nil {
				return false
			}
			size, header = binary.BigEndian.Uint64(h[8:]), 16
		}
		if size < uint64(header) || size > uint64(end-off) {
			return false
		}
		if !fn(mp4Box{string(h[4:8]), off + header, off + int64(size)}) {
			return false
		}
		off += int64(size)
	}
	return true
}

// handler returns the handler type of the hdlr box in parent, or "" if
// parent holds anything but it and boxes of the other types.
func (w *mp4Walker) handler(parent mp4Box, others ...string) string {
	var hdlr mp4Box
	if !w.only(parent, &hdlr, "hdlr", others...) {
		return ""
	}
	// Version and flags, a reserved word, then the handler type.
	var b [12]byte
	if hdlr.end-hdlr.start < 12 {
		return ""
	}
	if _, err := w.f.ReadAt(b[:], hdlr.start); err != nil {
		return ""
	}
	return string(b[8:12])
}

// only finds the one box of type typ in parent, which may also hold boxes
// of the other types.
func (w *mp4Walker) only(parent mp4Box, box *mp4Box, typ string, others ...string) bool {
	n := 0
	ok := w.each(parent.start, parent.end, func(b mp4Box) bool {
		if b.typ == typ {
			*box = b
			n++
			return true
		}
		return slices.Contains(others, b.typ)
	})
	return ok && n == 1
}

// plainMetadata says whether a metadata box is small and holds no cover
// art, which ffprobe takes for video.
func (w *mp4Walker) plainMetadata(b mp4Box) bool {
	if b.end-b.start > 4096 {
		return false
	}
	data := make([]byte, b.end-b.start)
	if _, err := w.f.ReadAt(data, b.start); err != nil {
		return false
	}
	return !bytes.Contains(data, []byte("covr")) && !bytes.Contains(data, []byte("artwork"))
}
