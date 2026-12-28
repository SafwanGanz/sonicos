package whatsapp

import (
	"bytes"
	"context"
	"encoding/binary"
	"image"
	"image/jpeg"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/polymorfa/hypermeow/proto/waE2E"
	"github.com/polymorfa/hypermeow/types"
	"github.com/polymorfa/hypermeow/types/events"
	"google.golang.org/protobuf/proto"
)

func TestConvertCallRecordingToMP3EmbedsGroupMetadataAndCover(t *testing.T) {
	ffmpeg := strings.TrimSpace(os.Getenv("FFMPEG_PATH"))
	if ffmpeg == "" {
		ffmpeg = "ffmpeg"
	}
	if _, err := exec.LookPath(ffmpeg); err != nil {
		t.Skipf("ffmpeg not found: %v", err)
	}
	ffprobe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skipf("ffprobe not found: %v", err)
	}

	wavPath := filepath.Join(t.TempDir(), "recording.wav")
	const sampleRate = 16000
	pcm := make([]byte, sampleRate/10*2)
	for i := 0; i < len(pcm)/2; i++ {
		sample := int16(8000 * math.Sin(2*math.Pi*440*float64(i)/sampleRate))
		binary.LittleEndian.PutUint16(pcm[i*2:], uint16(sample))
	}
	header := make([]byte, 44)
	copy(header[0:4], "RIFF")
	binary.LittleEndian.PutUint32(header[4:8], 36+uint32(len(pcm)))
	copy(header[8:12], "WAVE")
	copy(header[12:16], "fmt ")
	binary.LittleEndian.PutUint32(header[16:20], 16)
	binary.LittleEndian.PutUint16(header[20:22], 1)
	binary.LittleEndian.PutUint16(header[22:24], 1)
	binary.LittleEndian.PutUint32(header[24:28], sampleRate)
	binary.LittleEndian.PutUint32(header[28:32], sampleRate*2)
	binary.LittleEndian.PutUint16(header[32:34], 2)
	binary.LittleEndian.PutUint16(header[34:36], 16)
	copy(header[36:40], "data")
	binary.LittleEndian.PutUint32(header[40:44], uint32(len(pcm)))
	if err := os.WriteFile(wavPath, append(header, pcm...), 0600); err != nil {
		t.Fatal(err)
	}

	var cover bytes.Buffer
	if err := jpeg.Encode(&cover, image.NewRGBA(image.Rect(0, 0, 32, 32)), nil); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	mp3Path, err := convertCallRecordingToMP3(ctx, wavPath, "Call recording - Group A",
		"Recorded from Group A", "Group A", cover.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(mp3Path)

	tags, err := exec.CommandContext(ctx, ffprobe, "-v", "error", "-show_entries",
		"format_tags=title,comment,description,album", "-of", "default=noprint_wrappers=1", mp3Path).CombinedOutput()
	if err != nil {
		t.Fatalf("read MP3 metadata: %v: %s", err, tags)
	}
	for _, want := range []string{"TAG:title=Call recording - Group A", "TAG:comment=Recorded from Group A", "TAG:album=Group A"} {
		if !strings.Contains(string(tags), want) {
			t.Errorf("MP3 metadata missing %q in:\n%s", want, tags)
		}
	}
	coverInfo, err := exec.CommandContext(ctx, ffprobe, "-v", "error", "-select_streams", "v",
		"-show_entries", "stream=codec_name:stream_disposition=attached_pic",
		"-of", "default=noprint_wrappers=1", mp3Path).CombinedOutput()
	if err != nil {
		t.Fatalf("read MP3 cover art: %v: %s", err, coverInfo)
	}
	if !strings.Contains(string(coverInfo), "codec_name=mjpeg") || !strings.Contains(string(coverInfo), "DISPOSITION:attached_pic=1") {
		t.Fatalf("MP3 cover art was not embedded: %s", coverInfo)
	}
}

func TestExtractWebMessageTypes(t *testing.T) {
	chat := types.JID{User: "919562123456", Server: types.DefaultUserServer}
	now := time.Now()

	tests := []struct {
		name     string
		msg      *waE2E.Message
		wantKind string
		wantText string
		wantFile string
		hasMedia bool
	}{
		{
			name:     "text",
			msg:      &waE2E.Message{Conversation: proto.String("hello world")},
			wantKind: "text",
			wantText: "hello world",
		},
		{
			name: "image",
			msg: &waE2E.Message{ImageMessage: &waE2E.ImageMessage{
				Caption:  proto.String("pic"),
				Mimetype: proto.String("image/jpeg"),
			}},
			wantKind: "image",
			hasMedia: true,
		},
		{
			name: "video",
			msg: &waE2E.Message{VideoMessage: &waE2E.VideoMessage{
				Caption:  proto.String("clip"),
				Mimetype: proto.String("video/mp4"),
				Seconds:  proto.Uint32(12),
			}},
			wantKind: "video",
			hasMedia: true,
		},
		{
			name: "ptt",
			msg: &waE2E.Message{AudioMessage: &waE2E.AudioMessage{
				PTT:      proto.Bool(true),
				Mimetype: proto.String("audio/ogg; codecs=opus"),
				Seconds:  proto.Uint32(5),
			}},
			wantKind: "ptt",
			hasMedia: true,
		},
		{
			name: "sticker",
			msg: &waE2E.Message{StickerMessage: &waE2E.StickerMessage{
				Mimetype: proto.String("image/webp"),
			}},
			wantKind: "sticker",
			hasMedia: true,
		},
		{
			name: "document",
			msg: &waE2E.Message{DocumentMessage: &waE2E.DocumentMessage{
				FileName:  proto.String("report.pdf"),
				Mimetype:  proto.String("application/pdf"),
				PageCount: proto.Uint32(4),
			}},
			wantKind: "document",
			wantFile: "report.pdf",
			hasMedia: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			evt := &events.Message{
				Info: types.MessageInfo{
					ID:        "MSG_" + tc.name,
					Timestamp: now,
					MessageSource: types.MessageSource{
						Chat:   chat,
						Sender: chat,
					},
				},
				Message: tc.msg,
			}
			got := extractWebMessage(evt)
			if got == nil {
				t.Fatal("expected non-nil WebMessage")
			}
			if got.Kind != tc.wantKind {
				t.Fatalf("kind = %q, want %q", got.Kind, tc.wantKind)
			}
			if got.Text != tc.wantText {
				t.Fatalf("text = %q, want %q", got.Text, tc.wantText)
			}
			if got.FileName != tc.wantFile {
				t.Fatalf("file = %q, want %q", got.FileName, tc.wantFile)
			}
			if got.HasMedia != tc.hasMedia {
				t.Fatalf("hasMedia = %v, want %v", got.HasMedia, tc.hasMedia)
			}
		})
	}
}

func TestWebStoreUpsertAndMarkRead(t *testing.T) {
	b := &Bot{}
	chat := types.JID{User: "919562123456", Server: types.DefaultUserServer}
	b.ObserveWebMessage(&events.Message{
		Info: types.MessageInfo{
			ID:        "M1",
			Timestamp: time.Now(),
			PushName:  "Alchemist",
			MessageSource: types.MessageSource{
				Chat:   chat,
				Sender: chat,
			},
		},
		Message: &waE2E.Message{Conversation: proto.String("hi")},
	})

	msgs := b.WebMessages(chat.String())
	if len(msgs) != 1 || msgs[0].Text != "hi" {
		t.Fatalf("unexpected messages: %+v", msgs)
	}
	b.MarkWebChatRead(t.Context(), chat.String())
	store := b.ensureWebStore()
	if store.chats[chat.String()].UnreadCount != 0 {
		t.Fatalf("expected unread_count 0 after MarkWebChatRead")
	}
}

func TestOpenWebChatAndSimulateIncoming(t *testing.T) {
	b := &Bot{}
	chat, err := b.OpenWebChat(t.Context(), "+91 95621 23456")
	if err != nil {
		t.Fatal(err)
	}
	if chat.JID != "919562123456@s.whatsapp.net" {
		t.Fatalf("unexpected JID: %q", chat.JID)
	}

	msg, err := b.SimulateIncomingWebText(t.Context(), "919562123456", "Hi")
	if err != nil {
		t.Fatal(err)
	}
	if msg.FromMe || !msg.Simulated || msg.SenderJID != "919562123456@s.whatsapp.net" || msg.ID == "" || msg.Text != "Hi" {
		t.Fatalf("unexpected simulated message: %+v", msg)
	}
	if msg.Key == nil || msg.Key.RemoteJID != "919562123456@s.whatsapp.net" || msg.Key.FromMe || msg.Key.ID != msg.ID {
		t.Fatalf("unexpected simulated message key: %+v", msg.Key)
	}
}
