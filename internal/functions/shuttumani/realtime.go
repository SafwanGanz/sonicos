package shuttumani

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"

	"github.com/coder/websocket"
)

type RealtimeConfig struct {
	URL          string
	APIKey       string
	Voice        string
	OutputFormat string
	OutputRate   int
	OpusBitrate  int
	SpeakerID    string
}

type RealtimeEvent struct {
	Type string
	Text string
	Data []byte
}

type RealtimeSession struct {
	conn    *websocket.Conn
	writeMu sync.Mutex
	closeMu sync.Once
}

func DialRealtime(ctx context.Context, cfg RealtimeConfig) (*RealtimeSession, error) {
	if cfg.APIKey == "" {
		return nil, errors.New("SHUTTUMANI_API_KEY is required for voice calls")
	}
	header := make(http.Header)
	header.Set("Authorization", "Bearer "+cfg.APIKey)
	conn, _, err := websocket.Dial(ctx, cfg.URL, &websocket.DialOptions{HTTPHeader: header})
	if err != nil {
		return nil, fmt.Errorf("connect Shuttumani realtime endpoint: %w", err)
	}
	session := &RealtimeSession{conn: conn}
	msgType, payload, err := conn.Read(ctx)
	if err != nil {
		_ = session.Close()
		return nil, fmt.Errorf("wait for Shuttumani session creation: %w", err)
	}
	if msgType != websocket.MessageText {
		_ = session.Close()
		return nil, errors.New("Shuttumani did not send session.created")
	}
	var created struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(payload, &created); err != nil || created.Type != "session.created" {
		_ = session.Close()
		return nil, errors.New("Shuttumani did not send session.created")
	}
	update := struct {
		Type    string `json:"type"`
		Session struct {
			InputFormat      string `json:"input_format"`
			InputSampleRate  int    `json:"input_sample_rate"`
			InputChannels    int    `json:"input_channels"`
			OutputFormat     string `json:"output_format"`
			OutputSampleRate int    `json:"output_sample_rate"`
			OutputChannels   int    `json:"output_channels"`
			OpusBitrate      int    `json:"opus_bitrate"`
			Voice            string `json:"voice"`
			SpeakerID        string `json:"speaker_id"`
			BargeInEnabled   bool   `json:"barge_in_enabled"`
		} `json:"session"`
	}{Type: "session.update"}
	update.Session.InputFormat = "pcm_s16le"
	update.Session.InputSampleRate = 16000
	update.Session.InputChannels = 1
	update.Session.OutputFormat = cfg.OutputFormat
	update.Session.OutputSampleRate = cfg.OutputRate
	update.Session.OutputChannels = 1
	update.Session.OpusBitrate = cfg.OpusBitrate
	update.Session.Voice = cfg.Voice
	update.Session.SpeakerID = cfg.SpeakerID
	update.Session.BargeInEnabled = true
	if err := session.WriteEvent(ctx, update); err != nil {
		_ = session.Close()
		return nil, fmt.Errorf("negotiate Shuttumani realtime session: %w", err)
	}
	return session, nil
}

func (s *RealtimeSession) WriteAudio(ctx context.Context, pcm []byte) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return s.conn.Write(ctx, websocket.MessageBinary, pcm)
}

func (s *RealtimeSession) WriteEvent(ctx context.Context, event any) error {
	payload, err := json.Marshal(event)
	if err != nil {
		return fmt.Errorf("encode Shuttumani realtime event: %w", err)
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return s.conn.Write(ctx, websocket.MessageText, payload)
}

func (s *RealtimeSession) Read(ctx context.Context) (RealtimeEvent, error) {
	msgType, payload, err := s.conn.Read(ctx)
	if err != nil {
		return RealtimeEvent{}, err
	}
	if msgType == websocket.MessageBinary {
		return RealtimeEvent{Type: "audio.binary", Data: payload}, nil
	}
	var event RealtimeEvent
	if err := json.Unmarshal(payload, &event); err != nil {
		return RealtimeEvent{}, fmt.Errorf("decode Shuttumani realtime event")
	}
	return event, nil
}

func (s *RealtimeSession) Close() error {
	var closeErr error
	s.closeMu.Do(func() {
		closeErr = s.conn.Close(websocket.StatusNormalClosure, "session ended")
	})
	return closeErr
}
