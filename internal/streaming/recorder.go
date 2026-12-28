package streaming

import (
	"encoding/binary"
	"log/slog"
	"math"
	"os"
	"sync"
	"time"

	"github.com/purpshell/meowcaller"
)

const recordSampleRate = meowcaller.SampleRate

type callRecorder struct {
	mu        sync.Mutex
	file      *os.File
	path      string
	groupJID  string
	startedAt time.Time
	dataBytes uint32
	closed    bool
}

func newCallRecorder(groupJID string) (*callRecorder, error) {
	f, err := os.CreateTemp("", "sonicos-callrec-*.wav")
	if err != nil {
		return nil, err
	}
	header := make([]byte, 44)
	copy(header[0:4], "RIFF")
	copy(header[8:12], "WAVE")
	copy(header[12:16], "fmt ")
	binary.LittleEndian.PutUint32(header[16:20], 16)
	binary.LittleEndian.PutUint16(header[20:22], 1)
	binary.LittleEndian.PutUint16(header[22:24], 1)
	binary.LittleEndian.PutUint32(header[24:28], recordSampleRate)
	binary.LittleEndian.PutUint32(header[28:32], recordSampleRate*2)
	binary.LittleEndian.PutUint16(header[32:34], 2)
	binary.LittleEndian.PutUint16(header[34:36], 16)
	copy(header[36:40], "data")
	if _, err := f.Write(header); err != nil {
		_ = f.Close()
		_ = os.Remove(f.Name())
		return nil, err
	}
	return &callRecorder{
		file:      f,
		path:      f.Name(),
		groupJID:  groupJID,
		startedAt: time.Now(),
	}, nil
}

func (r *callRecorder) Write(frame []float32) {
	if r == nil || len(frame) == 0 {
		return
	}
	pcm := make([]byte, len(frame)*2)
	for i, s := range frame {
		clamped := math.Max(-1, math.Min(1, float64(s)))
		binary.LittleEndian.PutUint16(pcm[i*2:], uint16(int16(clamped*32767)))
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || r.file == nil {
		return
	}
	n, err := r.file.Write(pcm)
	if err == nil {
		r.dataBytes += uint32(n)
	}
}

func (r *callRecorder) Finish() (path, groupJID string, duration time.Duration, hasAudio bool) {
	if r == nil {
		return "", "", 0, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return "", "", 0, false
	}
	r.closed = true
	duration = time.Since(r.startedAt)
	if r.file == nil {
		return "", "", 0, false
	}
	if r.dataBytes == 0 {
		_ = r.file.Close()
		_ = os.Remove(r.path)
		return "", "", 0, false
	}
	if _, err := r.file.Seek(4, 0); err == nil {
		var sz [4]byte
		binary.LittleEndian.PutUint32(sz[:], 36+r.dataBytes)
		_, _ = r.file.Write(sz[:])
	}
	if _, err := r.file.Seek(40, 0); err == nil {
		var dsz [4]byte
		binary.LittleEndian.PutUint32(dsz[:], r.dataBytes)
		_, _ = r.file.Write(dsz[:])
	}
	if err := r.file.Close(); err != nil {
		slog.Warn("close call recording failed", "error", err)
	}
	return r.path, r.groupJID, duration, true
}
