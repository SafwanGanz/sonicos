package shuttumani

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func TestRealtimeSessionNegotiatesAndStreamsBinaryAudio(t *testing.T) {
	type observed struct {
		update   map[string]any
		input    []byte
		control  map[string]any
		authOK   bool
		closeErr error
	}
	got := make(chan observed, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Errorf("accept websocket: %v", err)
			return
		}
		defer conn.Close(websocket.StatusNormalClosure, "done")
		result := observed{authOK: r.Header.Get("Authorization") == "Bearer unit-test-key"}
		if err := conn.Write(r.Context(), websocket.MessageText, []byte(`{"type":"session.created","session":{"id":"sess_test"}}`)); err != nil {
			t.Errorf("write session.created: %v", err)
			return
		}
		kind, payload, err := conn.Read(r.Context())
		if err != nil || kind != websocket.MessageText {
			t.Errorf("read session.update: type=%v err=%v", kind, err)
			return
		}
		if err := json.Unmarshal(payload, &result.update); err != nil {
			t.Errorf("decode session.update: %v", err)
			return
		}
		kind, result.input, err = conn.Read(r.Context())
		if err != nil || kind != websocket.MessageBinary {
			t.Errorf("read binary input: type=%v err=%v", kind, err)
			return
		}
		if err := conn.Write(r.Context(), websocket.MessageBinary, []byte{9, 8, 7}); err != nil {
			t.Errorf("write binary output: %v", err)
			return
		}
		if err := conn.Write(r.Context(), websocket.MessageText, []byte(`{"type":"response.cancelled"}`)); err != nil {
			t.Errorf("write response.cancelled: %v", err)
			return
		}
		kind, payload, err = conn.Read(r.Context())
		if err == nil && kind == websocket.MessageText {
			_ = json.Unmarshal(payload, &result.control)
			_, _, result.closeErr = conn.Read(r.Context())
		} else {
			result.closeErr = err
		}
		got <- result
	}))
	defer server.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	session, err := DialRealtime(ctx, RealtimeConfig{
		URL:    "ws" + server.URL[len("http"):] + "/v1/realtime",
		APIKey: "unit-test-key", Voice: "ml-IN-SobhanaNeural", OutputFormat: "pcm",
		OutputRate: 24000, OpusBitrate: 30000, SpeakerID: "caller-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := session.WriteAudio(ctx, []byte{1, 2, 3, 4}); err != nil {
		t.Fatal(err)
	}
	audio, err := session.Read(ctx)
	if err != nil || audio.Type != "audio.binary" || string(audio.Data) != string([]byte{9, 8, 7}) {
		t.Fatalf("binary output = %#v, error = %v", audio, err)
	}
	cancelled, err := session.Read(ctx)
	if err != nil || cancelled.Type != "response.cancelled" {
		t.Fatalf("cancel event = %#v, error = %v", cancelled, err)
	}
	if err := session.WriteEvent(ctx, map[string]string{"type": "response.cancel"}); err != nil {
		t.Fatal(err)
	}
	_ = session.Close()

	select {
	case result := <-got:
		if !result.authOK {
			t.Fatal("WebSocket upgrade did not include Bearer authorization")
		}
		if string(result.input) != string([]byte{1, 2, 3, 4}) {
			t.Fatalf("binary input = %v", result.input)
		}
		if result.update["type"] != "session.update" {
			t.Fatalf("session update type = %v", result.update["type"])
		}
		negotiated := result.update["session"].(map[string]any)
		if negotiated["input_format"] != "pcm_s16le" || negotiated["input_sample_rate"] != float64(16000) ||
			negotiated["output_format"] != "pcm" || negotiated["output_sample_rate"] != float64(24000) ||
			negotiated["voice"] != "ml-IN-SobhanaNeural" || negotiated["speaker_id"] != "caller-1" ||
			negotiated["barge_in_enabled"] != true {
			t.Fatalf("unexpected negotiated session: %#v", negotiated)
		}
		if result.control["type"] != "response.cancel" {
			t.Fatalf("control event = %#v", result.control)
		}
		if result.closeErr == nil {
			t.Fatal("server connection remained open after session.Close")
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for server observations")
	}
}
