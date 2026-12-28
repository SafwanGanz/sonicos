(() => {
  const EMOJIS = [
    '😀','😂','😍','🥰','😎','😭','🙏','🔥',
    '❤️','👍','👎','👏','🎉','✨','💯','🤝',
    '😮','🤔','😅','🥳','🤩','😡','😢','🫡',
    '🎵','📷','📄','🚀','⚡','💬','✅','❌'
  ];

  const WAVE_HEIGHTS = [35, 65, 45, 85, 55, 95, 40, 70, 60, 90, 50, 75, 40, 80, 65, 50, 85, 45, 70, 55, 90, 60, 45, 75];

  const TICK_SVG = '<svg width="16" height="11" viewBox="0 0 16 11" fill="none"><path d="M11.071.653a.457.457 0 0 0-.304-.102.493.493 0 0 0-.381.178l-6.19 7.636-2.405-2.272a.463.463 0 0 0-.336-.146.47.47 0 0 0-.343.146l-.311.31a.445.445 0 0 0-.14.337c0 .136.047.25.14.343l2.996 2.996a.724.724 0 0 0 .501.203.697.697 0 0 0 .546-.266l6.672-8.417a.497.497 0 0 0 .108-.299.441.441 0 0 0-.19-.374l-.363-.273zm3.621 0a.457.457 0 0 0-.304-.102.493.493 0 0 0-.381.178l-6.19 7.636-1.2-1.134-.635.783 1.563 1.563a.724.724 0 0 0 .501.203.697.697 0 0 0 .546-.266l6.672-8.417a.497.497 0 0 0 .108-.299.441.441 0 0 0-.19-.374l-.39-.273z" fill="currentColor"/></svg>';

  const state = {
    chats: [],
    messages: {},
    activeJID: '',
    search: '',
    msgSearch: '',
    filter: 'all',
    replyTo: null,
    simulateMode: true,
    pendingMedia: null,
    mediaRecorder: null,
    audioChunks: [],
    recording: false,
    recStart: 0,
    recTimer: null,
    recCancelled: false,
    activeAudio: null,
    sseBound: false,
    loaded: false
  };

  const el = (id) => document.getElementById(id);

  function esc(v) {
    return String(v == null ? '' : v)
      .replace(/&/g, '&amp;')
      .replace(/</g, '&lt;')
      .replace(/>/g, '&gt;')
      .replace(/"/g, '&quot;');
  }

  function linkify(text) {
    return esc(text).replace(/(https?:\/\/[^\s<]+)/g, (u) => `<a href="${u}" target="_blank" rel="noopener">${u}</a>`);
  }

  function fmtTime(ms) {
    if (!ms) return '';
    const d = new Date(ms);
    if (Number.isNaN(d.getTime())) return '';
    return d.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' });
  }

  function fmtDateLabel(ms) {
    const d = new Date(ms);
    const now = new Date();
    const dayKey = (x) => x.getFullYear() + '-' + x.getMonth() + '-' + x.getDate();
    if (dayKey(d) === dayKey(now)) return 'Today';
    const yest = new Date(now.getTime() - 86400000);
    if (dayKey(d) === dayKey(yest)) return 'Yesterday';
    return d.toLocaleDateString([], { month: 'short', day: 'numeric', year: 'numeric' });
  }

  function fmtDuration(sec) {
    const s = Math.max(0, Math.floor(sec || 0));
    const m = Math.floor(s / 60);
    const r = s % 60;
    return m + ':' + String(r).padStart(2, '0');
  }

  function fmtSize(bytes) {
    if (!bytes) return '';
    if (bytes < 1024) return bytes + ' B';
    if (bytes < 1048576) return (bytes / 1024).toFixed(1) + ' KB';
    return (bytes / 1048576).toFixed(1) + ' MB';
  }

  function initials(name) {
    const s = (name || '?').trim();
    if (!s) return '?';
    const parts = s.split(/\s+/);
    if (parts.length >= 2) return (parts[0][0] + parts[1][0]).toUpperCase();
    return s.slice(0, 2).toUpperCase();
  }

  function updateDocTitle() {
    const totalUnread = state.chats.reduce((acc, c) => acc + (c.unread_count || 0), 0);
    document.title = totalUnread > 0 ? `(${totalUnread}) Sonicos WhatsApp Web` : 'Sonicos WhatsApp Web';
  }

  async function req(path, opts = {}) {
    const res = await fetch(path, {
      credentials: 'same-origin',
      headers: opts.body instanceof FormData ? undefined : { 'Content-Type': 'application/json' },
      method: opts.method || 'GET',
      body: opts.body instanceof FormData ? opts.body : (opts.body ? JSON.stringify(opts.body) : undefined)
    });
    const data = await res.json().catch(() => ({}));
    if (!res.ok) throw new Error((data && data.error) || ('HTTP ' + res.status));
    return data;
  }

  function renderChats() {
    const listEl = el('wa-chat-list');
    if (!listEl) return;
    updateDocTitle();
    const q = state.search.trim().toLowerCase();
    const items = state.chats.filter((c) => {
      if (state.filter === 'unread' && !(c.unread_count > 0)) return false;
      if (state.filter === 'groups' && !c.is_group) return false;
      if (state.filter === 'contacts' && c.is_group) return false;
      if (!q) return true;
      return (c.name || '').toLowerCase().includes(q) || (c.jid || '').toLowerCase().includes(q);
    });

    if (!items.length) {
      listEl.innerHTML = '<div style="padding:36px 16px;text-align:center;color:var(--wa-muted);font-size:13.5px;">No matching chats</div>';
      return;
    }

    listEl.innerHTML = items.map((c) => {
      const active = c.jid === state.activeJID ? ' active' : '';
      const unread = c.unread_count > 0 ? ' unread' : '';
      const badge = c.unread_count > 0 ? `<span class="wa-unread-badge">${c.unread_count}</span>` : '';
      const avClass = c.is_group ? 'wa-avatar group' : 'wa-avatar';
      const outTick = c.from_me ? `<span class="wa-ticks">${TICK_SVG}</span>` : '';
      const preview = c.last_message ? esc(c.last_message) : (c.is_group ? 'Group chat' : esc(c.jid));
      return `
        <div class="wa-chat-item${active}${unread}" data-jid="${esc(c.jid)}">
          <div class="${avClass}">${esc(initials(c.name || c.jid))}</div>
          <div class="wa-chat-meta">
            <div class="wa-chat-top">
              <div class="wa-chat-name">${esc(c.name || c.jid)}</div>
              <div class="wa-chat-time">${esc(fmtTime(c.last_timestamp))}</div>
            </div>
            <div class="wa-chat-bottom">
              <div class="wa-chat-preview">${outTick}<span>${preview}</span></div>
              ${badge}
            </div>
          </div>
        </div>
      `;
    }).join('');

    listEl.querySelectorAll('.wa-chat-item').forEach((node) => {
      node.onclick = () => openChat(node.dataset.jid);
    });
  }

  function renderVoicePlayer(m) {
    const bars = WAVE_HEIGHTS.map((h) => `<div class="wa-voice-bar" style="height:${h}%"></div>`).join('');
    return `
      <div class="wa-voice-player" data-audio-url="${esc(m.media_url)}" data-duration="${m.duration || 0}">
        <button class="wa-voice-play" type="button" aria-label="Play voice message">
          <svg width="16" height="16" viewBox="0 0 24 24" fill="currentColor"><path d="M8 5v14l11-7z"/></svg>
        </button>
        <div class="wa-voice-track">
          <div class="wa-voice-bars">${bars}</div>
          <div class="wa-voice-meta">
            <span class="wa-voice-time">${fmtDuration(m.duration || 0)}</span>
            <button class="wa-speed-btn" type="button">1x</button>
          </div>
        </div>
      </div>
    `;
  }

  function renderMessageContent(m) {
    let body = '';
    if (m.quoted_id || m.quoted_text) {
      body += `
        <div class="wa-quote">
          <div class="wa-quote-sender">${esc(m.quoted_sender || 'Reply')}</div>
          <div>${esc(m.quoted_text || 'Message')}</div>
        </div>
      `;
    }

    if (m.kind === 'image' && m.media_url) {
      body += `<div class="wa-media-wrap"><img class="wa-media-img" src="${esc(m.media_url)}" alt="Image" loading="lazy" data-zoom="${esc(m.media_url)}"></div>`;
      if (m.caption) body += `<div class="wa-msg-text">${linkify(m.caption)}</div>`;
    } else if (m.kind === 'video' && m.media_url) {
      body += `<div class="wa-media-wrap"><video class="wa-media-video" src="${esc(m.media_url)}" controls playsinline preload="metadata"></video></div>`;
      if (m.caption) body += `<div class="wa-msg-text">${linkify(m.caption)}</div>`;
    } else if ((m.kind === 'ptt' || m.kind === 'audio') && m.media_url) {
      body += renderVoicePlayer(m);
    } else if (m.kind === 'sticker' && m.media_url) {
      body += `<img src="${esc(m.media_url)}" alt="Sticker" loading="lazy">`;
    } else if (m.kind === 'document' && m.media_url) {
      const name = m.file_name || 'Document';
      const ext = (name.split('.').pop() || 'FILE').slice(0, 5);
      const meta = [fmtSize(m.file_size), m.page_count ? (m.page_count + ' pages') : ''].filter(Boolean).join(' · ') || 'Tap to open';
      body += `
        <a class="wa-doc-card" href="${esc(m.media_url)}" target="_blank" rel="noopener">
          <div class="wa-doc-icon">${esc(ext)}</div>
          <div class="wa-doc-info">
            <div class="wa-doc-name">${esc(name)}</div>
            <div class="wa-doc-meta">${esc(meta)}</div>
          </div>
        </a>
      `;
      if (m.caption) body += `<div class="wa-msg-text">${linkify(m.caption)}</div>`;
    } else {
      body += `<div class="wa-msg-text">${linkify(m.text || m.caption || '')}</div>`;
    }
    return body;
  }

  function bindVoicePlayers(root) {
    root.querySelectorAll('.wa-voice-player').forEach((playerEl) => {
      const playBtn = playerEl.querySelector('.wa-voice-play');
      const speedBtn = playerEl.querySelector('.wa-speed-btn');
      const timeEl = playerEl.querySelector('.wa-voice-time');
      const bars = Array.from(playerEl.querySelectorAll('.wa-voice-bar'));
      const url = playerEl.dataset.audioUrl;
      let audio = null;
      const speeds = [1, 1.5, 2];
      let speedIdx = 0;

      const setPlayIcon = (playing) => {
        playBtn.innerHTML = playing
          ? '<svg width="16" height="16" viewBox="0 0 24 24" fill="currentColor"><path d="M6 19h4V5H6zm8-14v14h4V5z"/></svg>'
          : '<svg width="16" height="16" viewBox="0 0 24 24" fill="currentColor"><path d="M8 5v14l11-7z"/></svg>';
      };

      playBtn.onclick = () => {
        if (!audio) {
          audio = new Audio(url);
          audio.playbackRate = speeds[speedIdx];
          audio.ontimeupdate = () => {
            if (!audio.duration) return;
            const ratio = audio.currentTime / audio.duration;
            const lit = Math.round(ratio * bars.length);
            bars.forEach((b, i) => b.classList.toggle('played', i < lit));
            timeEl.textContent = fmtDuration(audio.currentTime);
          };
          audio.onended = () => {
            setPlayIcon(false);
            bars.forEach((b) => b.classList.remove('played'));
            timeEl.textContent = fmtDuration(audio.duration || Number(playerEl.dataset.duration || 0));
          };
          audio.onpause = () => setPlayIcon(false);
          audio.onplay = () => {
            if (state.activeAudio && state.activeAudio !== audio) state.activeAudio.pause();
            state.activeAudio = audio;
            setPlayIcon(true);
          };
        }
        if (audio.paused) audio.play().catch(() => {});
        else audio.pause();
      };

      speedBtn.onclick = () => {
        speedIdx = (speedIdx + 1) % speeds.length;
        speedBtn.textContent = speeds[speedIdx] + 'x';
        if (audio) audio.playbackRate = speeds[speedIdx];
      };
    });
  }

  function renderMessages() {
    const box = el('wa-messages');
    if (!box) return;
    const allMsgs = state.messages[state.activeJID] || [];
    const q = state.msgSearch.trim().toLowerCase();
    const msgs = q
      ? allMsgs.filter((m) => (m.text || m.caption || m.file_name || '').toLowerCase().includes(q))
      : allMsgs;

    const activeChat = state.chats.find((c) => c.jid === state.activeJID);
    const isGroup = activeChat && activeChat.is_group;

    if (!msgs.length) {
      box.innerHTML = `<div class="wa-date-pill">${q ? 'No matching messages' : 'No messages in this session yet'}</div>`;
      return;
    }

    let lastDate = '';
    let lastSender = '';
    const html = [];

    for (const m of msgs) {
      const dateLabel = fmtDateLabel(m.timestamp);
      if (dateLabel !== lastDate) {
        html.push(`<div class="wa-date-pill">${esc(dateLabel)}</div>`);
        lastDate = dateLabel;
        lastSender = '';
      }
      const senderKey = (m.from_me ? 'ME:' : 'IN:') + (m.sender_jid || '');
      const isNewGroup = senderKey !== lastSender;
      lastSender = senderKey;

      const dir = m.from_me ? 'out' : 'in';
      const grpCls = isNewGroup ? ' new-group' : '';
      const stk = m.kind === 'sticker' ? ' sticker' : '';
      const senderLine = (isNewGroup && !m.from_me && isGroup && m.sender_name) ? `<div class="wa-sender">${esc(m.sender_name)}</div>` : '';
      const tickCls = m.status === 'read' ? 'wa-ticks read' : 'wa-ticks';
      const ticks = m.from_me ? `<span class="${tickCls}">${TICK_SVG}</span>` : '';
      const localTag = m.simulated ? '<span class="wa-local-tag">LOCAL</span>' : '';

      const keyObj = m.key || { remoteJid: m.chat_jid, fromMe: !!m.from_me, id: m.id };
      const keyInfo = JSON.stringify(keyObj);

      html.push(`
        <div class="wa-msg-row ${dir}${grpCls}" data-id="${esc(m.id)}">
          <div class="wa-bubble${stk}">
            <button class="wa-key-trigger" type="button" title="Show JID & Key" data-key-id="${esc(m.id)}">🔑</button>
            <button class="wa-reply-trigger" type="button" title="Reply" data-reply-id="${esc(m.id)}">↩</button>
            ${senderLine}
            ${renderMessageContent(m)}
            <div class="wa-msg-key" id="key-${esc(m.id)}" ${m.simulated ? '' : 'hidden'}>${esc(keyInfo)}</div>
            <div class="wa-msg-foot">
              ${localTag}
              <span>${esc(fmtTime(m.timestamp))}</span>
              ${ticks}
            </div>
          </div>
        </div>
      `);
    }

    box.innerHTML = html.join('');
    bindVoicePlayers(box);

    box.querySelectorAll('[data-zoom]').forEach((img) => {
      img.onclick = () => {
        el('wa-lightbox-img').src = img.dataset.zoom;
        el('wa-lightbox').hidden = false;
      };
    });

    box.querySelectorAll('[data-key-id]').forEach((btn) => {
      btn.onclick = () => {
        const keyEl = el('key-' + btn.dataset.keyId);
        if (keyEl) keyEl.hidden = !keyEl.hidden;
      };
    });

    box.querySelectorAll('[data-reply-id]').forEach((btn) => {
      btn.onclick = () => {
        const msg = allMsgs.find((x) => x.id === btn.dataset.replyId);
        if (!msg) return;
        state.replyTo = msg;
        el('wa-reply-sender').textContent = msg.sender_name || (msg.from_me ? 'You' : msg.sender_jid);
        el('wa-reply-text').textContent = msg.text || msg.caption || msg.file_name || ('[' + msg.kind + ']');
        el('wa-reply-bar').hidden = false;
        el('wa-input').focus();
      };
    });

    box.scrollTop = box.scrollHeight;
    el('wa-scroll-fab').hidden = true;
    renderInfoDrawer();
  }

  function renderInfoDrawer() {
    const drawer = el('wa-info-drawer');
    const body = el('wa-info-body');
    if (!drawer || drawer.hidden || !body || !state.activeJID) return;
    const chat = state.chats.find((c) => c.jid === state.activeJID) || { jid: state.activeJID, name: state.activeJID };
    const msgs = state.messages[state.activeJID] || [];
    const media = msgs.filter((m) => m.kind === 'image' && m.media_url).slice(-9).reverse();
    const grid = media.length
      ? `<div class="wa-info-media-grid">${media.map((m) => `<img src="${esc(m.media_url)}" data-zoom="${esc(m.media_url)}" alt="Shared">`).join('')}</div>`
      : '<div style="color:var(--wa-muted);font-size:12.5px;">No shared photos yet</div>';

    body.innerHTML = `
      <div class="wa-avatar wa-info-avatar${chat.is_group ? ' group' : ''}">${esc(initials(chat.name || chat.jid))}</div>
      <div style="text-align:center">
        <div style="font-size:18px;font-weight:600">${esc(chat.name || chat.jid)}</div>
        <div style="font-size:12.5px;color:var(--wa-muted);margin-top:4px;word-break:break-all">${esc(chat.jid)}</div>
      </div>
      <div class="wa-info-card">
        <div style="display:flex;justify-content:space-between"><span style="color:var(--wa-muted)">Type</span><span>${chat.is_group ? 'Group' : 'Direct Chat'}</span></div>
        <div style="display:flex;justify-content:space-between"><span style="color:var(--wa-muted)">Session messages</span><span>${msgs.length}</span></div>
      </div>
      <div class="wa-info-card">
        <div style="color:var(--wa-muted);font-size:12px;font-weight:600;text-transform:uppercase;letter-spacing:.05em">Shared Photos</div>
        ${grid}
      </div>
    `;
    body.querySelectorAll('[data-zoom]').forEach((img) => {
      img.onclick = () => {
        el('wa-lightbox-img').src = img.dataset.zoom;
        el('wa-lightbox').hidden = false;
      };
    });
  }

  async function openChat(jid) {
    state.activeJID = jid;
    state.msgSearch = '';
    el('wa-msg-search').value = '';
    el('wa-room-search').hidden = true;
    const shell = el('wa-shell');
    if (shell) shell.classList.add('chat-open');
    el('wa-empty').hidden = true;
    el('wa-room-wrap').hidden = false;

    const chat = state.chats.find((c) => c.jid === jid) || { jid, name: jid };
    el('wa-room-avatar').textContent = initials(chat.name || chat.jid);
    el('wa-room-avatar').className = chat.is_group ? 'wa-avatar group' : 'wa-avatar';
    el('wa-room-title').textContent = chat.name || chat.jid;
    el('wa-room-sub').textContent = chat.is_group ? 'Group · tap for info' : 'Contact · tap for info';
    chat.unread_count = 0;

    renderChats();
    try {
      const data = await req('/api/wa/chats/' + encodeURIComponent(jid) + '/messages');
      state.messages[jid] = data.messages || [];
      renderMessages();
    } catch (_) {
      renderMessages();
    }
  }

  function clearReply() {
    state.replyTo = null;
    el('wa-reply-bar').hidden = true;
  }

  async function sendText() {
    const input = el('wa-input');
    const text = (input.value || '').trim();
    if (!text || !state.activeJID) return;

    const payload = { chat_jid: state.activeJID, text };
    const isQuotedReply = Boolean(state.replyTo);
    if (state.replyTo) {
      payload.quoted_id = state.replyTo.id;
      payload.quoted_sender = state.replyTo.sender_jid;
      payload.quoted_text = state.replyTo.text || state.replyTo.caption || state.replyTo.file_name || '';
    }

    input.value = '';
    input.style.height = 'auto';
    clearReply();
    updateSendButton();

    try {
      const endpoint = (state.simulateMode && !isQuotedReply) ? '/api/wa/simulate/incoming' : '/api/wa/send/text';
      const data = await req(endpoint, { method: 'POST', body: payload });
      if (data && data.message) appendIncomingMessage(data.message);
    } catch (e) {
      alert('Failed to send: ' + e.message);
    }
  }

  function openMediaPreview(kind, file) {
    if (!state.activeJID || !file) return;
    const objURL = URL.createObjectURL(file);
    state.pendingMedia = { kind, file, objURL };

    const stage = el('wa-preview-stage');
    el('wa-preview-title').textContent = file.name || ('Send ' + kind);
    el('wa-preview-sub').textContent = fmtSize(file.size);
    el('wa-preview-caption').value = '';

    if (kind === 'image' || kind === 'sticker') {
      stage.innerHTML = `<img src="${objURL}" alt="Preview">`;
    } else if (kind === 'video') {
      stage.innerHTML = `<video src="${objURL}" controls playsinline></video>`;
    } else {
      stage.innerHTML = `
        <div class="wa-doc-card" style="min-width:260px">
          <div class="wa-doc-icon">${esc((file.name.split('.').pop() || 'FILE').slice(0, 5))}</div>
          <div class="wa-doc-info">
            <div class="wa-doc-name">${esc(file.name)}</div>
            <div class="wa-doc-meta">${esc(fmtSize(file.size))}</div>
          </div>
        </div>
      `;
    }
    el('wa-media-preview').hidden = false;
    el('wa-preview-caption').focus();
  }

  function closeMediaPreview() {
    if (state.pendingMedia && state.pendingMedia.objURL) {
      URL.revokeObjectURL(state.pendingMedia.objURL);
    }
    state.pendingMedia = null;
    el('wa-media-preview').hidden = true;
    el('wa-preview-stage').innerHTML = '';
  }

  async function uploadMedia(kind, file, caption) {
    if (!state.activeJID || !file) return;
    const fd = new FormData();
    fd.append('chat_jid', state.activeJID);
    fd.append('kind', kind);
    if (caption) fd.append('caption', caption);
    fd.append('file', file, file.name || ('upload.' + (kind === 'ptt' ? 'webm' : 'bin')));

    try {
      const data = await req('/api/wa/send/media', { method: 'POST', body: fd });
      if (data && data.message) appendIncomingMessage(data.message);
    } catch (e) {
      alert('Media upload failed: ' + e.message);
    }
  }

  function appendIncomingMessage(msg) {
    if (!msg || !msg.chat_jid) return;
    const list = state.messages[msg.chat_jid] || [];
    if (!list.some((m) => m.id === msg.id)) {
      list.push(msg);
      state.messages[msg.chat_jid] = list;
    }
    if (msg.chat_jid === state.activeJID) {
      renderMessages();
      if (!msg.from_me) {
        req('/api/wa/chats/' + encodeURIComponent(msg.chat_jid) + '/read', { method: 'POST' }).catch(() => {});
      }
    }
  }

  function upsertChat(chat) {
    if (!chat || !chat.jid) return;
    const idx = state.chats.findIndex((c) => c.jid === chat.jid);
    if (idx >= 0) {
      if (chat.jid === state.activeJID) chat.unread_count = 0;
      state.chats[idx] = chat;
    } else {
      state.chats.unshift(chat);
    }
    state.chats.sort((a, b) => (b.last_timestamp || 0) - (a.last_timestamp || 0));
    renderChats();
  }

  function updateSendButton() {
    const input = el('wa-input');
    const btn = el('wa-send-btn');
    if (!input || !btn) return;
    const hasText = (input.value || '').trim().length > 0;
    const mode = state.recording ? 'send-rec' : (hasText ? 'send' : 'mic');
    btn.dataset.mode = mode;
    el('wa-input-wrap').hidden = state.recording;
    el('wa-rec-bar').hidden = !state.recording;
    btn.innerHTML = mode === 'mic'
      ? '<svg width="20" height="20" viewBox="0 0 24 24" fill="currentColor"><path d="M12 14c1.66 0 3-1.34 3-3V5c0-1.66-1.34-3-3-3S9 3.34 9 5v6c0 1.66 1.34 3 3 3zm5.91-3c-.49 0-.9.36-.98.85C16.52 14.2 14.47 16 12 16s-4.52-1.8-4.93-4.15a.998.998 0 0 0-.98-.85c-.61 0-1.09.54-1 1.14.49 3 2.89 5.35 5.91 5.78V20c0 .55.45 1 1 1s1-.45 1-1v-2.08c3.02-.43 5.42-2.78 5.91-5.78.1-.6-.39-1.14-1-1.14z"/></svg>'
      : '<svg width="20" height="20" viewBox="0 0 24 24" fill="currentColor"><path d="M2.01 21L23 12 2.01 3 2 10l15 2-15 2z"/></svg>';
  }

  function stopRecording(cancel) {
    state.recCancelled = cancel;
    if (state.recTimer) {
      clearInterval(state.recTimer);
      state.recTimer = null;
    }
    if (state.mediaRecorder && state.recording) {
      state.mediaRecorder.stop();
    }
    state.recording = false;
    updateSendButton();
  }

  async function startRecording() {
    if (!navigator.mediaDevices || !navigator.mediaDevices.getUserMedia) {
      alert('Microphone recording is not supported in this browser.');
      return;
    }
    try {
      const stream = await navigator.mediaDevices.getUserMedia({ audio: true });
      state.audioChunks = [];
      state.recCancelled = false;
      const mr = new MediaRecorder(stream);
      mr.ondataavailable = (ev) => {
        if (ev.data && ev.data.size > 0) state.audioChunks.push(ev.data);
      };
      mr.onstop = () => {
        stream.getTracks().forEach((t) => t.stop());
        if (state.recCancelled) return;
        const blob = new Blob(state.audioChunks, { type: mr.mimeType || 'audio/webm' });
        if (blob.size > 0) {
          const file = new File([blob], 'voice-note.webm', { type: blob.type });
          uploadMedia('ptt', file, '');
        }
      };
      state.mediaRecorder = mr;
      state.recording = true;
      state.recStart = Date.now();
      el('wa-rec-timer').textContent = '0:00';
      state.recTimer = setInterval(() => {
        el('wa-rec-timer').textContent = fmtDuration((Date.now() - state.recStart) / 1000);
      }, 400);
      mr.start();
      updateSendButton();
    } catch (e) {
      alert('Microphone access denied: ' + e.message);
    }
  }

  function detectKind(file) {
    const t = (file.type || '').toLowerCase();
    if (t === 'image/webp') return 'sticker';
    if (t.startsWith('image/')) return 'image';
    if (t.startsWith('video/')) return 'video';
    if (t.startsWith('audio/')) return 'audio';
    return 'document';
  }

  function bindUI() {
    if (state.loaded) return;
    state.loaded = true;

    el('wa-search').oninput = (e) => {
      state.search = e.target.value;
      renderChats();
    };

    const newChatBar = el('wa-new-chat-bar');
    const newChatInput = el('wa-new-chat-input');
    el('wa-new-chat-btn').onclick = () => {
      newChatBar.hidden = !newChatBar.hidden;
      if (!newChatBar.hidden) newChatInput.focus();
    };
    const openByNumber = async () => {
      const target = (newChatInput.value || '').trim();
      if (!target) return;
      try {
        const data = await req('/api/wa/chats/open', { method: 'POST', body: { target } });
        if (data && data.chat) {
          upsertChat(data.chat);
          newChatInput.value = '';
          newChatBar.hidden = true;
          openChat(data.chat.jid);
        }
      } catch (e) {
        alert(e.message);
      }
    };
    el('wa-new-chat-go').onclick = openByNumber;
    newChatInput.onkeydown = (e) => {
      if (e.key === 'Enter') openByNumber();
    };

    const setSimMode = (on) => {
      state.simulateMode = on;
      el('wa-sim-banner').hidden = !on;
      el('wa-sim-btn').classList.toggle('active', on);
      el('wa-input').placeholder = on ? 'Type incoming message from this user (web only, never sent)...' : 'Type a message (sends to WhatsApp)';
    };
    setSimMode(state.simulateMode);
    el('wa-sim-btn').onclick = () => setSimMode(!state.simulateMode);
    el('wa-sim-exit').onclick = () => setSimMode(false);

    el('wa-filters').querySelectorAll('.wa-filter-chip').forEach((chip) => {
      chip.onclick = () => {
        el('wa-filters').querySelectorAll('.wa-filter-chip').forEach((c) => c.classList.remove('active'));
        chip.classList.add('active');
        state.filter = chip.dataset.filter;
        renderChats();
      };
    });

    el('wa-back-btn').onclick = () => el('wa-shell').classList.remove('chat-open');

    el('wa-room-search-btn').onclick = () => {
      const bar = el('wa-room-search');
      bar.hidden = !bar.hidden;
      if (!bar.hidden) el('wa-msg-search').focus();
      else {
        state.msgSearch = '';
        el('wa-msg-search').value = '';
        renderMessages();
      }
    };
    el('wa-room-search-close').onclick = () => {
      el('wa-room-search').hidden = true;
      state.msgSearch = '';
      el('wa-msg-search').value = '';
      renderMessages();
    };
    el('wa-msg-search').oninput = (e) => {
      state.msgSearch = e.target.value;
      renderMessages();
    };

    const toggleInfo = () => {
      const d = el('wa-info-drawer');
      d.hidden = !d.hidden;
      el('wa-info-btn').classList.toggle('active', !d.hidden);
      renderInfoDrawer();
    };
    el('wa-info-btn').onclick = toggleInfo;
    el('wa-room-profile-hit').onclick = toggleInfo;
    el('wa-info-close').onclick = toggleInfo;

    const msgBox = el('wa-messages');
    const scrollFab = el('wa-scroll-fab');
    msgBox.onscroll = () => {
      const dist = msgBox.scrollHeight - msgBox.scrollTop - msgBox.clientHeight;
      scrollFab.hidden = dist < 160;
    };
    scrollFab.onclick = () => {
      msgBox.scrollTo({ top: msgBox.scrollHeight, behavior: 'smooth' });
    };

    const input = el('wa-input');
    input.oninput = () => {
      input.style.height = 'auto';
      input.style.height = Math.min(input.scrollHeight, 120) + 'px';
      updateSendButton();
    };
    input.onkeydown = (e) => {
      if (e.key === 'Enter' && !e.shiftKey) {
        e.preventDefault();
        sendText();
      }
    };
    input.onpaste = (e) => {
      const items = e.clipboardData && e.clipboardData.items;
      if (!items) return;
      for (const item of items) {
        if (item.kind === 'file') {
          const f = item.getAsFile();
          if (f) {
            e.preventDefault();
            openMediaPreview(detectKind(f), f);
            break;
          }
        }
      }
    };

    const sendBtn = el('wa-send-btn');
    sendBtn.onclick = () => {
      if (sendBtn.dataset.mode === 'send') sendText();
      else if (sendBtn.dataset.mode === 'send-rec') stopRecording(false);
      else startRecording();
    };
    el('wa-rec-cancel').onclick = () => stopRecording(true);

    el('wa-reply-cancel').onclick = clearReply;

    const attachBtn = el('wa-attach-btn');
    const attachMenu = el('wa-attach-menu');
    attachBtn.onclick = (e) => {
      e.stopPropagation();
      el('wa-emoji-pop').hidden = true;
      attachMenu.hidden = !attachMenu.hidden;
    };

    const emojiBtn = el('wa-emoji-btn');
    const emojiPop = el('wa-emoji-pop');
    emojiPop.innerHTML = EMOJIS.map((em) => `<button type="button">${em}</button>`).join('');
    emojiPop.querySelectorAll('button').forEach((b) => {
      b.onclick = () => {
        input.value += b.textContent;
        emojiPop.hidden = true;
        updateSendButton();
        input.focus();
      };
    });
    emojiBtn.onclick = (e) => {
      e.stopPropagation();
      attachMenu.hidden = true;
      emojiPop.hidden = !emojiPop.hidden;
    };

    document.addEventListener('click', () => {
      attachMenu.hidden = true;
      emojiPop.hidden = true;
    });

    const fileInput = el('wa-file-input');
    attachMenu.querySelectorAll('[data-kind]').forEach((btn) => {
      btn.onclick = () => {
        attachMenu.hidden = true;
        const kind = btn.dataset.kind;
        fileInput.dataset.kind = kind;
        fileInput.accept = kind === 'image' ? 'image/*'
          : kind === 'video' ? 'video/*'
          : kind === 'audio' ? 'audio/*'
          : kind === 'sticker' ? 'image/webp,image/png'
          : '*/*';
        fileInput.value = '';
        fileInput.click();
      };
    });

    fileInput.onchange = () => {
      const f = fileInput.files && fileInput.files[0];
      if (!f) return;
      openMediaPreview(fileInput.dataset.kind || detectKind(f), f);
    };

    el('wa-preview-close').onclick = closeMediaPreview;
    el('wa-preview-send').onclick = () => {
      if (!state.pendingMedia) return;
      const { kind, file } = state.pendingMedia;
      const cap = (el('wa-preview-caption').value || '').trim();
      closeMediaPreview();
      uploadMedia(kind, file, cap);
    };
    el('wa-preview-caption').onkeydown = (e) => {
      if (e.key === 'Enter') el('wa-preview-send').click();
    };

    const mainEl = el('wa-main');
    mainEl.ondragover = (e) => {
      if (!state.activeJID) return;
      e.preventDefault();
      mainEl.classList.add('drag-over');
    };
    mainEl.ondragleave = () => mainEl.classList.remove('drag-over');
    mainEl.ondrop = (e) => {
      mainEl.classList.remove('drag-over');
      if (!state.activeJID) return;
      e.preventDefault();
      const f = e.dataTransfer && e.dataTransfer.files && e.dataTransfer.files[0];
      if (f) openMediaPreview(detectKind(f), f);
    };

    el('wa-lightbox-close').onclick = () => { el('wa-lightbox').hidden = true; };
    el('wa-lightbox').onclick = (e) => {
      if (e.target === el('wa-lightbox')) el('wa-lightbox').hidden = true;
    };

    el('wa-theme-btn').onclick = () => {
      const cur = document.documentElement.dataset.theme === 'light' ? 'light' : 'dark';
      const next = cur === 'light' ? 'dark' : 'light';
      document.documentElement.dataset.theme = next;
      try { localStorage.setItem('sonicos.theme', next); } catch {}
    };

    el('wa-console-btn').onclick = () => {
      if (window.sonicosShowConsole) window.sonicosShowConsole();
    };
  }

  function bindSSE() {
    if (state.sseBound) return;
    state.sseBound = true;
    const es = new EventSource('/events');
    es.addEventListener('wa_message', (ev) => {
      try { appendIncomingMessage(JSON.parse(ev.data)); } catch {}
    });
    es.addEventListener('wa_chat', (ev) => {
      try { upsertChat(JSON.parse(ev.data)); } catch {}
    });
  }

  async function loadChats() {
    bindUI();
    bindSSE();
    try {
      const data = await req('/api/wa/chats');
      state.chats = data.chats || [];
      renderChats();
    } catch (_) {}
  }

  window.sonicosWA = {
    open: () => {
      const wa = el('wa-shell');
      const app = el('app');
      if (app) app.hidden = true;
      if (wa) wa.hidden = false;
      loadChats();
    },
    close: () => {
      const wa = el('wa-shell');
      const app = el('app');
      if (wa) wa.hidden = true;
      if (app) app.hidden = false;
    }
  };

  if ('serviceWorker' in navigator) {
    navigator.serviceWorker.register('/sw.js').catch(() => {});
  }
})();
