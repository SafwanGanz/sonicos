package api

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

const maxWebMediaUpload = 64 << 20

func (s *Server) handleWAChats(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		s.writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	chats := s.bot.WebChats(r.Context())
	s.json(w, http.StatusOK, map[string]any{"chats": chats})
}

func (s *Server) handleWAChatRoute(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/api/wa/chats/")
	parts := strings.Split(strings.Trim(rest, "/"), "/")
	if len(parts) != 2 {
		s.writeError(w, http.StatusNotFound, "not found")
		return
	}
	chatJID, err := url.PathUnescape(parts[0])
	if err != nil || strings.TrimSpace(chatJID) == "" {
		s.writeError(w, http.StatusBadRequest, "invalid chat jid")
		return
	}

	switch parts[1] {
	case "messages":
		if r.Method != http.MethodGet {
			s.writeError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		msgs := s.bot.WebMessages(chatJID)
		s.bot.MarkWebChatRead(r.Context(), chatJID)
		s.json(w, http.StatusOK, map[string]any{"messages": msgs})
	case "read":
		if r.Method != http.MethodPost {
			s.writeError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		s.bot.MarkWebChatRead(r.Context(), chatJID)
		s.json(w, http.StatusOK, map[string]any{"ok": true})
	default:
		s.writeError(w, http.StatusNotFound, "not found")
	}
}

func (s *Server) handleWASendText(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		s.writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req struct {
		ChatJID      string `json:"chat_jid"`
		Text         string `json:"text"`
		QuotedID     string `json:"quoted_id"`
		QuotedSender string `json:"quoted_sender"`
		QuotedText   string `json:"quoted_text"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		s.writeError(w, http.StatusBadRequest, "invalid json payload")
		return
	}
	msg, err := s.bot.SendWebText(r.Context(), req.ChatJID, req.Text, req.QuotedID, req.QuotedSender, req.QuotedText)
	if err != nil {
		s.writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.json(w, http.StatusOK, map[string]any{"message": msg})
}

func (s *Server) handleWAOpenChat(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		s.writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req struct {
		Target string `json:"target"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&req); err != nil {
		s.writeError(w, http.StatusBadRequest, "invalid json payload")
		return
	}
	chat, err := s.bot.OpenWebChat(r.Context(), req.Target)
	if err != nil {
		s.writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.json(w, http.StatusOK, map[string]any{"chat": chat})
}

func (s *Server) handleWASimulateIncoming(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		s.writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req struct {
		ChatJID string `json:"chat_jid"`
		Text    string `json:"text"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		s.writeError(w, http.StatusBadRequest, "invalid json payload")
		return
	}
	msg, err := s.bot.SimulateIncomingWebText(r.Context(), req.ChatJID, req.Text)
	if err != nil {
		s.writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.json(w, http.StatusOK, map[string]any{"message": msg})
}

func (s *Server) handleWASendMedia(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		s.writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxWebMediaUpload)
	if err := r.ParseMultipartForm(maxWebMediaUpload); err != nil {
		s.writeError(w, http.StatusBadRequest, "file too large or invalid multipart form")
		return
	}
	chatJID := strings.TrimSpace(r.FormValue("chat_jid"))
	kind := strings.ToLower(strings.TrimSpace(r.FormValue("kind")))
	caption := r.FormValue("caption")

	file, header, err := r.FormFile("file")
	if err != nil {
		s.writeError(w, http.StatusBadRequest, "file is required")
		return
	}
	defer file.Close()

	data, err := io.ReadAll(io.LimitReader(file, maxWebMediaUpload))
	if err != nil {
		s.writeError(w, http.StatusBadRequest, "failed to read file")
		return
	}

	mimeType := header.Header.Get("Content-Type")
	msg, err := s.bot.SendWebMedia(r.Context(), chatJID, kind, caption, header.Filename, mimeType, data)
	if err != nil {
		s.writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.json(w, http.StatusOK, map[string]any{"message": msg})
}

func (s *Server) handleWAMedia(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		s.writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, "/api/wa/media/")
	parts := strings.Split(strings.Trim(rest, "/"), "/")
	if len(parts) != 2 {
		s.writeError(w, http.StatusNotFound, "not found")
		return
	}
	chatJID, err1 := url.PathUnescape(parts[0])
	msgID, err2 := url.PathUnescape(parts[1])
	if err1 != nil || err2 != nil || chatJID == "" || msgID == "" {
		s.writeError(w, http.StatusBadRequest, "invalid media path")
		return
	}
	data, mime, fileName, err := s.bot.WebMedia(r.Context(), chatJID, msgID)
	if err != nil {
		s.writeError(w, http.StatusNotFound, err.Error())
		return
	}
	if mime == "" {
		mime = "application/octet-stream"
	}
	w.Header().Set("Content-Type", mime)
	w.Header().Set("Cache-Control", "private, max-age=3600")
	if fileName != "" {
		disp := "inline"
		if !strings.HasPrefix(mime, "image/") && !strings.HasPrefix(mime, "video/") && !strings.HasPrefix(mime, "audio/") && mime != "application/pdf" {
			disp = "attachment"
		}
		w.Header().Set("Content-Disposition", fmt.Sprintf("%s; filename=%q", disp, fileName))
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}
