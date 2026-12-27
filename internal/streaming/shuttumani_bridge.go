package streaming

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"sync"
	"sync/atomic"
	"time"

	"github.com/SafwanGanz/Sonicos/internal/functions/shuttumani"
	"github.com/pion/opus"
	"github.com/purpshell/meowcaller"
)

type AICallConfig struct {
	BaseURL          string
	WSURL            string
	APIKey           string
	Voice            string
	OutputFormat     string
	OutputSampleRate int
	OpusBitrate      int
}

type realtimeOutbound struct {
	audio []byte
	event any
}

type shuttumaniAICall struct {
	sessionMu   sync.RWMutex
	reconnectMu sync.Mutex
	session     *shuttumani.RealtimeSession
	config      shuttumani.RealtimeConfig
	ctx         context.Context
	cancel      context.CancelFunc
	input       chan realtimeOutbound
	player      *meowcaller.Player
	output      *realtimePCMSource
	notify      func(string)
	closed      atomic.Bool
	once        sync.Once
	dropLogged  sync.Once
}

func connectShuttumaniVoiceSession(ctx context.Context, cfg AICallConfig, speakerID string, notify func(string)) (*shuttumaniAICall, error) {
	if cfg.APIKey == "" {
		return nil, errors.New("SHUTTUMANI_API_KEY is not configured")
	}
	healthCtx, cancelHealth := context.WithTimeout(ctx, 6*time.Second)
	defer cancelHealth()
	client, err := shuttumani.NewClient(cfg.BaseURL)
	if err != nil {
		return nil, err
	}
	if _, err := client.CheckHealth(healthCtx); err != nil {
		return nil, fmt.Errorf("Shuttumani service health check failed: %w", err)
	}
	dialCtx, cancelDial := context.WithTimeout(ctx, 10*time.Second)
	defer cancelDial()
	realtimeConfig := shuttumani.RealtimeConfig{
		URL:          cfg.WSURL,
		APIKey:       cfg.APIKey,
		Voice:        cfg.Voice,
		OutputFormat: cfg.OutputFormat,
		OutputRate:   cfg.OutputSampleRate,
		OpusBitrate:  cfg.OpusBitrate,
		SpeakerID:    speakerID,
	}
	session, err := shuttumani.DialRealtime(dialCtx, realtimeConfig)
	if err != nil {
		return nil, err
	}
	runCtx, cancel := context.WithCancel(context.Background())
	call := &shuttumaniAICall{
		session: session, config: realtimeConfig,
		ctx: runCtx, cancel: cancel, input: make(chan realtimeOutbound, 64),
		player: meowcaller.NewPlayer(), output: newRealtimePCMSource(cfg.OutputFormat, cfg.OutputSampleRate),
		notify: notify,
	}
	call.output.onPlaybackDone = func() {
		call.enqueueEvent(map[string]string{"type": "response.playback.completed"})
	}
	return call, nil
}

func (s *shuttumaniAICall) start() {
	go s.writeLoop()
	go s.readLoop()
}

func (s *shuttumaniAICall) PushInput(frame []float32) {
	if s.closed.Load() || len(frame) == 0 {
		return
	}
	pcm := make([]byte, len(frame)*2)
	for i, sample := range frame {
		sample = float32(math.Max(-1, math.Min(1, float64(sample))))
		binary.LittleEndian.PutUint16(pcm[i*2:], uint16(int16(sample*32767)))
	}
	select {
	case s.input <- realtimeOutbound{audio: pcm}:
	default:
		select {
		case <-s.input:
		default:
		}
		select {
		case s.input <- realtimeOutbound{audio: pcm}:
		default:
		}
		s.dropLogged.Do(func() {
			slog.Warn("Shuttumani input queue is full; dropping stale call audio")
		})
	}
}

func (s *shuttumaniAICall) enqueueEvent(event any) {
	if s.closed.Load() {
		return
	}
	select {
	case s.input <- realtimeOutbound{event: event}:
	default:
		slog.Warn("Shuttumani control event queue is full")
	}
}

func (s *shuttumaniAICall) writeLoop() {
	for {
		select {
		case <-s.ctx.Done():
			return
		case outbound := <-s.input:
			current := s.currentSession()
			if current == nil {
				return
			}
			var err error
			if outbound.event != nil {
				err = current.WriteEvent(s.ctx, outbound.event)
			} else {
				err = current.WriteAudio(s.ctx, outbound.audio)
			}
			if err == nil {
				continue
			}
			next, reconnectErr := s.reconnect(current)
			if reconnectErr == nil {
				if outbound.event != nil {
					reconnectErr = next.WriteEvent(s.ctx, outbound.event)
				} else {
					reconnectErr = next.WriteAudio(s.ctx, outbound.audio)
				}
			}
			if reconnectErr != nil {
				if s.ctx.Err() != nil {
					return
				}
				s.fail("send realtime event", reconnectErr)
				return
			}
		}
	}
}

func (s *shuttumaniAICall) readLoop() {
	var decoder *opus.Decoder
	if s.config.OutputFormat == "opus" {
		created, err := opus.NewDecoderWithOutput(s.config.OutputRate, 1)
		if err != nil {
			s.fail("initialize Opus decoder", err)
			return
		}
		decoder = &created
	}
	decoded := make([]float32, 5760)
	for {
		current := s.currentSession()
		if current == nil {
			return
		}
		event, err := current.Read(s.ctx)
		if err != nil {
			if s.ctx.Err() != nil {
				return
			}
			if _, reconnectErr := s.reconnect(current); reconnectErr != nil {
				if s.ctx.Err() != nil {
					return
				}
				s.fail("read realtime response", reconnectErr)
				return
			}
			if s.config.OutputFormat == "opus" {
				created, err := opus.NewDecoderWithOutput(s.config.OutputRate, 1)
				if err != nil {
					s.fail("reset Opus decoder", err)
					return
				}
				decoder = &created
			}
			continue
		}
		if err := s.handleServerEvent(event, decoder, decoded); err != nil {
			slog.Warn("invalid Shuttumani Opus audio packet")
		}
	}
}

func (s *shuttumaniAICall) handleServerEvent(event shuttumani.RealtimeEvent, decoder *opus.Decoder, decoded []float32) error {
	switch event.Type {
	case "audio.binary":
		if s.config.OutputFormat == "pcm" {
			s.output.PushPCM(event.Data)
			return nil
		}
		n, err := decoder.DecodeToFloat32(event.Data, decoded)
		if err != nil {
			return err
		}
		s.output.PushSamples(decoded[:n])
	case "response.created":
		s.output.BeginResponse()
	case "response.audio.done":
		s.output.EndResponse()
	case "response.cancelled":
		s.output.Clear()
	case "input_audio.speech_started", "input_audio.speech_stopped",
		"conversation.item.created", "response.text.delta", "response.text.done":
		slog.Debug("Shuttumani realtime event", "event_type", event.Type)
	case "error":
		slog.Warn("Shuttumani realtime API reported an error", "event_type", event.Type)
	}
	return nil
}

func (s *shuttumaniAICall) currentSession() *shuttumani.RealtimeSession {
	s.sessionMu.RLock()
	defer s.sessionMu.RUnlock()
	return s.session
}

func (s *shuttumaniAICall) reconnect(failed *shuttumani.RealtimeSession) (*shuttumani.RealtimeSession, error) {
	s.reconnectMu.Lock()
	defer s.reconnectMu.Unlock()
	if current := s.currentSession(); current != failed {
		if current == nil {
			return nil, context.Canceled
		}
		return current, nil
	}
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			timer := time.NewTimer(time.Duration(attempt) * 500 * time.Millisecond)
			select {
			case <-s.ctx.Done():
				timer.Stop()
				return nil, s.ctx.Err()
			case <-timer.C:
			}
		}
		dialCtx, cancel := context.WithTimeout(s.ctx, 10*time.Second)
		next, err := shuttumani.DialRealtime(dialCtx, s.config)
		cancel()
		if err != nil {
			lastErr = err
			continue
		}
		s.sessionMu.Lock()
		if s.closed.Load() || s.ctx.Err() != nil {
			s.sessionMu.Unlock()
			_ = next.Close()
			return nil, context.Canceled
		}
		if s.session != failed {
			current := s.session
			s.sessionMu.Unlock()
			_ = next.Close()
			return current, nil
		}
		s.session = next
		s.sessionMu.Unlock()
		_ = failed.Close()
		s.output.Clear()
		slog.Info("reconnected Shuttumani realtime session")
		return next, nil
	}
	return nil, fmt.Errorf("Shuttumani reconnect attempts exhausted: %w", lastErr)
}

func (s *shuttumaniAICall) fail(operation string, err error) {
	mu.Lock()
	call := active
	if aiCall == s {
		aiCall = nil
		if player == s.player {
			player = nil
		}
	} else {
		call = nil
	}
	mu.Unlock()
	if call != nil {
		call.Receive(nil)
		call.Subscribe(nil)
	}
	slog.Warn("Shuttumani voice bridge stopped", "operation", operation, "error", err)
	if s.notify != nil {
		s.notify("Malayalam voice chat disconnected because the voice service became unavailable.")
	}
	s.Close()
}

func (s *shuttumaniAICall) Close() {
	s.once.Do(func() {
		s.closed.Store(true)
		s.cancel()
		s.output.Clear()
		s.player.Stop()
		s.sessionMu.Lock()
		current := s.session
		s.session = nil
		s.sessionMu.Unlock()
		if current != nil {
			_ = current.Close()
		}
	})
}

type realtimePCMSource struct {
	mu             sync.Mutex
	frames         chan []float32
	outputFormat   string
	outputRate     int
	input          []float32
	phase          float64
	pending        []float32
	oddByte        []byte
	responseDone   bool
	onPlaybackDone func()
}

func newRealtimePCMSource(format string, sampleRate int) *realtimePCMSource {
	if sampleRate <= 0 {
		sampleRate = 24000
	}
	return &realtimePCMSource{
		frames: make(chan []float32, 512), outputFormat: format, outputRate: sampleRate,
	}
}

func (s *realtimePCMSource) ReadFrame() ([]float32, error) {
	var frame []float32
	select {
	case frame = <-s.frames:
	default:
		frame = make([]float32, meowcaller.FrameSamples)
	}
	s.mu.Lock()
	done := s.responseDone && len(s.frames) == 0
	if done {
		s.responseDone = false
	}
	onDone := s.onPlaybackDone
	s.mu.Unlock()
	if done && onDone != nil {
		onDone()
	}
	return frame, nil
}

func (*realtimePCMSource) Close() error { return nil }

func (s *realtimePCMSource) PushPCM(pcm []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.outputFormat != "pcm" {
		return
	}
	if len(s.oddByte) > 0 {
		pcm = append(append([]byte(nil), s.oddByte[0]), pcm...)
		s.oddByte = nil
	}
	if len(pcm)%2 != 0 {
		s.oddByte = append(s.oddByte[:0], pcm[len(pcm)-1])
		pcm = pcm[:len(pcm)-1]
	}
	for i := 0; i+1 < len(pcm); i += 2 {
		s.input = append(s.input, float32(int16(binary.LittleEndian.Uint16(pcm[i:i+2])))/32768)
	}
	s.frameInput()
}

func (s *realtimePCMSource) PushSamples(samples []float32) {
	s.mu.Lock()
	s.input = append(s.input, samples...)
	s.frameInput()
	s.mu.Unlock()
}

func (s *realtimePCMSource) frameInput() {
	step := float64(s.outputRate) / float64(meowcaller.SampleRate)
	for s.phase+1 < float64(len(s.input)) {
		left := int(s.phase)
		right := left + 1
		frac := float32(s.phase - float64(left))
		s.pending = append(s.pending, s.input[left]*(1-frac)+s.input[right]*frac)
		s.phase += step
	}
	consumed := int(s.phase)
	if consumed > len(s.input) {
		consumed = len(s.input)
	}
	if consumed > 0 {
		s.input = append(s.input[:0], s.input[consumed:]...)
		s.phase -= float64(consumed)
	}
	for len(s.pending) >= meowcaller.FrameSamples {
		frame := append([]float32(nil), s.pending[:meowcaller.FrameSamples]...)
		select {
		case s.frames <- frame:
		default:
			select {
			case <-s.frames:
			default:
			}
			select {
			case s.frames <- frame:
			default:
			}
		}
		s.pending = s.pending[meowcaller.FrameSamples:]
	}
}

func (s *realtimePCMSource) BeginResponse() {
	s.mu.Lock()
	s.responseDone = false
	s.mu.Unlock()
}

func (s *realtimePCMSource) EndResponse() {
	s.mu.Lock()
	if len(s.pending) > 0 {
		frame := make([]float32, meowcaller.FrameSamples)
		copy(frame, s.pending)
		select {
		case s.frames <- frame:
		default:
			select {
			case <-s.frames:
			default:
			}
			select {
			case s.frames <- frame:
			default:
			}
		}
		s.pending = nil
	}
	s.responseDone = true
	s.mu.Unlock()
}

func (s *realtimePCMSource) Clear() {
	s.mu.Lock()
	s.input = nil
	s.phase = 0
	s.pending = nil
	s.oddByte = nil
	s.responseDone = false
	for {
		select {
		case <-s.frames:
		default:
			s.mu.Unlock()
			return
		}
	}
}
