package whatsapp

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	command "github.com/SafwanGanz/Sonicos/internal/commands"
	"github.com/polymorfa/hypermeow"
	"github.com/polymorfa/hypermeow/proto/waE2E"
	"github.com/polymorfa/hypermeow/types"
	"github.com/polymorfa/hypermeow/types/events"
	xdraw "golang.org/x/image/draw"
	"google.golang.org/protobuf/proto"
)

const maxWebMessagesPerChat = 250

type WebChat struct {
	JID           string `json:"jid"`
	Name          string `json:"name"`
	IsGroup       bool   `json:"is_group"`
	LastMessage   string `json:"last_message"`
	LastKind      string `json:"last_kind"`
	LastTimestamp int64  `json:"last_timestamp"`
	UnreadCount   int    `json:"unread_count"`
	FromMe        bool   `json:"from_me"`
}

type WebMessageKey struct {
	RemoteJID   string `json:"remoteJid"`
	FromMe      bool   `json:"fromMe"`
	ID          string `json:"id"`
	Participant string `json:"participant,omitempty"`
}

type WebMessage struct {
	ID           string         `json:"id"`
	Key          *WebMessageKey `json:"key,omitempty"`
	ChatJID      string         `json:"chat_jid"`
	SenderJID    string         `json:"sender_jid"`
	SenderName   string         `json:"sender_name"`
	FromMe       bool           `json:"from_me"`
	Timestamp    int64          `json:"timestamp"`
	Kind         string         `json:"kind"`
	Text         string         `json:"text,omitempty"`
	Caption      string         `json:"caption,omitempty"`
	MIMEType     string         `json:"mime_type,omitempty"`
	FileName     string         `json:"file_name,omitempty"`
	FileSize     uint64         `json:"file_size,omitempty"`
	Duration     uint32         `json:"duration,omitempty"`
	PageCount    uint32         `json:"page_count,omitempty"`
	QuotedID     string         `json:"quoted_id,omitempty"`
	QuotedSender string         `json:"quoted_sender,omitempty"`
	QuotedText   string         `json:"quoted_text,omitempty"`
	HasMedia     bool           `json:"has_media,omitempty"`
	MediaURL     string         `json:"media_url,omitempty"`
	Status       string         `json:"status,omitempty"`
	Simulated    bool           `json:"simulated,omitempty"`

	media       whatsmeow.DownloadableMessage
	cachedMedia []byte
}

type webChatStore struct {
	mu       sync.RWMutex
	chats    map[string]*WebChat
	messages map[string][]*WebMessage
	msgIndex map[string]*WebMessage
}

func newWebChatStore() *webChatStore {
	return &webChatStore{
		chats:    make(map[string]*WebChat),
		messages: make(map[string][]*WebMessage),
		msgIndex: make(map[string]*WebMessage),
	}
}

func (b *Bot) ensureWebStore() *webChatStore {
	b.webOnce.Do(func() {
		b.webStore = newWebChatStore()
	})
	return b.webStore
}

func (b *Bot) ObserveWebMessage(evt *events.Message) {
	if evt == nil || evt.Message == nil {
		return
	}
	chatJID := evt.Info.Chat.ToNonAD()
	if chatJID.IsEmpty() || chatJID == types.StatusBroadcastJID || chatJID.IsBroadcastList() {
		return
	}
	msg := extractWebMessage(evt)
	if msg == nil {
		return
	}

	chatKey := chatJID.String()
	isGroup := chatJID.Server == types.GroupServer
	chatName := b.resolveWebChatName(chatJID, evt.Info.PushName, evt.Info.IsFromMe, isGroup)

	store := b.ensureWebStore()
	chatCopy := store.upsertMessage(chatKey, chatName, isGroup, msg, !evt.Info.IsFromMe)

	b.emitEvent("wa_message", msg)
	b.emitEvent("wa_chat", chatCopy)
}

func (b *Bot) resolveWebChatName(chatJID types.JID, pushName string, fromMe, isGroup bool) string {
	chatKey := chatJID.String()
	if isGroup {
		if b.client != nil && b.client.IsConnected() {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			info, err := b.client.GetGroupInfo(ctx, chatJID)
			cancel()
			if err == nil && strings.TrimSpace(info.Name) != "" {
				return strings.TrimSpace(info.Name)
			}
		}
		return chatKey
	}
	if b.client != nil && b.client.Store != nil && b.client.Store.Contacts != nil {
		if contact, err := b.client.Store.Contacts.GetContact(context.Background(), chatJID); err == nil && contact.Found {
			for _, candidate := range []string{contact.FullName, contact.PushName, contact.BusinessName, contact.FirstName} {
				if strings.TrimSpace(candidate) != "" {
					return strings.TrimSpace(candidate)
				}
			}
		}
	}
	if !fromMe && strings.TrimSpace(pushName) != "" {
		return strings.TrimSpace(pushName)
	}
	if chatJID.User != "" {
		return "+" + chatJID.User
	}
	return chatKey
}

func (s *webChatStore) upsertMessage(chatKey, chatName string, isGroup bool, msg *WebMessage, incrementUnread bool) WebChat {
	s.mu.Lock()
	defer s.mu.Unlock()

	idxKey := chatKey + ":" + msg.ID
	if existing, ok := s.msgIndex[idxKey]; ok {
		if msg.cachedMedia != nil && existing.cachedMedia == nil {
			existing.cachedMedia = msg.cachedMedia
		}
		if c, ok := s.chats[chatKey]; ok {
			return *c
		}
	}

	s.msgIndex[idxKey] = msg
	list := append(s.messages[chatKey], msg)
	if len(list) > maxWebMessagesPerChat {
		dropped := list[0]
		delete(s.msgIndex, chatKey+":"+dropped.ID)
		list = list[1:]
	}
	s.messages[chatKey] = list

	chat, ok := s.chats[chatKey]
	if !ok {
		chat = &WebChat{
			JID:     chatKey,
			Name:    chatName,
			IsGroup: isGroup,
		}
		s.chats[chatKey] = chat
	} else if chatName != "" && (chat.Name == "" || chat.Name == chatKey || strings.HasPrefix(chat.Name, "+")) {
		chat.Name = chatName
	}

	if msg.Timestamp >= chat.LastTimestamp {
		chat.LastTimestamp = msg.Timestamp
		chat.LastKind = msg.Kind
		chat.LastMessage = webMessagePreview(msg)
		chat.FromMe = msg.FromMe
	}
	if incrementUnread {
		chat.UnreadCount++
	}
	return *chat
}

func webMessagePreview(msg *WebMessage) string {
	switch msg.Kind {
	case "text":
		return msg.Text
	case "image":
		if msg.Caption != "" {
			return "📷 " + msg.Caption
		}
		return "📷 Photo"
	case "video":
		if msg.Caption != "" {
			return "🎥 " + msg.Caption
		}
		return "🎥 Video"
	case "ptt":
		return "🎤 Voice message"
	case "audio":
		return "🎵 Audio"
	case "sticker":
		return "✨ Sticker"
	case "document":
		if msg.FileName != "" {
			return "📄 " + msg.FileName
		}
		return "📄 Document"
	default:
		if msg.Text != "" {
			return msg.Text
		}
		return "Message"
	}
}

func extractWebMessage(evt *events.Message) *WebMessage {
	unwrapped := unwrapWebMessage(evt.Message)
	if unwrapped == nil {
		return nil
	}

	chatKey := evt.Info.Chat.ToNonAD().String()
	senderJID := evt.Info.Sender.ToNonAD().String()
	senderName := strings.TrimSpace(evt.Info.PushName)
	if evt.Info.IsFromMe {
		senderName = "You"
	} else if senderName == "" {
		senderName = evt.Info.Sender.User
	}

	ts := evt.Info.Timestamp.UnixMilli()
	if ts <= 0 {
		ts = time.Now().UnixMilli()
	}

	msg := &WebMessage{
		ID: string(evt.Info.ID),
		Key: &WebMessageKey{
			RemoteJID: chatKey,
			FromMe:    evt.Info.IsFromMe,
			ID:        string(evt.Info.ID),
		},
		ChatJID:    chatKey,
		SenderJID:  senderJID,
		SenderName: senderName,
		FromMe:     evt.Info.IsFromMe,
		Timestamp:  ts,
		Status:     "delivered",
	}
	if evt.Info.Chat.Server == types.GroupServer && senderJID != "" {
		msg.Key.Participant = senderJID
	}
	if evt.Info.IsFromMe {
		msg.Status = "sent"
	}

	var ctxInfo *waE2E.ContextInfo

	switch {
	case unwrapped.GetConversation() != "":
		msg.Kind = "text"
		msg.Text = unwrapped.GetConversation()
	case unwrapped.GetExtendedTextMessage() != nil:
		ext := unwrapped.GetExtendedTextMessage()
		msg.Kind = "text"
		msg.Text = ext.GetText()
		ctxInfo = ext.GetContextInfo()
	case unwrapped.GetImageMessage() != nil:
		img := unwrapped.GetImageMessage()
		msg.Kind = "image"
		msg.Caption = img.GetCaption()
		msg.MIMEType = img.GetMimetype()
		msg.FileSize = img.GetFileLength()
		msg.HasMedia = true
		msg.media = img
		ctxInfo = img.GetContextInfo()
	case unwrapped.GetVideoMessage() != nil:
		vid := unwrapped.GetVideoMessage()
		msg.Kind = "video"
		msg.Caption = vid.GetCaption()
		msg.MIMEType = vid.GetMimetype()
		msg.FileSize = vid.GetFileLength()
		msg.Duration = vid.GetSeconds()
		msg.HasMedia = true
		msg.media = vid
		ctxInfo = vid.GetContextInfo()
	case unwrapped.GetAudioMessage() != nil:
		aud := unwrapped.GetAudioMessage()
		if aud.GetPTT() {
			msg.Kind = "ptt"
		} else {
			msg.Kind = "audio"
		}
		msg.MIMEType = aud.GetMimetype()
		msg.FileSize = aud.GetFileLength()
		msg.Duration = aud.GetSeconds()
		msg.HasMedia = true
		msg.media = aud
		ctxInfo = aud.GetContextInfo()
	case unwrapped.GetStickerMessage() != nil:
		stk := unwrapped.GetStickerMessage()
		msg.Kind = "sticker"
		msg.MIMEType = stk.GetMimetype()
		if msg.MIMEType == "" {
			msg.MIMEType = "image/webp"
		}
		msg.FileSize = stk.GetFileLength()
		msg.HasMedia = true
		msg.media = stk
		ctxInfo = stk.GetContextInfo()
	case unwrapped.GetDocumentMessage() != nil:
		doc := unwrapped.GetDocumentMessage()
		msg.Kind = "document"
		msg.FileName = doc.GetFileName()
		if msg.FileName == "" {
			msg.FileName = doc.GetTitle()
		}
		msg.Caption = doc.GetCaption()
		msg.MIMEType = doc.GetMimetype()
		msg.FileSize = doc.GetFileLength()
		msg.PageCount = doc.GetPageCount()
		msg.HasMedia = true
		msg.media = doc
		ctxInfo = doc.GetContextInfo()
	default:
		kind, preview := messageLogSummary(unwrapped)
		if preview == "" || preview == "[empty]" {
			return nil
		}
		msg.Kind = "text"
		if kind != "" && kind != "text" {
			msg.Text = "[" + kind + "] " + preview
		} else {
			msg.Text = preview
		}
	}

	if msg.HasMedia {
		msg.MediaURL = fmt.Sprintf("/api/wa/media/%s/%s", chatKey, msg.ID)
	}

	if ctxInfo != nil && ctxInfo.GetStanzaID() != "" {
		msg.QuotedID = ctxInfo.GetStanzaID()
		msg.QuotedSender = ctxInfo.GetParticipant()
		if qm := ctxInfo.GetQuotedMessage(); qm != nil {
			_, qPreview := messageLogSummary(qm)
			msg.QuotedText = qPreview
		}
	}

	return msg
}

func unwrapWebMessage(msg *waE2E.Message) *waE2E.Message {
	if msg == nil {
		return nil
	}
	for i := 0; i < 4 && msg != nil; i++ {
		switch {
		case msg.GetEphemeralMessage() != nil:
			msg = msg.GetEphemeralMessage().GetMessage()
		case msg.GetViewOnceMessage() != nil:
			msg = msg.GetViewOnceMessage().GetMessage()
		case msg.GetViewOnceMessageV2() != nil:
			msg = msg.GetViewOnceMessageV2().GetMessage()
		case msg.GetViewOnceMessageV2Extension() != nil:
			msg = msg.GetViewOnceMessageV2Extension().GetMessage()
		case msg.GetDocumentWithCaptionMessage() != nil:
			msg = msg.GetDocumentWithCaptionMessage().GetMessage()
		default:
			return msg
		}
	}
	return msg
}

func (b *Bot) WebChats(ctx context.Context) []WebChat {
	store := b.ensureWebStore()

	store.mu.RLock()
	merged := make(map[string]WebChat, len(store.chats))
	for k, c := range store.chats {
		merged[k] = *c
	}
	store.mu.RUnlock()

	if b.client != nil && b.client.IsConnected() {
		gCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
		groups, err := b.client.GetJoinedGroups(gCtx)
		cancel()
		if err == nil {
			for _, g := range groups {
				if g == nil {
					continue
				}
				key := g.JID.ToNonAD().String()
				name := strings.TrimSpace(g.Name)
				if existing, ok := merged[key]; ok {
					if name != "" {
						existing.Name = name
						merged[key] = existing
					}
				} else {
					if name == "" {
						name = key
					}
					merged[key] = WebChat{
						JID:     key,
						Name:    name,
						IsGroup: true,
					}
				}
			}
		}
	}

	if b.client != nil && b.client.Store != nil && b.client.Store.Contacts != nil {
		if contacts, err := b.client.Store.Contacts.GetAllContacts(ctx); err == nil {
			for jid, info := range contacts {
				if jid.Server != types.DefaultUserServer && jid.Server != types.HiddenUserServer {
					continue
				}
				key := jid.ToNonAD().String()
				name := ""
				for _, candidate := range []string{info.FullName, info.PushName, info.BusinessName, info.FirstName} {
					if strings.TrimSpace(candidate) != "" {
						name = strings.TrimSpace(candidate)
						break
					}
				}
				if existing, ok := merged[key]; ok {
					if name != "" && (existing.Name == "" || existing.Name == key || strings.HasPrefix(existing.Name, "+")) {
						existing.Name = name
						merged[key] = existing
					}
				} else if name != "" {
					merged[key] = WebChat{
						JID:     key,
						Name:    name,
						IsGroup: false,
					}
				}
			}
		}
	}

	out := make([]WebChat, 0, len(merged))
	for _, c := range merged {
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].LastTimestamp != out[j].LastTimestamp {
			return out[i].LastTimestamp > out[j].LastTimestamp
		}
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out
}

func (b *Bot) WebMessages(chatJID string) []WebMessage {
	store := b.ensureWebStore()
	store.mu.RLock()
	defer store.mu.RUnlock()

	list := store.messages[chatJID]
	out := make([]WebMessage, len(list))
	for i, m := range list {
		out[i] = *m
	}
	return out
}

func (b *Bot) MarkWebChatRead(ctx context.Context, chatJID string) {
	store := b.ensureWebStore()
	store.mu.Lock()
	if c, ok := store.chats[chatJID]; ok {
		c.UnreadCount = 0
	}
	var unreadIDs []types.MessageID
	for _, m := range store.messages[chatJID] {
		if !m.FromMe && m.Status != "read" {
			m.Status = "read"
			unreadIDs = append(unreadIDs, types.MessageID(m.ID))
		}
	}
	store.mu.Unlock()

	if len(unreadIDs) > 0 && b.client != nil && b.client.IsConnected() {
		if parsed, err := types.ParseJID(chatJID); err == nil {
			rCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
			_ = b.client.MarkRead(rCtx, unreadIDs, time.Now(), parsed, types.EmptyJID)
			cancel()
		}
	}
}

func (b *Bot) WebMedia(ctx context.Context, chatJID, msgID string) ([]byte, string, string, error) {
	store := b.ensureWebStore()
	store.mu.RLock()
	msg, ok := store.msgIndex[chatJID+":"+msgID]
	if !ok {
		store.mu.RUnlock()
		return nil, "", "", fmt.Errorf("media not found")
	}
	cached := msg.cachedMedia
	media := msg.media
	mime := msg.MIMEType
	fileName := msg.FileName
	store.mu.RUnlock()

	if len(cached) > 0 {
		if mime == "" {
			mime = http.DetectContentType(cached)
		}
		return cached, mime, fileName, nil
	}
	if media == nil {
		return nil, "", "", fmt.Errorf("no downloadable media attached")
	}
	if b.client == nil || !b.client.IsConnected() {
		return nil, "", "", fmt.Errorf("WhatsApp is not connected")
	}

	dlCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	data, err := b.client.Download(dlCtx, media)
	if err != nil {
		return nil, "", "", err
	}
	if mime == "" {
		mime = http.DetectContentType(data)
	}

	store.mu.Lock()
	msg.cachedMedia = data
	store.mu.Unlock()
	return data, mime, fileName, nil
}

func (b *Bot) parseWebTargetJID(raw string) (types.JID, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return types.EmptyJID, fmt.Errorf("phone number or JID is required")
	}
	if strings.Contains(trimmed, "@") {
		parsed, err := types.ParseJID(trimmed)
		if err != nil || parsed.IsEmpty() {
			return types.EmptyJID, fmt.Errorf("invalid JID")
		}
		return parsed.ToNonAD(), nil
	}
	var digits strings.Builder
	for _, r := range trimmed {
		if r >= '0' && r <= '9' {
			digits.WriteRune(r)
		}
	}
	if digits.Len() < 7 || digits.Len() > 15 {
		return types.EmptyJID, fmt.Errorf("invalid phone number")
	}
	return types.JID{User: digits.String(), Server: types.DefaultUserServer}, nil
}

func (b *Bot) OpenWebChat(ctx context.Context, targetRaw string) (WebChat, error) {
	target, err := b.parseWebTargetJID(targetRaw)
	if err != nil {
		return WebChat{}, err
	}
	chatKey := target.String()
	isGroup := target.Server == types.GroupServer
	chatName := b.resolveWebChatName(target, "", false, isGroup)

	store := b.ensureWebStore()
	store.mu.Lock()
	chat, ok := store.chats[chatKey]
	if !ok {
		chat = &WebChat{
			JID:     chatKey,
			Name:    chatName,
			IsGroup: isGroup,
		}
		store.chats[chatKey] = chat
	}
	copyChat := *chat
	store.mu.Unlock()

	b.emitEvent("wa_chat", copyChat)
	return copyChat, nil
}

func (b *Bot) SimulateIncomingWebText(ctx context.Context, targetRaw, text string) (WebMessage, error) {
	target, err := b.parseWebTargetJID(targetRaw)
	if err != nil {
		return WebMessage{}, err
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return WebMessage{}, fmt.Errorf("message text is required")
	}

	msgID := fmt.Sprintf("3EB0%X", time.Now().UnixNano())
	if b.client != nil {
		if generated := b.client.GenerateMessageID(); generated != "" {
			msgID = string(generated)
		}
	}

	chatKey := target.String()
	isGroup := target.Server == types.GroupServer
	chatName := b.resolveWebChatName(target, "", false, isGroup)

	msg := &WebMessage{
		ID: msgID,
		Key: &WebMessageKey{
			RemoteJID: chatKey,
			FromMe:    false,
			ID:        msgID,
		},
		ChatJID:    chatKey,
		SenderJID:  chatKey,
		SenderName: chatName,
		FromMe:     false,
		Timestamp:  time.Now().UnixMilli(),
		Kind:       "text",
		Text:       text,
		Status:     "delivered",
		Simulated:  true,
	}
	if isGroup {
		msg.Key.Participant = chatKey
	}

	chatCopy := b.ensureWebStore().upsertMessage(chatKey, chatName, isGroup, msg, false)
	b.emitEvent("wa_message", msg)
	b.emitEvent("wa_chat", chatCopy)
	return *msg, nil
}

func (b *Bot) SendWebText(ctx context.Context, chatJID, text, quotedID, quotedSender, quotedText string) (WebMessage, error) {
	if b.client == nil || !b.client.IsConnected() {
		return WebMessage{}, fmt.Errorf("WhatsApp is not connected")
	}
	target, err := types.ParseJID(strings.TrimSpace(chatJID))
	if err != nil || target.IsEmpty() {
		return WebMessage{}, fmt.Errorf("invalid chat JID")
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return WebMessage{}, fmt.Errorf("message text is required")
	}

	var waMsg *waE2E.Message
	if strings.TrimSpace(quotedID) != "" {
		participant := target.ToNonAD().String()
		if strings.TrimSpace(quotedSender) != "" {
			participant = strings.TrimSpace(quotedSender)
		}
		waMsg = &waE2E.Message{
			ExtendedTextMessage: &waE2E.ExtendedTextMessage{
				Text: proto.String(text),
				ContextInfo: &waE2E.ContextInfo{
					StanzaID:      proto.String(quotedID),
					Participant:   proto.String(participant),
					RemoteJID:     proto.String(target.ToNonAD().String()),
					QuotedMessage: &waE2E.Message{Conversation: proto.String(quotedText)},
				},
			},
		}
	} else {
		waMsg = &waE2E.Message{Conversation: proto.String(text)}
	}

	sendCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	resp, err := b.client.SendMessage(sendCtx, target, waMsg)
	if err != nil {
		return WebMessage{}, err
	}

	msg := &WebMessage{
		ID: string(resp.ID),
		Key: &WebMessageKey{
			RemoteJID: target.ToNonAD().String(),
			FromMe:    true,
			ID:        string(resp.ID),
		},
		ChatJID:      target.ToNonAD().String(),
		SenderJID:    b.ownJIDString(),
		SenderName:   "You",
		FromMe:       true,
		Timestamp:    resp.Timestamp.UnixMilli(),
		Kind:         "text",
		Text:         text,
		QuotedID:     quotedID,
		QuotedSender: quotedSender,
		QuotedText:   quotedText,
		Status:       "sent",
	}
	if msg.Timestamp <= 0 {
		msg.Timestamp = time.Now().UnixMilli()
	}
	chatName := b.resolveWebChatName(target.ToNonAD(), "", true, target.Server == types.GroupServer)
	chatCopy := b.ensureWebStore().upsertMessage(msg.ChatJID, chatName, target.Server == types.GroupServer, msg, false)
	b.emitEvent("wa_message", msg)
	b.emitEvent("wa_chat", chatCopy)
	return *msg, nil
}

func (b *Bot) SendWebMedia(ctx context.Context, chatJID, kind, caption, fileName, mimeType string, data []byte) (WebMessage, error) {
	if b.client == nil || !b.client.IsConnected() {
		return WebMessage{}, fmt.Errorf("WhatsApp is not connected")
	}
	target, err := types.ParseJID(strings.TrimSpace(chatJID))
	if err != nil || target.IsEmpty() {
		return WebMessage{}, fmt.Errorf("invalid chat JID")
	}
	if len(data) == 0 {
		return WebMessage{}, fmt.Errorf("empty file")
	}

	if mimeType == "" {
		mimeType = http.DetectContentType(data)
	}

	var waMsg *waE2E.Message
	var duration uint32

	switch kind {
	case "image":
		waMsg, err = b.encodeImageReply(ctx, command.ImageReply{
			Data:     data,
			MIMEType: mimeType,
			Caption:  caption,
		}, nil)
	case "video":
		waMsg, err = b.encodeVideoReply(ctx, command.VideoReply{
			Data:    data,
			Caption: caption,
		}, nil)
	case "ptt", "audio":
		isPTT := kind == "ptt"
		if isPTT && !strings.Contains(strings.ToLower(mimeType), "ogg") {
			if converted, convErr := convertToOggOpus(ctx, data); convErr == nil && len(converted) > 0 {
				data = converted
				mimeType = "audio/ogg; codecs=opus"
			}
		}
		waMsg, err = b.encodeAudioReply(ctx, command.AudioReply{
			Data:     data,
			MIMEType: mimeType,
			PTT:      isPTT,
			Seconds:  1,
		}, nil)
		duration = 1
	case "sticker":
		upload, uerr := b.client.Upload(ctx, data, whatsmeow.MediaImage)
		if uerr != nil {
			return WebMessage{}, uerr
		}
		waMsg = &waE2E.Message{
			StickerMessage: &waE2E.StickerMessage{
				URL:               proto.String(upload.URL),
				DirectPath:        proto.String(upload.DirectPath),
				MediaKey:          upload.MediaKey,
				FileEncSHA256:     upload.FileEncSHA256,
				FileSHA256:        upload.FileSHA256,
				FileLength:        proto.Uint64(upload.FileLength),
				Mimetype:          proto.String("image/webp"),
				MediaKeyTimestamp: proto.Int64(time.Now().Unix()),
			},
		}
		mimeType = "image/webp"
	default:
		kind = "document"
		if fileName == "" {
			fileName = "document"
		}
		waMsg, err = b.encodeDocumentReply(ctx, command.DocumentReply{
			Data:     data,
			MIMEType: mimeType,
			FileName: fileName,
			Caption:  caption,
		}, nil)
	}
	if err != nil {
		return WebMessage{}, err
	}

	sendCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	resp, err := b.client.SendMessage(sendCtx, target, waMsg)
	if err != nil {
		return WebMessage{}, err
	}

	chatKey := target.ToNonAD().String()
	msg := &WebMessage{
		ID:          string(resp.ID),
		ChatJID:     chatKey,
		SenderJID:   b.ownJIDString(),
		SenderName:  "You",
		FromMe:      true,
		Timestamp:   resp.Timestamp.UnixMilli(),
		Kind:        kind,
		Caption:     caption,
		MIMEType:    mimeType,
		FileName:    fileName,
		FileSize:    uint64(len(data)),
		Duration:    duration,
		HasMedia:    true,
		MediaURL:    fmt.Sprintf("/api/wa/media/%s/%s", chatKey, string(resp.ID)),
		Status:      "sent",
		cachedMedia: data,
	}
	if msg.Timestamp <= 0 {
		msg.Timestamp = time.Now().UnixMilli()
	}
	chatName := b.resolveWebChatName(target.ToNonAD(), "", true, target.Server == types.GroupServer)
	chatCopy := b.ensureWebStore().upsertMessage(chatKey, chatName, target.Server == types.GroupServer, msg, false)
	b.emitEvent("wa_message", msg)
	b.emitEvent("wa_chat", chatCopy)
	return *msg, nil
}

func (b *Bot) SendCallRecordingToOwners(filePath, groupJID string, duration time.Duration) {
	defer os.Remove(filePath)
	if b.client == nil || !b.client.IsConnected() {
		slog.Warn("cannot send call recording: WhatsApp client is disconnected")
		return
	}
	owners := b.ownerJIDs()
	if len(owners) == 0 {
		slog.Warn("cannot send call recording: no owners configured")
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	groupName := strings.TrimSpace(groupJID)
	var thumbnail []byte
	jid, err := types.ParseJID(groupJID)
	if err != nil {
		slog.Warn("parse group JID for call recording metadata failed", "group", groupJID, "error", err)
	} else {
		if info, infoErr := b.client.GetGroupInfo(ctx, jid); infoErr != nil {
			slog.Warn("get call recording group name failed", "group", groupJID, "error", infoErr)
		} else if name := strings.TrimSpace(info.Name); name != "" {
			groupName = name
		}
		picture, pictureErr := b.client.GetProfilePictureInfo(ctx, jid, nil)
		if pictureErr != nil {
			slog.Warn("get call recording group picture failed", "group", groupJID, "error", pictureErr)
		} else if picture != nil && picture.URL != "" {
			thumbnail, err = downloadGroupThumbnail(ctx, picture.URL)
			if err != nil {
				slog.Warn("download call recording group picture failed", "group", groupJID, "error", err)
				thumbnail = nil
			}
		}
	}

	recordedAt := time.Now()
	title := "Call recording - " + groupName
	description := fmt.Sprintf("Recorded from the WhatsApp group %s on %s. Duration: %s.",
		groupName, recordedAt.Format("2006-01-02 15:04:05 MST"), duration.Round(time.Second))
	mp3Path, err := convertCallRecordingToMP3(ctx, filePath, title, description, groupName, thumbnail)
	if err != nil {
		slog.Error("convert call recording to MP3 failed", "group", groupJID, "error", err)
		return
	}
	defer os.Remove(mp3Path)
	data, err := os.ReadFile(mp3Path)
	if err != nil {
		slog.Error("read converted call recording failed", "group", groupJID, "error", err)
		return
	}
	caption := fmt.Sprintf("🎙️ %s (%s)\nGroup: %s", title, duration.Round(time.Second), groupName)
	fileName := fmt.Sprintf("call-%s.mp3", recordedAt.Format("20060102-150405"))
	for _, jidStr := range owners {
		target, err := types.ParseJID(jidStr)
		if err != nil || target.IsEmpty() {
			slog.Warn("skip call recording recipient with invalid JID", "jid", jidStr, "error", err)
			continue
		}
		docMsg, err := b.encodeDocumentReply(ctx, command.DocumentReply{
			Data:     data,
			MIMEType: "audio/mpeg",
			FileName: fileName,
			Title:    title,
			Caption:  caption,
		}, nil)
		if err != nil {
			slog.Warn("encode call recording for owner failed", "jid", jidStr, "error", err)
			continue
		}
		docMsg.GetDocumentMessage().JPEGThumbnail = thumbnail
		if _, err := b.client.SendMessage(ctx, target, docMsg); err != nil {
			slog.Warn("send call recording to owner failed", "jid", jidStr, "error", err)
		}
	}
}

func convertCallRecordingToMP3(ctx context.Context, wavPath, title, description, groupName string, thumbnail []byte) (string, error) {
	out, err := os.CreateTemp("", "sonicos-callrec-*.mp3")
	if err != nil {
		return "", err
	}
	outPath := out.Name()
	if err := out.Close(); err != nil {
		_ = os.Remove(outPath)
		return "", err
	}
	removeOutput := true
	defer func() {
		if removeOutput {
			_ = os.Remove(outPath)
		}
	}()

	bin := strings.TrimSpace(os.Getenv("FFMPEG_PATH"))
	if bin == "" {
		bin = "ffmpeg"
	}
	args := []string{"-hide_banner", "-loglevel", "error", "-y", "-i", wavPath}
	coverPath := ""
	if len(thumbnail) > 0 {
		cover, createErr := os.CreateTemp("", "sonicos-callrec-cover-*.jpg")
		if createErr != nil {
			return "", createErr
		}
		coverPath = cover.Name()
		if _, err := cover.Write(thumbnail); err != nil {
			_ = cover.Close()
			_ = os.Remove(coverPath)
			return "", err
		}
		if err := cover.Close(); err != nil {
			_ = os.Remove(coverPath)
			return "", err
		}
		defer os.Remove(coverPath)
		args = append(args, "-i", coverPath)
	}
	args = append(args, "-map", "0:a:0", "-c:a", "libmp3lame", "-b:a", "128k",
		"-id3v2_version", "3", "-metadata", "title="+title,
		"-metadata", "comment="+description, "-metadata", "description="+description,
		"-metadata", "album="+groupName)
	if coverPath != "" {
		args = append(args, "-map", "1:v:0", "-c:v", "copy", "-disposition:v", "attached_pic")
	}
	args = append(args, "-f", "mp3", outPath)
	if output, err := exec.CommandContext(ctx, bin, args...).CombinedOutput(); err != nil {
		return "", fmt.Errorf("ffmpeg: %w: %s", err, strings.TrimSpace(string(output)))
	}
	info, err := os.Stat(outPath)
	if err != nil {
		return "", err
	}
	if info.Size() == 0 {
		return "", fmt.Errorf("ffmpeg produced an empty MP3")
	}
	removeOutput = false
	return outPath, nil
}

func downloadGroupThumbnail(ctx context.Context, pictureURL string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, pictureURL, nil)
	if err != nil {
		return nil, err
	}
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("download group picture: HTTP %s", resp.Status)
	}
	if resp.Request.URL.Scheme != "https" {
		return nil, fmt.Errorf("group picture URL did not resolve to HTTPS")
	}
	const maxPictureBytes = 2 << 20
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxPictureBytes+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > maxPictureBytes {
		return nil, fmt.Errorf("group picture exceeds %d bytes", maxPictureBytes)
	}
	config, _, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("decode group picture header: %w", err)
	}
	if config.Width <= 0 || config.Height <= 0 || config.Width > 4096 || config.Height > 4096 {
		return nil, fmt.Errorf("group picture dimensions %dx%d are not supported", config.Width, config.Height)
	}
	source, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("decode group picture: %w", err)
	}
	const size = 256
	scale := float64(size) / float64(max(source.Bounds().Dx(), source.Bounds().Dy()))
	width := max(1, int(float64(source.Bounds().Dx())*scale))
	height := max(1, int(float64(source.Bounds().Dy())*scale))
	thumb := image.NewRGBA(image.Rect(0, 0, size, size))
	draw.Draw(thumb, thumb.Bounds(), &image.Uniform{C: color.White}, image.Point{}, draw.Src)
	dst := image.Rect((size-width)/2, (size-height)/2, (size-width)/2+width, (size-height)/2+height)
	xdraw.CatmullRom.Scale(thumb, dst, source, source.Bounds(), draw.Over, nil)
	var encoded bytes.Buffer
	if err := jpeg.Encode(&encoded, thumb, &jpeg.Options{Quality: 75}); err != nil {
		return nil, fmt.Errorf("encode group picture thumbnail: %w", err)
	}
	return encoded.Bytes(), nil
}

func (b *Bot) ownerJIDs() []string {
	if b.client == nil {
		return nil
	}
	var out []string
	for _, raw := range strings.Split(os.Getenv("BOT_OWNER_JIDS")+","+os.Getenv("BOT_OWNER"), ",") {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		if !strings.Contains(raw, "@") {
			raw += "@" + types.DefaultUserServer
		}
		out = append(out, raw)
	}
	return out
}

func (b *Bot) ownJIDString() string {
	if b.client != nil && b.client.Store != nil && b.client.Store.ID != nil {
		return b.client.Store.ID.ToNonAD().String()
	}
	return ""
}

func convertToOggOpus(ctx context.Context, input []byte) ([]byte, error) {
	ffmpeg := strings.TrimSpace(os.Getenv("FFMPEG_PATH"))
	if ffmpeg == "" {
		ffmpeg = "ffmpeg"
	}
	tmpDir, err := os.MkdirTemp("", "sonicos-ptt-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmpDir)

	inPath := filepath.Join(tmpDir, "in.webm")
	outPath := filepath.Join(tmpDir, "out.ogg")
	if err := os.WriteFile(inPath, input, 0o600); err != nil {
		return nil, err
	}
	cCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cCtx, ffmpeg, "-y", "-i", inPath, "-c:a", "libopus", "-b:a", "32k", "-ac", "1", "-ar", "48000", outPath)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("ffmpeg ptt convert: %w: %s", err, stderr.String())
	}
	return os.ReadFile(outPath)
}
