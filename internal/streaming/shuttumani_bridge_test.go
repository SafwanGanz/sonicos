package streaming

import (
	"encoding/binary"
	"math"
	"testing"

	"github.com/SafwanGanz/Sonicos/internal/functions/shuttumani"
	"github.com/purpshell/meowcaller"
)

func testAudioRMS(samples []float32) float64 {
	var sum float64
	for _, sample := range samples {
		sum += float64(sample) * float64(sample)
	}
	return math.Sqrt(sum / float64(len(samples)))
}

func TestRealtimeAudioForwardsPCMAndCancellationFlushesPlayback(t *testing.T) {
	source := newRealtimePCMSource("pcm", 24000)
	call := &shuttumaniAICall{config: shuttumani.RealtimeConfig{OutputFormat: "pcm"}, output: source}

	pcm := make([]byte, 1440*2)
	for i := 0; i < 1440; i++ {
		binary.LittleEndian.PutUint16(pcm[i*2:], uint16(int16(12000*math.Sin(float64(i)*0.03))))
	}
	if err := call.handleServerEvent(shuttumani.RealtimeEvent{Type: "audio.binary", Data: pcm}, nil, nil); err != nil {
		t.Fatal(err)
	}
	frame, err := source.ReadFrame()
	if err != nil || len(frame) != meowcaller.FrameSamples || testAudioRMS(frame) < 0.1 {
		t.Fatalf("PCM frame len=%d RMS=%f err=%v", len(frame), testAudioRMS(frame), err)
	}

	if err := call.handleServerEvent(shuttumani.RealtimeEvent{Type: "audio.binary", Data: pcm}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := call.handleServerEvent(shuttumani.RealtimeEvent{Type: "response.cancelled"}, nil, nil); err != nil {
		t.Fatal(err)
	}
	frame, err = source.ReadFrame()
	if err != nil || len(frame) != meowcaller.FrameSamples || testAudioRMS(frame) != 0 {
		t.Fatalf("cancelled output was not flushed: frame len=%d RMS=%f err=%v", len(frame), testAudioRMS(frame), err)
	}
}

func TestRealtimeBridgeCloseClearsPlaybackBuffer(t *testing.T) {
	source := newRealtimePCMSource("pcm", 16000)
	source.PushPCM(make([]byte, meowcaller.FrameSamples*2))
	call := &shuttumaniAICall{
		cancel: func() {}, player: meowcaller.NewPlayer(), output: source,
	}
	call.Close()
	frame, err := source.ReadFrame()
	if err != nil || len(frame) != meowcaller.FrameSamples || testAudioRMS(frame) != 0 {
		t.Fatalf("closed bridge retained output: frame len=%d RMS=%f err=%v", len(frame), testAudioRMS(frame), err)
	}
}
