package plugins

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	command "github.com/SafwanGanz/Sonicos/internal/commands"
)

func TestNormalizeBanCheckNumber(t *testing.T) {
	tests := []struct {
		input string
		want  string
		ok    bool
	}{
		{input: " +91 (9562) 123-456 ", want: "+919562123456", ok: true},
		{input: "15551234567:4@s.whatsapp.net", want: "15551234567", ok: true},
		{input: "123456", ok: false},
		{input: "1234567abc", ok: false},
		{input: "1234567890123456", ok: false},
	}
	for _, tt := range tests {
		got, err := normalizeBanCheckNumber(tt.input)
		if (err == nil) != tt.ok || got != tt.want {
			t.Errorf("normalizeBanCheckNumber(%q) = %q, %v; want %q, ok=%v", tt.input, got, err, tt.want, tt.ok)
		}
	}
}

func TestBanCheckCardStatus(t *testing.T) {
	tests := []struct {
		status string
		want   string
	}{
		{status: "Banned", want: "BANNED"},
		{status: "Not banned", want: "ACTIVE"},
		{status: "Registered", want: "ACTIVE"},
		{status: "Checking", want: "UNKNOWN"},
	}
	for _, tt := range tests {
		if got := banCheckCardStatus(tt.status); got != tt.want {
			t.Errorf("banCheckCardStatus(%q) = %q, want %q", tt.status, got, tt.want)
		}
	}
}

func TestBanCheckCardTimestampUsesResultTime(t *testing.T) {
	fallback := time.Date(2026, time.December, 30, 0, 0, 0, 0, time.UTC)
	banTime := time.Date(2026, time.December, 27, 1, 15, 0, 0, time.UTC)
	checkedAt := time.Date(2026, time.December, 28, 1, 15, 0, 0, time.UTC)
	result := banCheckResult{
		BanTime:   json.RawMessage(`"2026-12-27T01:15:00Z"`),
		CheckedAt: json.RawMessage(`"2026-12-28T01:15:00Z"`),
	}
	if got := banCheckCardTimestamp(result, fallback); !got.Equal(banTime) {
		t.Fatalf("card timestamp = %s, want ban time %s", got, banTime)
	}

	result.BanTime = json.RawMessage(`null`)
	if got := banCheckCardTimestamp(result, fallback); !got.Equal(checkedAt) {
		t.Fatalf("card timestamp = %s, want checked_at %s", got, checkedAt)
	}

	result.CheckedAt = nil
	if got := banCheckCardTimestamp(result, fallback); !got.Equal(fallback) {
		t.Fatalf("card timestamp = %s, want fallback %s", got, fallback)
	}
}

func TestRunBanMonitorPollsUntilNumberIsActive(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	var calls atomic.Int32
	active := make(chan banCheckResult, 1)

	runBanMonitor(ctx, "+919562123456", time.Millisecond, func(context.Context) (banCheckResult, error) {
		if calls.Add(1) == 1 {
			return banCheckResult{Status: "Banned"}, nil
		}
		return banCheckResult{Number: "+919562123456", Status: "Not banned"}, nil
	}, func(result banCheckResult) {
		active <- result
	})

	select {
	case result := <-active:
		if banCheckCardStatus(result.Status) != "ACTIVE" {
			t.Fatalf("monitor completed for unexpected status %q", result.Status)
		}
	case <-ctx.Done():
		t.Fatal("monitor did not detect the active status")
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("monitor made %d checks, want 2", got)
	}
}

func TestMonitorBanNumberStartsOnlyForBannedStatus(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"number":"+919562123456","status":"Banned"}`))
	}))
	defer server.Close()
	t.Setenv("WHATSBANCHECK_API_KEY", "test-key")
	t.Setenv("WHATSBANCHECK_API_URL", server.URL)
	originalClient := banCheckerHTTPClient
	banCheckerHTTPClient = server.Client()
	defer func() { banCheckerHTTPClient = originalClient }()

	number := "+919562123456"
	var got command.Reply
	err := monitorBanNumber(t.Context(), command.Message{
		Chat: "test@g.us", Sender: "15551234567@s.whatsapp.net",
	}, []string{number}, func(_ context.Context, reply command.Reply) error {
		got = reply
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got.Text, "Monitoring banned number") {
		t.Fatalf("unexpected monitor response: %q", got.Text)
	}
	banMonitors.Lock()
	entry := banMonitors.entries[number]
	if entry != nil {
		delete(banMonitors.entries, number)
		entry.cancel()
	}
	banMonitors.Unlock()
	if entry == nil {
		t.Fatal("expected a registered monitor")
	}
}

func TestMonitorBanNumberDoesNotStartForActiveNumber(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"number":"+919562123456","status":"Not banned"}`))
	}))
	defer server.Close()
	t.Setenv("WHATSBANCHECK_API_KEY", "test-key")
	t.Setenv("WHATSBANCHECK_API_URL", server.URL)
	originalClient := banCheckerHTTPClient
	banCheckerHTTPClient = server.Client()
	defer func() { banCheckerHTTPClient = originalClient }()

	var got command.Reply
	err := monitorBanNumber(t.Context(), command.Message{Chat: "test@g.us"}, []string{"+919562123456"},
		func(_ context.Context, reply command.Reply) error {
			got = reply
			return nil
		})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got.Text, "already active") {
		t.Fatalf("unexpected active-number response: %q", got.Text)
	}
	banMonitors.Lock()
	defer banMonitors.Unlock()
	if banMonitors.entries["+919562123456"] != nil {
		t.Fatal("active number unexpectedly started a monitor")
	}
}

func TestSendBanMonitorCardMentionsRequester(t *testing.T) {
	var got command.Reply
	watcher := banMonitorWatcher{
		chat:      "test@g.us",
		requester: "15551234567@s.whatsapp.net",
		reply: func(_ context.Context, reply command.Reply) error {
			got = reply
			return nil
		},
	}
	err := sendBanMonitorCard("+919562123456", banCheckResult{
		Number: "+919562123456", Status: "Not banned",
	}, watcher)
	if err != nil {
		t.Fatal(err)
	}
	if got.Image == nil || !strings.Contains(got.Image.Caption, "Requested by @15551234567") {
		t.Fatalf("unexpected active-status card reply: %+v", got)
	}
	if len(got.Image.Mentions) != 1 || got.Image.Mentions[0] != watcher.requester {
		t.Fatalf("card mentions = %v, want [%s]", got.Image.Mentions, watcher.requester)
	}
}

func TestBanCheckerEndpointUsesEnvironmentOverrideAndDefault(t *testing.T) {
	t.Setenv("WHATSBANCHECK_API_URL", "")
	if got := banCheckerEndpoint(); got != banCheckerAPIURL {
		t.Fatalf("default endpoint = %q, want %q", got, banCheckerAPIURL)
	}

	const override = "https://example.test/check"
	t.Setenv("WHATSBANCHECK_API_URL", "  "+override+"  ")
	if got := banCheckerEndpoint(); got != override {
		t.Fatalf("configured endpoint = %q, want %q", got, override)
	}
}

func TestFetchBanCheckSendsExpectedRequestAndFormatsResult(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet ||
			r.URL.Query().Get("number") != "+919562123456" ||
			r.URL.Query().Get("refresh") != "1" ||
			r.Header.Get("X-API-Key") != "test-key" {
			t.Errorf("unexpected request: %s %s headers=%v", r.Method, r.URL.String(), r.Header)
		}
		_, _ = w.Write([]byte(`{"number":"+919562123456","status":"Not banned","reason":"No ban on this number","ban_time":null,"ban_reason":null,"appeal_time":null,"email":null,"passkey":false,"device":null,"os":null,"credit":"BanCheck API"}`))
	}))
	defer server.Close()

	result, err := fetchBanCheck(context.Background(), server.Client(), server.URL, "test-key", "+919562123456")
	if err != nil {
		t.Fatal(err)
	}
	formatted, err := formatBanCheckResult(result, "+919562123456")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"*Status:* Not banned", "*Ban time:* —", "*Ban reason:* —", "*Email:* —", "*Passkey:* No", "*Device:* —", "*OS:* —", "*API:* BanCheck API"} {
		if !strings.Contains(formatted, want) {
			t.Errorf("formatted result missing %q: %s", want, formatted)
		}
	}
	if strings.Contains(formatted, "*Reason:*") {
		t.Errorf("formatted result should omit the generic reason: %s", formatted)
	}
}

func TestBanCheckTimesUseKolkataTimezoneAnd12HourFormat(t *testing.T) {
	appealTime, err := json.Marshal(time.Date(2026, time.December, 27, 10, 15, 0, 0, time.UTC).UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	caption, err := formatBanCheckResult(banCheckResult{
		Number:     "+919562123456",
		Status:     "Banned",
		BanTime:    json.RawMessage(`"2026-12-27T01:15:00Z"`),
		AppealTime: appealTime,
	}, "+919562123456")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"*Ban time:* 27 Dec 2026, 06:45 AM", "*Appeal time:* 27 Dec 2026, 03:45 PM"} {
		if !strings.Contains(caption, want) {
			t.Errorf("formatted caption missing %q: %s", want, caption)
		}
	}
}

func TestStatsBanRepliesWithCardAndAPIResultCaption(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"number":"+919562123456","status":"Not banned","reason":"No ban on this number","ban_time":null,"ban_reason":null,"appeal_time":null,"email":"user@example.com","passkey":true,"device":"Pixel 9","os":"Android 15","credit":"BanCheck API"}`))
	}))
	defer server.Close()

	t.Setenv("WHATSBANCHECK_API_URL", server.URL)
	t.Setenv("WHATSBANCHECK_API_KEY", "test-key")
	originalClient := banCheckerHTTPClient
	banCheckerHTTPClient = server.Client()
	defer func() { banCheckerHTTPClient = originalClient }()

	var got command.Reply
	err := banCheckNumber(t.Context(), command.Message{}, []string{"+919562123456"}, func(_ context.Context, reply command.Reply) error {
		got = reply
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.Image == nil || len(got.Image.Data) == 0 {
		t.Fatal("expected statsban to attach a card image")
	}
	if got.Image.MIMEType != "image/jpeg" || got.Image.Width != 1200 || got.Image.Height != 384 {
		t.Fatalf("unexpected image metadata: %+v", got.Image)
	}
	for _, want := range []string{"*Status:* Not banned", "*Ban reason:* —", "*Email:* user@example.com", "*Passkey:* Yes", "*Device:* Pixel 9", "*OS:* Android 15", "*API:* BanCheck API"} {
		if !strings.Contains(got.Image.Caption, want) {
			t.Errorf("caption missing %q: %s", want, got.Image.Caption)
		}
	}
	if strings.Contains(got.Image.Caption, "*Reason:*") {
		t.Errorf("caption should omit the generic reason: %s", got.Image.Caption)
	}
}

func TestFetchBanCheckRejectsAPIErrorAndMalformedResult(t *testing.T) {
	tests := []struct {
		name       string
		statusCode int
		body       string
		wantErr    string
	}{
		{name: "http error", statusCode: http.StatusUnauthorized, body: `{}`, wantErr: "401 Unauthorized"},
		{name: "malformed result", statusCode: http.StatusOK, body: `{"number":"12345678"}`, wantErr: "did not include a status"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tt.statusCode)
				_, _ = w.Write([]byte(tt.body))
			}))
			defer server.Close()

			_, err := fetchBanCheck(context.Background(), server.Client(), server.URL, "test-key", "12345678")
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("fetchBanCheck error = %v, want substring %q", err, tt.wantErr)
			}
		})
	}
}
