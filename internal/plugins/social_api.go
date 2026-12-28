package plugins

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

var socialAPIClient = &http.Client{Timeout: 9 * time.Minute}

func isInstagramMediaURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return false
	}
	host := strings.ToLower(strings.TrimPrefix(u.Hostname(), "www."))
	return host == "instagram.com" || strings.HasSuffix(host, ".instagram.com") || host == "instagr.am"
}

func socialAPIConfigured() bool {
	return strings.TrimSpace(os.Getenv("SOCIAL_DL_API_URL")) != ""
}

func socialAPIBaseURL() (string, error) {
	base := strings.TrimRight(strings.TrimSpace(os.Getenv("SOCIAL_DL_API_URL")), "/")
	u, err := url.Parse(base)
	if err != nil || u.Host == "" || (u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1"))) {
		return "", fmt.Errorf("SOCIAL_DL_API_URL must be an https URL (localhost is allowed for development)")
	}
	return base, nil
}

// searchYouTubeFromSocialAPI searches YouTube via the standalone social-dl service.
func searchYouTubeFromSocialAPI(ctx context.Context, query string, maxResults int) ([]ytdlpSearchResult, error) {
	base, err := socialAPIBaseURL()
	if err != nil {
		return nil, err
	}
	if maxResults <= 0 || maxResults > 5 {
		maxResults = 5
	}
	searchCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()

	endpoint := fmt.Sprintf("%s/api/v1/youtube/search?q=%s&limit=%d", base, url.QueryEscape(strings.TrimSpace(query)), maxResults)
	req, err := http.NewRequestWithContext(searchCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	if apiKey := strings.TrimSpace(os.Getenv("SOCIAL_DL_API_KEY")); apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	resp, err := socialAPIClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("social-dl search request failed: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("read social-dl search response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("social-dl search returned %s: %s", resp.Status, strings.TrimSpace(string(body)))
	}

	var parsed struct {
		Success bool   `json:"success"`
		Error   string `json:"error"`
		Message string `json:"message"`
		Results []struct {
			ID       string  `json:"id"`
			Title    string  `json:"title"`
			URL      string  `json:"url"`
			Duration float64 `json:"duration"`
			Uploader string  `json:"uploader"`
		} `json:"results"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, fmt.Errorf("parse social-dl search response: %w", err)
	}
	if !parsed.Success {
		errMsg := strings.TrimSpace(parsed.Error)
		if errMsg == "" {
			errMsg = strings.TrimSpace(parsed.Message)
		}
		if errMsg == "" {
			errMsg = "search failed"
		}
		return nil, fmt.Errorf("social-dl search error: %s", errMsg)
	}

	results := make([]ytdlpSearchResult, 0, min(len(parsed.Results), maxResults))
	for _, item := range parsed.Results {
		title := strings.TrimSpace(item.Title)
		id := strings.TrimSpace(item.ID)
		watchURL := strings.TrimSpace(item.URL)
		if watchURL == "" && id != "" {
			watchURL = "https://www.youtube.com/watch?v=" + id
		}
		if title == "" || watchURL == "" {
			continue
		}
		results = append(results, ytdlpSearchResult{
			ID:       id,
			Title:    title,
			URL:      watchURL,
			Duration: item.Duration,
			Channel:  strings.TrimSpace(item.Uploader),
		})
		if len(results) >= maxResults {
			break
		}
	}
	if len(results) == 0 {
		return nil, fmt.Errorf("no matching tracks found")
	}
	return results, nil
}

// downloadFromSocialAPI receives a media file from the standalone social-dl service.
func downloadFromSocialAPI(ctx context.Context, mediaURL, format string) (*mediaFile, error) {
	base, err := socialAPIBaseURL()
	if err != nil {
		return nil, err
	}
	apiKey := strings.TrimSpace(os.Getenv("SOCIAL_DL_API_KEY"))
	if apiKey == "" {
		return nil, fmt.Errorf("SOCIAL_DL_API_KEY is not configured")
	}
	body, _ := json.Marshal(struct {
		URL    string `json:"url"`
		Format string `json:"format"`
	}{URL: mediaURL, Format: format})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/download", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+apiKey)
	resp, err := socialAPIClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("social-dl API request failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return nil, fmt.Errorf("social-dl API returned %s: %s", resp.Status, strings.TrimSpace(string(msg)))
	}
	if resp.ContentLength > maxFileSize {
		return nil, fmt.Errorf("download exceeds the 2 GB limit")
	}
	tmpDir, err := os.MkdirTemp("", "sonicos-social-api-*")
	if err != nil {
		return nil, err
	}
	ext := ".mp4"
	mimeType := "video/mp4"
	if format == "audio" {
		ext, mimeType = ".mp3", "audio/mpeg"
	}
	path := filepath.Join(tmpDir, "media"+ext)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
	if err != nil {
		_ = os.RemoveAll(tmpDir)
		return nil, err
	}
	n, copyErr := io.Copy(f, io.LimitReader(resp.Body, maxFileSize+1))
	closeErr := f.Close()
	if copyErr != nil || closeErr != nil || n == 0 || n > maxFileSize {
		_ = os.RemoveAll(tmpDir)
		if copyErr != nil {
			return nil, copyErr
		}
		if closeErr != nil {
			return nil, closeErr
		}
		return nil, fmt.Errorf("download response is empty or exceeds the 2 GB limit")
	}
	mf, err := finalizeMedia(ctx, path, mimeType)
	if err != nil {
		_ = os.RemoveAll(tmpDir)
		return nil, err
	}
	mf.cleanup = func() { _ = os.RemoveAll(tmpDir) }
	return mf, nil
}
