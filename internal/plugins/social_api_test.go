package plugins

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSearchYouTubeUsesSocialAPIWhenConfigured(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet ||
			r.URL.Path != "/api/v1/youtube/search" ||
			r.URL.Query().Get("q") != "fire song" ||
			r.URL.Query().Get("limit") != "3" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.String())
		}
		_, _ = w.Write([]byte(`{"platform":"youtube","results":[{"id":"ke_m_5qo95U","title":"Fire Song (Telugu) - Video","url":"https://www.youtube.com/watch?v=ke_m_5qo95U","duration":224,"uploader":"Saregama Telugu"}],"success":true}`))
	}))
	defer server.Close()

	t.Setenv("SOCIAL_DL_API_URL", server.URL)
	t.Setenv("SOCIAL_DL_API_KEY", "")
	originalClient := socialAPIClient
	socialAPIClient = server.Client()
	defer func() { socialAPIClient = originalClient }()

	results, err := searchYouTube(context.Background(), "fire song", 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 {
		t.Fatalf("got %d results, want 1", len(results))
	}
	if results[0].ID != "ke_m_5qo95U" ||
		results[0].Title != "Fire Song (Telugu) - Video" ||
		results[0].URL != "https://www.youtube.com/watch?v=ke_m_5qo95U" ||
		results[0].Duration != 224 ||
		results[0].Channel != "Saregama Telugu" {
		t.Fatalf("unexpected search result: %+v", results[0])
	}
}
