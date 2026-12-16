package server

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"shelley.exe.dev/db"
)

// clientRecordings are laid out as Shelley's clients record, copied from
// real recordings as far as the sniffer reads them, with the media left
// out: WebMs from Chrome's MediaRecorder, which the web UI uses;
// fragmented MP4s from Safari and the Mac app; M4As from the iOS app (moov
// first), the Mac app (moov last), and Android's MPEG4Writer; and the Mac
// app's exported screen recordings.
var clientRecordings = map[string]struct {
	data  []byte
	video bool
}{
	"chrome-audio.webm":      {chromeWebM(opusTrack), false},
	"chrome-screen-vp8.webm": {chromeWebM(chromeVideoTrack("V_VP8"), opusTrack), true},
	"chrome-screen-vp9.webm": {chromeWebM(chromeVideoTrack("V_VP9"), opusTrack), true},
	"fragmented-audio.mp4":   {fragmentedMP4(trak("soun", false)), false},
	"fragmented-screen.mp4":  {fragmentedMP4(trak("vide", false), trak("soun", false)), true},
	"ios-dictation.m4a":      {appleM4A(true), false},
	"mac-voice.m4a":          {appleM4A(false), false},
	"mac-screen.mp4": {cat(ftyp("mp42", "isom", "mp41", "mp42"),
		box("moov", mvhd, trak("soun", true), trak("vide", true)), box("mdat")), true},
	"android.m4a": {cat(ftyp("mp42", "isom", "mp42"),
		box("moov", mvhd, box("meta", hdlr("mdta"), box("keys", []byte("mdtacom.android.version")), box("ilst", box("\x00\x00\x00\x01"))),
			trak("soun", false)),
		box("free"), mdat64()), false},
}

// mvhd is a movie header, with its fields zeroed.
var mvhd = box("mvhd", make([]byte, 100))

// cat concatenates.
func cat(b ...[]byte) []byte { return bytes.Join(b, nil) }

// mediaFile writes data to a file of its own named name.
func mediaFile(t *testing.T, name string, data []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestSniffHasVideo(t *testing.T) {
	for name, r := range clientRecordings {
		t.Run(name, func(t *testing.T) {
			path := mediaFile(t, name, r.data)
			video, known, err := sniffHasVideo(path)
			if err != nil || !known || video != r.video {
				t.Fatalf("sniffHasVideo = %v, %v, %v; want %v, true, nil", video, known, err, r.video)
			}
			// What it can read, it reads without FFmpeg.
			got, err := probeHasVideo(t.Context(), path, func(_ context.Context, name string, _ ...string) ([]byte, error) {
				return nil, fmt.Errorf("ran %s", name)
			})
			if err != nil || got != r.video {
				t.Fatalf("probeHasVideo = %v, %v; want %v", got, err, r.video)
			}
		})
	}
}

// Matroska element IDs.
var (
	mkvEBML        = []byte{0x1a, 0x45, 0xdf, 0xa3}
	mkvDocType     = []byte{0x42, 0x82}
	mkvSegment     = []byte{0x18, 0x53, 0x80, 0x67}
	mkvInfo        = []byte{0x15, 0x49, 0xa9, 0x66}
	mkvTracks      = []byte{0x16, 0x54, 0xae, 0x6b}
	mkvTrackEntry  = []byte{0xae}
	mkvTrackNumber = []byte{0xd7}
	mkvTrackType   = []byte{0x83}
	mkvCodecID     = []byte{0x86}
	mkvCluster     = []byte{0x1f, 0x43, 0xb6, 0x75}
)

// chromeWebM is a live WebM recording with the given TrackEntries, as
// Chrome writes it.
func chromeWebM(tracks ...[]byte) []byte {
	return cat(
		ebml(mkvEBML, ebml([]byte{0x42, 0x86}, []byte{1}), ebml([]byte{0x42, 0xf7}, []byte{1}), ebml([]byte{0x42, 0xf2}, []byte{4}),
			ebml([]byte{0x42, 0xf3}, []byte{8}), ebml(mkvDocType, []byte("webm")), ebml([]byte{0x42, 0x87}, []byte{4}), ebml([]byte{0x42, 0x85}, []byte{2})),
		ebmlUnsized(mkvSegment, ebml(mkvInfo, ebml([]byte{0x2a, 0xd7, 0xb1}, []byte{0x0f, 0x42, 0x40})), ebml(mkvTracks, tracks...), ebmlUnsized(mkvCluster, []byte("media"))),
	)
}

var opusTrack = ebml(mkvTrackEntry, ebml(mkvTrackNumber, []byte{1}), ebml([]byte{0x73, 0xc5}, []byte{7}),
	ebml(mkvTrackType, []byte{2}), ebml(mkvCodecID, []byte("A_OPUS")), ebml([]byte{0x63, 0xa2}), ebml([]byte{0xe1}))

func chromeVideoTrack(codec string) []byte {
	return ebml(mkvTrackEntry, ebml(mkvTrackNumber, []byte{2}), ebml([]byte{0x73, 0xc5}, []byte{7}),
		ebml(mkvTrackType, []byte{1}), ebml([]byte{0x55, 0xee}, []byte{0}), ebml(mkvCodecID, []byte(codec)), ebml([]byte{0xe0}))
}

func ftyp(major string, compatible ...string) []byte {
	return box("ftyp", []byte(major), make([]byte, 4), []byte(strings.Join(compatible, "")))
}

// trak is a track with the given handler, which may have an edit list.
func trak(handler string, edts bool) []byte {
	children := [][]byte{box("tkhd", make([]byte, 84))}
	if edts {
		children = append(children, box("edts", box("elst")))
	}
	return box("trak", append(children, box("mdia", box("mdhd", make([]byte, 24)), hdlr(handler), box("minf")))...)
}

// appleMetadata is the metadata Apple's and FFmpeg's writers add, which
// holds the items given.
func appleMetadata(items ...[]byte) []byte {
	return box("udta", box("meta", make([]byte, 4), hdlr("mdir"), box("ilst", items...)))
}

func fragmentedMP4(traks ...[]byte) []byte {
	moov := append([][]byte{mvhd}, traks...)
	moov = append(moov, box("mvex", box("trex")), appleMetadata())
	return cat(ftyp("iso5", "iso5", "iso6", "mp41"), box("moov", moov...),
		box("moof", box("mfhd"), box("traf")), box("mdat", []byte("media")), box("mfra"))
}

func appleM4A(moovFirst bool) []byte {
	moov := box("moov", mvhd, trak("soun", false), appleMetadata(box("----")))
	if moovFirst {
		return cat(ftyp("M4A ", "M4A ", "mp42", "isom"), moov, box("free"), box("mdat", []byte("media")))
	}
	return cat(ftyp("M4A ", "M4A ", "isom", "mp42"), box("mdat", []byte("media")), moov)
}

// mdat64 is an mdat box with a 64-bit size, as Android writes.
func mdat64() []byte {
	b := binary.BigEndian.AppendUint32(nil, 1)
	b = append(b, "mdat"...)
	b = binary.BigEndian.AppendUint64(b, 16+5)
	return append(b, "media"...)
}

// ebml is a Matroska element: its ID, then its size and data.
func ebml(id []byte, data ...[]byte) []byte {
	body := bytes.Join(data, nil)
	size := []byte{0x80 | byte(len(body))} // a 1-byte size, as Chrome writes
	if len(body) >= 0x7f {
		size = binary.BigEndian.AppendUint64(nil, uint64(len(body)))
		size[0] = 0x01 // an 8-byte size
	}
	return cat(id, size, body)
}

// ebmlUnsized is a Matroska element of unknown size, as a live recording
// writes its Segment and Clusters.
func ebmlUnsized(id []byte, data ...[]byte) []byte {
	return append(append(append([]byte{}, id...), 0x01, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff), bytes.Join(data, nil)...)
}

// webm is a live WebM recording whose tracks hold the given elements.
func webm(docType string, tracks ...[]byte) []byte {
	return append(
		ebml(mkvEBML, ebml(mkvDocType, []byte(docType))),
		ebmlUnsized(mkvSegment,
			ebml(mkvTracks, tracks...),
			ebmlUnsized(mkvCluster, []byte("media")),
		)...,
	)
}

// track is a WebM TrackEntry holding the given TrackTypes.
func track(types ...[]byte) []byte {
	var data [][]byte
	for _, tt := range types {
		data = append(data, ebml(mkvTrackType, tt))
	}
	return ebml(mkvTrackEntry, data...)
}

// box is an MP4 box.
func box(typ string, data ...[]byte) []byte {
	body := bytes.Join(data, nil)
	return append(append(binary.BigEndian.AppendUint32(nil, uint32(8+len(body))), typ...), body...)
}

// mp4 is an MP4 file whose moov holds the given boxes.
func mp4(moov ...[]byte) []byte { return mp4Brand("isom", moov...) }

func mp4Brand(brand string, moov ...[]byte) []byte {
	return bytes.Join([][]byte{box("ftyp", []byte(brand)), box("moov", moov...), box("mdat", []byte("media"))}, nil)
}

func hdlr(handler string) []byte {
	return box("hdlr", make([]byte, 8), []byte(handler), make([]byte, 13))
}

func mp4Track(handler string, extra ...[]byte) []byte {
	return box("trak", box("mdia", append([][]byte{hdlr(handler)}, extra...)...))
}

func TestSniffHasVideoUnknown(t *testing.T) {
	files := map[string][]byte{
		"empty":           nil,
		"text":            []byte("media"),
		"webm-ok":         webm("webm", track([]byte{2})), // for comparison
		"matroska":        webm("matroska", track([]byte{2})),
		"subtitles":       webm("webm", track([]byte{2}), track([]byte{17})),
		"no-track-type":   webm("webm", track([]byte{2}), track()),
		"two-track-types": webm("webm", track([]byte{2}, []byte{1})),
		"wide-track-type": webm("webm", track([]byte{0, 2})),
		"cluster-first":   cat(ebml(mkvEBML, ebml(mkvDocType, []byte("webm"))), ebmlUnsized(mkvSegment, ebmlUnsized(mkvCluster, []byte("media")))),
		"cut-webm":        webm("webm", track([]byte{2}))[:30],
		"mp4-ok":          mp4(box("mvhd"), mp4Track("soun")), // for comparison
		"no-moov":         box("ftyp", []byte("isom")),
		"no-tracks":       mp4(box("mvhd")),
		"timecode-track":  mp4(box("mvhd"), mp4Track("soun"), mp4Track("tmcd")),
		"cover-art":       coverArt,
		"3gp":             mp4Brand("3gp4", box("mvhd"), mp4Track("soun")),
		"android-meta-ok": mp4(box("mvhd"), box("meta", hdlr("mdta"), box("keys"), box("ilst")), mp4Track("soun")),
		"bare-meta":       mp4(box("mvhd"), mp4Track("soun"), box("meta")),
		"other-meta":      mp4(box("mvhd"), box("meta", hdlr("mdir"), box("ilst")), mp4Track("soun")),
		"artwork-meta": mp4(box("mvhd"), box("meta", hdlr("mdta"), box("keys", []byte("com.apple.quicktime.artwork")), box("ilst")),
			mp4Track("soun")),
		"mdia-meta":     mp4(box("mvhd"), mp4Track("soun", box("meta"))),
		"trak-meta":     mp4(box("mvhd"), box("trak", box("mdia", hdlr("soun")), box("meta"))),
		"big-udta":      mp4(box("mvhd"), mp4Track("soun"), box("udta", make([]byte, 5000))),
		"moov-past-end": append(box("ftyp", []byte("isom")), 0xff, 0xff, 0xff, 0xff, 'm', 'o', 'o', 'v'),
		"many-boxes":    append(bytes.Repeat(box("free"), 2000), box("moov", box("mvhd"), mp4Track("soun"))...),
	}
	files["many-boxes"] = append(box("ftyp", []byte("isom")), files["many-boxes"]...)
	dir := t.TempDir()
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for name := range files {
		path := filepath.Join(dir, name)
		t.Run(name, func(t *testing.T) {
			_, known, err := sniffHasVideo(path)
			want := strings.HasSuffix(name, "-ok")
			if err != nil || known != want {
				t.Fatalf("sniffHasVideo: known %v, err %v; want known %v", known, err, want)
			}
		})
	}
}

// coverArt is an M4A with cover art, which ffprobe takes for video.
var coverArt = cat(ftyp("M4A ", "M4A ", "isom", "iso2"),
	box("moov", box("mvhd"), trak("soun", true), appleMetadata(box("covr", box("data", []byte("image"))))), box("mdat"))

func TestProbeHasVideoUnknownFormat(t *testing.T) {
	path := mediaFile(t, "cover-art.m4a", coverArt)
	// ffprobe says, when there is one.
	got, err := probeHasVideo(t.Context(), path, func(_ context.Context, name string, args ...string) ([]byte, error) {
		if name != "ffprobe" || args[len(args)-1] != path {
			return nil, fmt.Errorf("unexpected command: %s %v", name, args)
		}
		return []byte(`{"streams":[{"codec_type":"audio"},{"codec_type":"video"}]}`), nil
	})
	if err != nil || !got {
		t.Fatalf("with ffprobe: %v, %v; want true", got, err)
	}
	// Without one, the recording can't be inspected, as before.
	missing := &exec.Error{Name: "ffprobe", Err: exec.ErrNotFound}
	if _, err := probeHasVideo(t.Context(), path, func(context.Context, string, ...string) ([]byte, error) {
		return nil, fmt.Errorf("ffprobe: %w", missing)
	}); !errors.Is(err, exec.ErrNotFound) {
		t.Fatalf("without ffprobe: %v", err)
	}
}

// TestTranscriptionOfClientRecordingsNeedsNoFFmpeg sends the web UI's
// recordings through /transcription with no FFmpeg to run.
func TestTranscriptionOfClientRecordingsNeedsNoFFmpeg(t *testing.T) {
	for name, video := range map[string]bool{"chrome-audio.webm": false, "chrome-screen-vp9.webm": true} {
		t.Run(name, func(t *testing.T) {
			server, database, _ := newTestServer(t)
			defer stopActiveConversationLoops(server)
			server.mediaRun = func(_ context.Context, name string, _ ...string) ([]byte, error) {
				t.Errorf("ran %s", name)
				return nil, &exec.Error{Name: name, Err: exec.ErrNotFound}
			}
			// Hold the worker in the transcriber until the test has its job.
			timestamps, release := make(chan bool, 1), make(chan struct{})
			succeed := successfulRecordingTranscriber("spoken words")
			server.transcriber = recordingTranscriberFunc(func(ctx context.Context, path string, ts bool) (transcriptionResult, error) {
				timestamps <- ts
				<-release
				return succeed.Transcribe(ctx, path, "", nil, ts)
			})
			mediaPath := transcriptionTestFile(t, name)
			if err := os.WriteFile(mediaPath, clientRecordings[name].data, 0o600); err != nil {
				t.Fatal(err)
			}
			conversation, err := database.CreateConversation(t.Context(), nil, true, nil, nil, db.ConversationOptions{})
			if err != nil {
				t.Fatal(err)
			}
			body := fmt.Sprintf(`{"message":%q,"model":"predictable"}`, "/transcription "+mediaPath)
			w := httptest.NewRecorder()
			server.handleChatConversation(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)), conversation.ConversationID)
			if w.Code != http.StatusAccepted {
				t.Fatalf("status = %d: %s", w.Code, w.Body.String())
			}
			receipt := queuedTranscriptionReceipt(t, w, database, conversation.ConversationID)
			var got bool
			select {
			case got = <-timestamps:
			case <-time.After(10 * time.Second):
				t.Fatalf("transcription never began: %#v", queuedMessages(t, database, conversation.ConversationID))
			}
			done := transcriptionDone(t, server, receipt.ID)
			close(release)
			select {
			case <-done:
			case <-time.After(10 * time.Second):
				t.Fatal("transcription never finished")
			}
			// Video calls for word timings, to line speech up with it.
			if got != video {
				t.Errorf("timestamps = %v, want %v", got, video)
			}
			for _, q := range queuedMessages(t, database, conversation.ConversationID) {
				if q.ID == receipt.ID && q.State != db.QueuedMessageStateReady {
					t.Errorf("transcription %s: %s", q.State, q.Error)
				}
			}
		})
	}
}
