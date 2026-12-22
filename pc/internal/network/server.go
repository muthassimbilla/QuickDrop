package network

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"path/filepath"
	"os"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
	"github.com/skip2/go-qrcode"

	"quickdrop-pc/internal/brand"
	"quickdrop-pc/internal/config"
	"quickdrop-pc/internal/platform"
	"quickdrop-pc/internal/storage"
)

type ClipboardEntry struct {
	Text       string `json:"text"`
	FromDevice string `json:"from_device"`
	ReceivedAt string `json:"received_at"`
}

type ProgressEvent struct {
	Type          string  `json:"type"`
	TransferID    string  `json:"transfer_id"`
	FileName      string  `json:"file_name"`
	ReceivedBytes int64   `json:"received_bytes"`
	TotalSize     int64   `json:"total_size"`
	Percent       float64 `json:"percent"`
	Status        string  `json:"status"`
}

type PendingApproval struct {
	TransferID string    `json:"transfer_id"`
	DeviceID   string    `json:"device_id"`
	DeviceName string    `json:"device_name"`
	FileName   string    `json:"file_name"`
	TotalSize  int64     `json:"total_size"`
	CreatedAt  time.Time `json:"-"`
	decisionCh chan bool
}

type Server struct {
	cfg       *config.Store
	resumer   *storage.ResumeManager
	discovery *DiscoveryService
	httpSrv   *http.Server

	activeUploads int64

	wsMu      sync.Mutex
	wsClients map[*websocket.Conn]bool

	clipMu      sync.RWMutex
	clipHistory []ClipboardEntry

	approvalMu sync.Mutex
	approvals  map[string]*PendingApproval
}

var upgrader = websocket.Upgrader{
	CheckOrigin: func(r *http.Request) bool { return true },
}

func NewServer(cfg *config.Store, resumer *storage.ResumeManager, disc *DiscoveryService) *Server {
	return &Server{
		cfg:       cfg,
		resumer:   resumer,
		discovery: disc,
		wsClients: make(map[*websocket.Conn]bool),
		approvals: make(map[string]*PendingApproval),
	}
}

func (s *Server) Start() error {
	mux := http.NewServeMux()

	// Device Pairing & Health
	mux.HandleFunc("/api/ping", s.handlePing)
	mux.HandleFunc("/api/pair", s.handlePair)

	// Text Auto-Clipboard
	mux.HandleFunc("/api/text", s.handleReceiveText)
	mux.HandleFunc("/api/clipboard-image", s.handleReceiveClipboardImage)

	// Crash-Proof Resumable Upload API
	mux.HandleFunc("/api/upload/init", s.handleUploadInit)
	mux.HandleFunc("/api/upload/status", s.handleUploadStatus)
	mux.HandleFunc("/api/upload/chunk", s.handleUploadChunk)
	mux.HandleFunc("/api/upload/finish", s.handleUploadFinish)
	mux.HandleFunc("/api/upload/discard", s.handleUploadDiscard)

	// Live Progress & Presence WebSocket
	mux.HandleFunc("/ws", s.handleWS)

	// Local-only Compact Popups (QR Code, Send File/Folder, Settings & Approvals — 100% English UI)
	mux.HandleFunc("/favicon.ico", s.handleFavicon)
	mux.HandleFunc("/local/logo.png", s.handleLogoPNG)
	mux.HandleFunc("/local/qr", s.handleLocalQRPage)
	mux.HandleFunc("/local/qr.png", s.handleLocalQRPNG)
	mux.HandleFunc("/local/send", s.handleLocalSendPage)
	mux.HandleFunc("/local/settings", s.handleLocalSettingsPage)
	mux.HandleFunc("/local/api/state", s.handleLocalState)
	mux.HandleFunc("/local/api/settings", s.handleLocalSaveSettings)
	mux.HandleFunc("/local/api/device/trust", s.handleLocalToggleTrust)
	mux.HandleFunc("/local/api/device/remove", s.handleLocalRemoveDevice)
	mux.HandleFunc("/local/api/send-path", s.handleLocalSendPath)
	mux.HandleFunc("/local/api/send-text", s.handleLocalSendText)
	mux.HandleFunc("/local/api/send-uploaded", s.handleLocalSendUploaded)
	mux.HandleFunc("/local/api/clipboard-preview", s.handleLocalClipboardPreview)
	mux.HandleFunc("/local/api/send-clipboard", s.handleLocalSendClipboard)
	mux.HandleFunc("/local/api/theme", s.handleLocalTheme)
	mux.HandleFunc("/local/api/quick-send", s.handleLocalQuickSendTrigger)
	mux.HandleFunc("/local/api/approval", s.handleLocalApprovalDecision)
	mux.HandleFunc("/local/api/fix-firewall", s.handleLocalFixFirewall)

	port := s.cfg.Get().Port
	s.httpSrv = &http.Server{
		Addr:              fmt.Sprintf(":%d", port),
		Handler:           mux,
		ReadHeaderTimeout: 15 * time.Second,
	}

	go func() {
		_ = s.httpSrv.ListenAndServe()
	}()
	return nil
}

func (s *Server) Stop() {
	if s.httpSrv != nil {
		_ = s.httpSrv.Close()
	}
}

func (s *Server) beginActiveTransfer() {
	if atomic.AddInt64(&s.activeUploads, 1) == 1 && s.cfg.Get().KeepAwake {
		platform.SetKeepAwake(true)
	}
}

func (s *Server) endActiveTransfer() {
	if atomic.AddInt64(&s.activeUploads, -1) <= 0 {
		atomic.StoreInt64(&s.activeUploads, 0)
		platform.SetKeepAwake(false)
	}
}

func (s *Server) broadcast(ev any) {
	raw, err := json.Marshal(ev)
	if err != nil {
		return
	}
	s.wsMu.Lock()
	defer s.wsMu.Unlock()
	for conn := range s.wsClients {
		if err := conn.WriteMessage(websocket.TextMessage, raw); err != nil {
			_ = conn.Close()
			delete(s.wsClients, conn)
		}
	}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *Server) handlePing(w http.ResponseWriter, r *http.Request) {
	c := s.cfg.Get()
	_, paired, _ := s.authorize(r)
	writeJSON(w, http.StatusOK, map[string]any{
		"status":      "online",
		"paired":      paired,
		"device_id":   c.DeviceID,
		"device_name": c.DeviceName,
		"device_type": "pc",
		"ips":         GetLocalIPs(),
	})
}

func (s *Server) handlePair(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "Method not allowed."})
		return
	}
	var req struct {
		PairToken  string `json:"pair_token"`
		DeviceID   string `json:"device_id"`
		DeviceName string `json:"device_name"`
		DeviceType string `json:"device_type"`
		Port       int    `json:"port"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid pairing payload."})
		return
	}
	c := s.cfg.Get()
	if req.PairToken != c.PairToken {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Invalid or expired QR pairing code."})
		return
	}
	if req.DeviceID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Device ID is required."})
		return
	}
	if req.DeviceName == "" {
		req.DeviceName = "Mobile Device"
	}
	if req.DeviceType == "" {
		req.DeviceType = "phone"
	}
	if req.Port == 0 {
		req.Port = 53317
	}

	dev := config.TrustedDevice{
		ID:         req.DeviceID,
		Name:       req.DeviceName,
		DeviceType: req.DeviceType,
		Token:      c.PairToken,
		Trusted:    true,
		LastIP:     stripHostPort(r.RemoteAddr),
		LastPort:   req.Port,
	}
	if err := s.cfg.UpsertDevice(dev); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to save paired device."})
		return
	}

	s.broadcast(map[string]any{"type": "paired", "device_name": dev.Name, "device_id": dev.ID})
	platform.ShowNotification("QuickDrop Paired", fmt.Sprintf("%s is now paired and ready.", dev.Name))

	writeJSON(w, http.StatusOK, map[string]any{
		"status":      "paired",
		"device_id":   c.DeviceID,
		"device_name": c.DeviceName,
		"auth_token":  dev.Token,
	})
}

func (s *Server) authorize(r *http.Request) (string, bool, bool) {
	devID := r.Header.Get("X-Device-ID")
	tok := r.Header.Get("X-Auth-Token")
	ok, autoAccept := s.cfg.IsAuthorized(devID, tok)
	return devID, ok, autoAccept
}

func (s *Server) requestManualApproval(transferID, devID, devName, fileName string, totalSize int64) bool {
	pa := &PendingApproval{
		TransferID: transferID,
		DeviceID:   devID,
		DeviceName: devName,
		FileName:   fileName,
		TotalSize:  totalSize,
		CreatedAt:  time.Now(),
		decisionCh: make(chan bool, 1),
	}
	s.approvalMu.Lock()
	s.approvals[transferID] = pa
	s.approvalMu.Unlock()

	platform.ShowNotification("Incoming Transfer Request",
		fmt.Sprintf("%s wants to send %s (%s). Open Settings to Accept or Decline.", devName, fileName, formatBytes(totalSize)))
	_ = platform.OpenCompactPopup(fmt.Sprintf("http://127.0.0.1:%d/local/settings", s.cfg.Get().Port), 560, 680)

	defer func() {
		s.approvalMu.Lock()
		delete(s.approvals, transferID)
		s.approvalMu.Unlock()
	}()

	select {
	case accepted := <-pa.decisionCh:
		return accepted
	case <-time.After(60 * time.Second):
		return false
	}
}

func (s *Server) handleReceiveText(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "Method not allowed."})
		return
	}
	devID, ok, _ := s.authorize(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Device not paired. Please scan the QR code first."})
		return
	}
	var req struct {
		Text string `json:"text"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Text == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Text payload cannot be empty."})
		return
	}

	c := s.cfg.Get()
	copied := false
	if c.AutoCopyText {
		if err := platform.WriteClipboard(req.Text); err == nil {
			copied = true
		}
	}

	fromName := devID
	if dev, exists := c.TrustedDevices[devID]; exists {
		fromName = dev.Name
	}

	preview := req.Text
	if len(preview) > 80 {
		preview = preview[:80] + "..."
	}
	if copied {
		platform.ShowNotification("Copied to Clipboard", fmt.Sprintf("From %s: %s", fromName, preview))
	} else {
		platform.ShowNotification("Text Received", fmt.Sprintf("From %s: %s", fromName, preview))
	}

	entry := ClipboardEntry{
		Text:       req.Text,
		FromDevice: fromName,
		ReceivedAt: time.Now().Format("15:04:05"),
	}
	s.clipMu.Lock()
	s.clipHistory = append([]ClipboardEntry{entry}, s.clipHistory...)
	if len(s.clipHistory) > 30 {
		s.clipHistory = s.clipHistory[:30]
	}
	s.clipMu.Unlock()

	s.broadcast(map[string]any{"type": "clipboard", "entry": entry, "auto_copy": copied})

	writeJSON(w, http.StatusOK, map[string]any{"status": "received", "auto_copied": copied})
}

func (s *Server) handleUploadInit(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "Method not allowed."})
		return
	}
	devID, ok, autoAccept := s.authorize(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Device not paired. Please scan the QR code first."})
		return
	}

	var req struct {
		TransferID   string `json:"transfer_id"`
		FileName     string `json:"file_name"`
		RelPath      string `json:"rel_path"`
		IsFolder     bool   `json:"is_folder"`
		TotalSize    int64  `json:"total_size"`
		ExpectedHash string `json:"expected_hash"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid upload metadata."})
		return
	}
	if req.TransferID == "" || req.FileName == "" || req.TotalSize < 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Missing transfer_id, file_name, or total_size."})
		return
	}

	c := s.cfg.Get()
	fromName := devID
	if dev, exists := c.TrustedDevices[devID]; exists {
		fromName = dev.Name
	}

	// If Auto-Accept is OFF for this device, ask user via Approve/Decline prompt
	if !autoAccept {
		accepted := s.requestManualApproval(req.TransferID, devID, fromName, req.FileName, req.TotalSize)
		if !accepted {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "Transfer declined or timed out on PC."})
			return
		}
	}

	_ = storage.EnsureFolderStructure(c.SaveDir)

	if freeBytes, err := platform.GetFreeDiskSpace(c.SaveDir); err == nil {
		if uint64(req.TotalSize)+50*1024*1024 > freeBytes {
			msg := fmt.Sprintf("Not enough storage space. Required: %s, Available: %s.",
				formatBytes(req.TotalSize), formatBytes(int64(freeBytes)))
			platform.ShowNotification("Transfer Blocked", msg)
			writeJSON(w, http.StatusInsufficientStorage, map[string]string{"error": msg})
			return
		}
	}

	if existing, found := s.resumer.Get(req.TransferID); found && existing.Status != "completed" {
		st, err := s.resumer.InitOrResume(*existing)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"status":         "resumed",
			"transfer_id":    st.ID,
			"received_bytes": st.ReceivedBytes,
		})
		return
	}

	finalPath, err := storage.ResolveDestination(c.SaveDir, req.FileName, req.RelPath, req.IsFolder, c.AutoOrganize, c.DuplicatePolicy)
	if err != nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}

	st, err := s.resumer.InitOrResume(storage.TransferState{
		ID:           req.TransferID,
		DeviceID:     devID,
		DeviceName:   fromName,
		FileName:     req.FileName,
		RelPath:      req.RelPath,
		IsFolder:     req.IsFolder,
		TotalSize:    req.TotalSize,
		ExpectedHash: req.ExpectedHash,
		FinalPath:    finalPath,
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status":         "ready",
		"transfer_id":    st.ID,
		"received_bytes": st.ReceivedBytes,
	})
}

func (s *Server) handleUploadStatus(w http.ResponseWriter, r *http.Request) {
	if _, ok, _ := s.authorize(r); !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Unauthorized."})
		return
	}
	id := r.URL.Query().Get("id")
	st, ok := s.resumer.Get(id)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "Transfer not found."})
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleUploadChunk(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "Method not allowed."})
		return
	}
	if _, ok, _ := s.authorize(r); !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Unauthorized."})
		return
	}

	id := r.URL.Query().Get("id")
	offset, err := strconv.ParseInt(r.URL.Query().Get("offset"), 10, 64)
	if id == "" || err != nil || offset < 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid transfer id or byte offset."})
		return
	}

	s.beginActiveTransfer()
	defer s.endActiveTransfer()

	newOffset, err := s.resumer.WriteChunk(id, offset, r.Body)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}

	if st, ok := s.resumer.Get(id); ok {
		pct := 0.0
		if st.TotalSize > 0 {
			pct = (float64(newOffset) / float64(st.TotalSize)) * 100.0
		}
		s.broadcast(ProgressEvent{
			Type:          "progress",
			TransferID:    id,
			FileName:      st.FileName,
			ReceivedBytes: newOffset,
			TotalSize:     st.TotalSize,
			Percent:       pct,
			Status:        "in_progress",
		})
	}

	writeJSON(w, http.StatusOK, map[string]any{"status": "chunk_saved", "received_bytes": newOffset})
}

func (s *Server) handleUploadFinish(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "Method not allowed."})
		return
	}
	if _, ok, _ := s.authorize(r); !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Unauthorized."})
		return
	}
	id := r.URL.Query().Get("id")
	st, err := s.resumer.Finalize(id)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}

	if !st.IsFolder {
		platform.ShowNotification("File Received", fmt.Sprintf("Saved %s from %s", st.FileName, st.DeviceName))
	}

	s.broadcast(ProgressEvent{
		Type:          "progress",
		TransferID:    id,
		FileName:      st.FileName,
		ReceivedBytes: st.TotalSize,
		TotalSize:     st.TotalSize,
		Percent:       100,
		Status:        "completed",
	})

	writeJSON(w, http.StatusOK, map[string]any{"status": "completed", "saved_path": st.FinalPath})
}

func (s *Server) handleUploadDiscard(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	_ = s.resumer.Discard(id)
	writeJSON(w, http.StatusOK, map[string]string{"status": "discarded"})
}

func (s *Server) handleWS(w http.ResponseWriter, r *http.Request) {
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	s.wsMu.Lock()
	s.wsClients[conn] = true
	s.wsMu.Unlock()

	defer func() {
		s.wsMu.Lock()
		delete(s.wsClients, conn)
		s.wsMu.Unlock()
		_ = conn.Close()
	}()

	for {
		if _, _, err := conn.ReadMessage(); err != nil {
			break
		}
	}
}

func (s *Server) handleLocalQRPNG(w http.ResponseWriter, r *http.Request) {
	c := s.cfg.Get()
	payload, _ := json.Marshal(map[string]any{
		"app":         "QuickDropLAN",
		"version":     1,
		"device_id":   c.DeviceID,
		"device_name": c.DeviceName,
		"ips":         GetLocalIPs(),
		"port":        c.Port,
		"pair_token":  c.PairToken,
	})
	png, err := qrcode.Encode(string(payload), qrcode.Medium, 260)
	if err != nil {
		http.Error(w, "Failed to generate QR code", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	_, _ = w.Write(png)
}

func (s *Server) handleFavicon(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "image/x-icon")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	_, _ = w.Write(brand.ICOBytes)
}

func (s *Server) handleLogoPNG(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	_, _ = w.Write(brand.PNGBytes)
}

func (s *Server) handleLocalQRPage(w http.ResponseWriter, r *http.Request) {
	c := s.cfg.Get()
	ips := GetLocalIPs()
	ipDisplay := "No active network detected"
	if len(ips) > 0 {
		ipDisplay = fmt.Sprintf("%s:%d", ips[0], c.Port)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprintf(w, `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<title>Pair Device — QuickDrop LAN</title>
<link rel="icon" type="image/png" href="/local/logo.png">
<link rel="shortcut icon" href="/favicon.ico">
<style>
  :root {
    --bg: #f3f3f3; --surface: #ffffff; --surface-2: #f7f7f7;
    --border: rgba(0,0,0,0.08); --text: #1b1b1b; --muted: #5f6368; --accent: #0067c0;
  }
  html.dark {
    --bg: #202020; --surface: #2b2b2b; --surface-2: #323232;
    --border: rgba(255,255,255,0.08); --text: #f3f3f3; --muted: #a6a6a6; --accent: #60cdff;
  }
  body { margin:0; font-family:'Segoe UI Variable','Segoe UI',system-ui,sans-serif; background:var(--bg); color:var(--text); display:flex; align-items:center; justify-content:center; min-height:100vh; }
  .card { background:var(--surface); border:1px solid var(--border); border-radius:16px; padding:22px; width:330px; text-align:center; box-shadow:0 12px 32px rgba(0,0,0,0.18); }
  h2 { margin:0 0 6px; font-size:17px; font-weight:600; }
  p { margin:0 0 14px; font-size:12.5px; color:var(--muted); }
  .qr-box { background:#fff; padding:12px; border-radius:12px; display:inline-block; margin-bottom:14px; border:1px solid rgba(0,0,0,0.08); }
  .qr-box img { display:block; width:210px; height:210px; }
  .meta { background:var(--surface-2); border-radius:10px; padding:9px 12px; font-size:12px; color:var(--muted); text-align:left; line-height:1.55; }
  .meta strong { color:var(--accent); }
  .state-box { display:none; padding:28px 12px; }
  .spinner { width:44px; height:44px; border:4px solid var(--border); border-top-color:var(--accent); border-radius:50%%; margin:0 auto 14px; animation:spin 0.8s linear infinite; }
  @keyframes spin { to { transform:rotate(360deg); } }
  .check { width:54px; height:54px; border-radius:50%%; background:#16a34a; color:#fff; font-size:28px; display:flex; align-items:center; justify-content:center; margin:0 auto 14px; }
</style>
</head>
<body>
  <div class="card">
    <div id="qrView">
      <h2>Pair with %s</h2>
      <p>Scan from QuickDrop mobile app over Wi-Fi, Hotspot, or USB.</p>
      <div class="qr-box"><img src="/local/qr.png?t=%d" alt="Pairing QR Code"></div>
      <div class="meta">
        <div><strong>Address:</strong> %s</div>
        <div><strong>Save Folder:</strong> %s</div>
      </div>
    </div>
    <div id="connectingView" class="state-box">
      <div class="spinner"></div>
      <h2>Connecting...</h2>
      <p>Finishing secure pairing with your phone</p>
    </div>
    <div id="connectedView" class="state-box">
      <div class="check">✓</div>
      <h2 id="connectedTitle">Connected!</h2>
      <p>Closing automatically...</p>
    </div>
  </div>
<script>
(async () => {
  try {
    const r = await fetch('/local/api/theme');
    const d = await r.json();
    document.documentElement.classList.toggle('dark', !!d.dark);
  } catch {}
})();

function showConnected(devName) {
  document.getElementById('qrView').style.display = 'none';
  document.getElementById('connectingView').style.display = 'block';
  setTimeout(() => {
    document.getElementById('connectingView').style.display = 'none';
    document.getElementById('connectedTitle').textContent = 'Connected to ' + (devName || 'Phone') + '!';
    document.getElementById('connectedView').style.display = 'block';
    setTimeout(() => { window.close(); }, 1400);
  }, 600);
}

try {
  const ws = new WebSocket('ws://' + location.host + '/ws');
  ws.onmessage = (ev) => {
    try {
      const msg = JSON.parse(ev.data);
      if (msg.type === 'paired') {
        showConnected(msg.device_name);
      }
    } catch {}
  };
} catch {}
</script>
</body>
</html>`, c.DeviceName, time.Now().Unix(), ipDisplay, c.SaveDir)
}

func (s *Server) handleLocalState(w http.ResponseWriter, r *http.Request) {
	c := s.cfg.Get()
	online := s.discovery.OnlinePeers()
	type devView struct {
		config.TrustedDevice
		Online bool `json:"online"`
	}
	devs := make([]devView, 0, len(c.TrustedDevices))
	for _, d := range c.TrustedDevices {
		_, isOn := online[d.ID]
		devs = append(devs, devView{TrustedDevice: d, Online: isOn})
	}
	s.clipMu.RLock()
	clips := append([]ClipboardEntry(nil), s.clipHistory...)
	s.clipMu.RUnlock()

	s.approvalMu.Lock()
	pending := make([]*PendingApproval, 0, len(s.approvals))
	for _, p := range s.approvals {
		pending = append(pending, p)
	}
	s.approvalMu.Unlock()

	writeJSON(w, http.StatusOK, map[string]any{
		"settings":  c,
		"ips":       GetLocalIPs(),
		"devices":   devs,
		"transfers": s.resumer.List(),
		"clipboard": clips,
		"approvals": pending,
	})
}

func (s *Server) handleLocalSaveSettings(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "Method not allowed."})
		return
	}
	var req struct {
		DeviceName       string `json:"device_name"`
		SaveDir          string `json:"save_dir"`
		StartWithWindows bool   `json:"start_with_windows"`
		ContextMenu      bool   `json:"context_menu"`
		GlobalAutoAccept bool   `json:"global_auto_accept"`
		AutoCopyText     bool   `json:"auto_copy_text"`
		AutoOrganize     bool   `json:"auto_organize"`
		KeepAwake        bool   `json:"keep_awake"`
		SoundEnabled     bool   `json:"sound_enabled"`
		DuplicatePolicy  string `json:"duplicate_policy"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid settings payload."})
		return
	}
	_ = platform.SetStartup(req.StartWithWindows)
	_ = platform.SetContextMenu(req.ContextMenu)
	err := s.cfg.Update(func(cfg *config.Settings) {
		if req.DeviceName != "" {
			cfg.DeviceName = req.DeviceName
		}
		if req.SaveDir != "" {
			cfg.SaveDir = req.SaveDir
		}
		cfg.StartWithWindows = req.StartWithWindows
		cfg.ContextMenu = req.ContextMenu
		cfg.GlobalAutoAccept = req.GlobalAutoAccept
		cfg.AutoCopyText = req.AutoCopyText
		cfg.AutoOrganize = req.AutoOrganize
		cfg.KeepAwake = req.KeepAwake
		cfg.SoundEnabled = req.SoundEnabled
		if req.DuplicatePolicy != "" {
			cfg.DuplicatePolicy = req.DuplicatePolicy
		}
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	_ = storage.EnsureFolderStructure(s.cfg.Get().SaveDir)
	writeJSON(w, http.StatusOK, map[string]string{"status": "saved"})
}

func (s *Server) handleLocalToggleTrust(w http.ResponseWriter, r *http.Request) {
	var req struct {
		DeviceID string `json:"device_id"`
		Trusted  bool   `json:"trusted"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid request."})
		return
	}
	_ = s.cfg.SetDeviceTrusted(req.DeviceID, req.Trusted)
	writeJSON(w, http.StatusOK, map[string]string{"status": "updated"})
}

func (s *Server) handleLocalRemoveDevice(w http.ResponseWriter, r *http.Request) {
	var req struct {
		DeviceID string `json:"device_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid request."})
		return
	}
	_ = s.cfg.RemoveDevice(req.DeviceID)
	writeJSON(w, http.StatusOK, map[string]string{"status": "removed"})
}

func (s *Server) handleLocalApprovalDecision(w http.ResponseWriter, r *http.Request) {
	var req struct {
		TransferID string `json:"transfer_id"`
		Accept     bool   `json:"accept"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid request."})
		return
	}
	s.approvalMu.Lock()
	pa, ok := s.approvals[req.TransferID]
	s.approvalMu.Unlock()
	if ok {
		select {
		case pa.decisionCh <- req.Accept:
		default:
		}
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleLocalFixFirewall(w http.ResponseWriter, r *http.Request) {
	c := s.cfg.Get()
	if err := platform.FixWindowsFirewall(c.Port, c.DiscoveryPort); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "firewall_prompted"})
}

func (s *Server) handleLocalQuickSendTrigger(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Path string `json:"path"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Path == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Path is required."})
		return
	}
	port := s.cfg.Get().Port
	targetURL := fmt.Sprintf("http://127.0.0.1:%d/local/send?path=%s", port, url.QueryEscape(req.Path))
	_ = platform.OpenCompactPopup(targetURL, 820, 470)
	writeJSON(w, http.StatusOK, map[string]string{"status": "opened"})
}

func (s *Server) handleLocalSendPath(w http.ResponseWriter, r *http.Request) {
	var req struct {
		DeviceID string `json:"device_id"`
		Path     string `json:"path"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.DeviceID == "" || req.Path == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Device and file/folder path are required."})
		return
	}
	go func() {
		if err := s.SendPathToDevice(req.DeviceID, req.Path); err != nil {
			platform.ShowNotification("QuickDrop Send Failed", err.Error())
		}
	}()
	writeJSON(w, http.StatusOK, map[string]string{"status": "started"})
}

func (s *Server) handleLocalSendText(w http.ResponseWriter, r *http.Request) {
	var req struct {
		DeviceID string `json:"device_id"`
		Text     string `json:"text"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.DeviceID == "" || req.Text == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Device and text are required."})
		return
	}
	if err := s.SendTextToDevice(req.DeviceID, req.Text); err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "sent"})
}

func (s *Server) handleLocalSendPage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte(sendHTML))
}

func (s *Server) handleLocalSettingsPage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte(settingsHTML))
}

func stripHostPort(addr string) string {
	if host, _, err := net.SplitHostPort(addr); err == nil {
		return host
	}
	return addr
}

func (s *Server) handleLocalTheme(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]bool{"dark": platform.IsWindowsDarkMode()})
}

func (s *Server) handleReceiveClipboardImage(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "Method not allowed."})
		return
	}
	devID, ok, _ := s.authorize(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Device not paired. Please scan the QR code first."})
		return
	}
	imgBytes, err := io.ReadAll(io.LimitReader(r.Body, 25*1024*1024))
	if err != nil || len(imgBytes) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Empty clipboard image payload."})
		return
	}
	c := s.cfg.Get()
	name := fmt.Sprintf("Clipboard_%s.png", time.Now().Format("20060102_150405"))
	destDir := filepath.Join(c.SaveDir, "Photos")
	_ = os.MkdirAll(destDir, 0o755)
	destPath := filepath.Join(destDir, name)
	_ = os.WriteFile(destPath, imgBytes, 0o644)

	copied := false
	if c.AutoCopyText {
		if err := platform.WriteClipboardImage(imgBytes); err == nil {
			copied = true
		}
	}
	senderName := devID
	if d, exists := c.TrustedDevices[devID]; exists {
		senderName = d.Name
	}
	platform.ShowNotification("Clipboard Image Received", fmt.Sprintf("From %s — saved & copied to clipboard.", senderName))
	writeJSON(w, http.StatusOK, map[string]any{"status": "received", "auto_copied": copied, "saved_path": destPath})
}

func (s *Server) handleLocalClipboardPreview(w http.ResponseWriter, r *http.Request) {
	if imgBytes, err := platform.ReadClipboardImage(); err == nil && len(imgBytes) > 0 {
		writeJSON(w, http.StatusOK, map[string]any{
			"type":     "image",
			"size":     len(imgBytes),
			"data_uri": "data:image/png;base64," + base64.StdEncoding.EncodeToString(imgBytes),
		})
		return
	}
	if text, err := platform.ReadClipboard(); err == nil && strings.TrimSpace(text) != "" {
		writeJSON(w, http.StatusOK, map[string]any{
			"type": "text",
			"text": text,
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"type": "empty"})
}

func (s *Server) handleLocalSendClipboard(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "Method not allowed."})
		return
	}
	var req struct {
		DeviceID string `json:"device_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.DeviceID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Target device is required."})
		return
	}
	if imgBytes, err := platform.ReadClipboardImage(); err == nil && len(imgBytes) > 0 {
		if err := s.SendClipboardImageToDevice(req.DeviceID, imgBytes); err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "sent", "type": "image"})
		return
	}
	text, err := platform.ReadClipboard()
	if err != nil || strings.TrimSpace(text) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Your PC clipboard is empty."})
		return
	}
	if err := s.SendTextToDevice(req.DeviceID, text); err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "sent", "type": "text"})
}

func (s *Server) handleLocalSendUploaded(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "Method not allowed."})
		return
	}
	if err := r.ParseMultipartForm(64 << 20); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Failed to read uploaded files."})
		return
	}
	deviceID := r.FormValue("device_id")
	if deviceID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Please select a target device."})
		return
	}
	files := r.MultipartForm.File["files"]
	if len(files) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Please select at least one file."})
		return
	}

	tmpDir, err := os.MkdirTemp("", "qd_multi_*")
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to stage files."})
		return
	}
	var staged []string
	for _, fh := range files {
		src, err := fh.Open()
		if err != nil {
			continue
		}
		dstPath := filepath.Join(tmpDir, filepath.Base(fh.Filename))
		dst, err := os.Create(dstPath)
		if err != nil {
			_ = src.Close()
			continue
		}
		_, _ = io.Copy(dst, src)
		_ = dst.Close()
		_ = src.Close()
		staged = append(staged, dstPath)
	}

	go func(devID string, paths []string, dir string) {
		defer os.RemoveAll(dir)
		sent := 0
		var lastErr error
		for _, p := range paths {
			if err := s.SendPathToDevice(devID, p); err != nil {
				lastErr = err
			} else {
				sent++
			}
		}
		if lastErr != nil && sent == 0 {
			platform.ShowNotification("QuickDrop Send Failed", lastErr.Error())
		} else if sent > 0 {
			platform.ShowNotification("QuickDrop Transfer Complete", fmt.Sprintf("Sent %d file(s) successfully.", sent))
		}
	}(deviceID, staged, tmpDir)

	writeJSON(w, http.StatusOK, map[string]any{"status": "queued", "count": len(staged)})
}

func formatBytes(b int64) string {
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%d B", b)
	}
	div, exp := int64(unit), 0
	for n := b / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(b)/float64(div), "KMGTPE"[exp])
}

const sendHTML = `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<title>Send — QuickDrop LAN</title>
<link rel="icon" type="image/png" href="/local/logo.png">
<link rel="shortcut icon" href="/favicon.ico">
<style>
  :root {
    --bg: #f3f3f3;
    --surface: #ffffff;
    --surface-2: #f8f8f8;
    --border: rgba(0, 0, 0, 0.08);
    --text: #1b1b1b;
    --muted: #5f6368;
    --accent: #0067c0;
    --accent-soft: rgba(0, 103, 192, 0.10);
    --shadow: 0 2px 8px rgba(0,0,0,0.05);
  }
  html.dark {
    --bg: #202020;
    --surface: #2b2b2b;
    --surface-2: #323232;
    --border: rgba(255, 255, 255, 0.08);
    --text: #f3f3f3;
    --muted: #a6a6a6;
    --accent: #60cdff;
    --accent-soft: rgba(96, 205, 255, 0.14);
    --shadow: 0 4px 14px rgba(0,0,0,0.30);
  }
  * { box-sizing: border-box; }
  body {
    margin: 0;
    font-family: 'Segoe UI Variable', 'Segoe UI', system-ui, sans-serif;
    background: var(--bg);
    color: var(--text);
    padding: 14px;
    height: 100vh;
    display: flex;
    overflow: hidden;
  }
  .grid {
    display: grid;
    grid-template-columns: 300px 1fr;
    gap: 12px;
    width: 100%;
    height: 100%;
    min-height: 0;
  }
  .col {
    display: flex;
    flex-direction: column;
    gap: 12px;
    min-height: 0;
  }
  .card {
    background: var(--surface);
    border: 1px solid var(--border);
    border-radius: 12px;
    padding: 13px;
    box-shadow: var(--shadow);
  }
  .card-title {
    font-size: 11px;
    font-weight: 700;
    letter-spacing: 0.06em;
    text-transform: uppercase;
    color: var(--muted);
    margin: 0 0 8px;
    display: flex;
    justify-content: space-between;
    align-items: center;
  }
  .icon-btn {
    background: var(--surface-2);
    border: 1px solid var(--border);
    color: var(--text);
    border-radius: 6px;
    padding: 3px 8px;
    font-size: 11px;
    font-weight: 600;
    cursor: pointer;
  }
  select, input[type=text], textarea {
    width: 100%;
    background: var(--surface-2);
    border: 1px solid var(--border);
    color: var(--text);
    border-radius: 8px;
    padding: 8px 10px;
    font-family: inherit;
    font-size: 13px;
    outline: none;
  }
  select:focus, input[type=text]:focus, textarea:focus { border-color: var(--accent); }
  .btn {
    background: var(--accent);
    color: #ffffff;
    border: none;
    border-radius: 8px;
    padding: 8px 13px;
    font-family: inherit;
    font-size: 13px;
    font-weight: 600;
    cursor: pointer;
  }
  html.dark .btn { color: #0b1120; }
  .btn:hover { opacity: 0.92; }
  .btn.secondary {
    background: var(--surface-2);
    color: var(--text);
    border: 1px solid var(--border);
  }
  .btn-row { display: flex; gap: 8px; margin-top: 9px; }
  .dropzone {
    border: 2px dashed var(--border);
    border-radius: 10px;
    padding: 18px 12px;
    text-align: center;
    background: var(--surface-2);
    cursor: pointer;
    transition: border-color 0.15s, background 0.15s;
  }
  .dropzone.over { border-color: var(--accent); background: var(--accent-soft); }
  .dropzone strong { display: block; font-size: 13.5px; margin-bottom: 3px; }
  .dropzone span { font-size: 12px; color: var(--muted); }
  .file-list { margin-top: 8px; max-height: 92px; overflow-y: auto; font-size: 12px; }
  .file-chip {
    display: flex; justify-content: space-between; align-items: center;
    padding: 4px 8px; border-radius: 6px; background: var(--surface-2); margin-bottom: 4px;
  }
  .progress-wrap { margin-top: 8px; display: none; }
  .bar-bg { height: 6px; border-radius: 6px; background: var(--surface-2); overflow: hidden; }
  .bar-fill { height: 100%; width: 0%; background: var(--accent); transition: width 0.2s; }
  .progress-meta { display: flex; justify-content: space-between; font-size: 11.5px; color: var(--muted); margin-top: 4px; }
  .modal-backdrop {
    position: fixed; inset: 0; background: rgba(0,0,0,0.45);
    display: none; align-items: center; justify-content: center; z-index: 999;
  }
  .modal-backdrop.show { display: flex; }
  .modal {
    background: var(--surface); border: 1px solid var(--border); border-radius: 14px;
    width: 370px; max-width: 92vw; padding: 18px; box-shadow: 0 16px 40px rgba(0,0,0,0.32); text-align: center;
  }
  .modal h3 { margin: 0 0 8px; font-size: 15.5px; }
  .modal p { margin: 0 0 14px; font-size: 13px; color: var(--muted); line-height: 1.45; white-space: pre-wrap; word-break: break-word; }
  .modal img { max-width: 100%; max-height: 150px; border-radius: 8px; margin-bottom: 12px; border: 1px solid var(--border); }
  .modal-actions { display: flex; justify-content: center; gap: 10px; }
  .modal-actions .btn { min-width: 92px; }
</style>
</head>
<body>
  <div class="grid">
    <div class="col">
      <div class="card">
        <div class="card-title">
          <span>Target Device</span>
          <button class="icon-btn" onclick="loadDevices()">Refresh</button>
        </div>
        <select id="device"></select>
        <div class="btn-row">
          <button class="btn" style="flex:1" onclick="previewAndSendClipboard()">Send Clipboard (Image / Text)</button>
        </div>
      </div>

      <div class="card" style="flex:1; display:flex; flex-direction:column;">
        <div class="card-title">Send Text (Auto-Copy)</div>
        <textarea id="text" style="flex:1; resize:none;" placeholder="Type or paste a link or note to auto-copy on your phone..."></textarea>
        <div class="btn-row">
          <button class="btn" style="flex:1" onclick="sendText()">Send Text</button>
        </div>
      </div>
    </div>

    <div class="col">
      <div class="card" style="flex:1; display:flex; flex-direction:column;">
        <div class="card-title">
          <span>Send Multiple Files</span>
          <span id="fileCount" style="font-weight:500;">0 selected</span>
        </div>
        <div id="dropzone" class="dropzone" onclick="document.getElementById('fileInput').click()">
          <strong>Drop files here or click to browse</strong>
          <span>Photos, videos, ZIPs, documents & APKs</span>
          <input id="fileInput" type="file" multiple style="display:none">
        </div>
        <div id="fileList" class="file-list"></div>
        <div id="progressWrap" class="progress-wrap">
          <div class="bar-bg"><div id="barFill" class="bar-fill"></div></div>
          <div class="progress-meta">
            <span id="progLabel">Preparing...</span>
            <span id="progPct">0%</span>
          </div>
        </div>
        <div class="btn-row" style="margin-top:auto;">
          <button class="btn" style="flex:1" onclick="sendSelectedFiles()">Send Selected Files</button>
          <button class="btn secondary" onclick="clearFiles()">Clear</button>
        </div>
      </div>

      <div class="card">
        <div class="card-title">Folder / Direct Path</div>
        <div style="display:flex; gap:8px;">
          <input id="path" type="text" placeholder="C:\Users\...\Folder or File path">
          <button class="btn" style="white-space:nowrap;" onclick="sendPath()">Send Path</button>
        </div>
      </div>
    </div>
  </div>

  <div id="modalBg" class="modal-backdrop">
    <div class="modal">
      <h3 id="modalTitle">Notice</h3>
      <img id="modalImg" style="display:none;" alt="Clipboard preview">
      <p id="modalMsg"></p>
      <div id="modalActions" class="modal-actions"></div>
    </div>
  </div>

<script>
let selectedFiles = [];

async function syncTheme() {
  try {
    const r = await fetch('/local/api/theme');
    const d = await r.json();
    document.documentElement.classList.toggle('dark', !!d.dark);
  } catch {
    if (window.matchMedia && window.matchMedia('(prefers-color-scheme: dark)').matches) {
      document.documentElement.classList.add('dark');
    }
  }
}

function showPopup(title, message, options = {}) {
  return new Promise(resolve => {
    const bg = document.getElementById('modalBg');
    const img = document.getElementById('modalImg');
    document.getElementById('modalTitle').textContent = title;
    document.getElementById('modalMsg').textContent = message;
    if (options.imgUri) {
      img.src = options.imgUri;
      img.style.display = 'block';
    } else {
      img.style.display = 'none';
    }
    const actions = document.getElementById('modalActions');
    actions.innerHTML = '';
    if (options.confirm) {
      const cBtn = document.createElement('button');
      cBtn.className = 'btn secondary';
      cBtn.textContent = 'Cancel';
      cBtn.onclick = () => { bg.classList.remove('show'); resolve(false); };
      const okBtn = document.createElement('button');
      okBtn.className = 'btn';
      okBtn.textContent = options.confirmLabel || 'Send';
      okBtn.onclick = () => { bg.classList.remove('show'); resolve(true); };
      actions.appendChild(cBtn);
      actions.appendChild(okBtn);
    } else {
      const okBtn = document.createElement('button');
      okBtn.className = 'btn';
      okBtn.textContent = 'OK';
      okBtn.onclick = () => { bg.classList.remove('show'); resolve(true); };
      actions.appendChild(okBtn);
    }
    bg.classList.add('show');
  });
}

const params = new URLSearchParams(window.location.search);
if (params.get('path')) document.getElementById('path').value = params.get('path');

async function loadDevices() {
  try {
    const res = await fetch('/local/api/state');
    const data = await res.json();
    const sel = document.getElementById('device');
    if (!data.devices || !data.devices.length) {
      sel.innerHTML = '<option value="">No paired devices — scan QR first</option>';
      return;
    }
    sel.innerHTML = data.devices.map(d =>
      '<option value="' + d.id + '">' + d.name + ' (' + (d.online ? 'Online' : 'Offline') + ')</option>'
    ).join('');
  } catch (e) {
    showPopup('Connection Error', 'Could not load paired devices.');
  }
}

function renderFiles() {
  const list = document.getElementById('fileList');
  document.getElementById('fileCount').textContent = selectedFiles.length + ' selected';
  list.innerHTML = selectedFiles.map(f =>
    '<div class="file-chip"><span>' + f.name + ' (' + (f.size/1024/1024).toFixed(1) + ' MB)</span></div>'
  ).join('');
}

function clearFiles() {
  selectedFiles = [];
  document.getElementById('fileInput').value = '';
  renderFiles();
}

const dz = document.getElementById('dropzone');
dz.addEventListener('dragover', e => { e.preventDefault(); dz.classList.add('over'); });
dz.addEventListener('dragleave', () => dz.classList.remove('over'));
dz.addEventListener('drop', e => {
  e.preventDefault(); dz.classList.remove('over');
  if (e.dataTransfer.files.length) {
    selectedFiles = [...selectedFiles, ...Array.from(e.dataTransfer.files)];
    renderFiles();
  }
});
document.getElementById('fileInput').addEventListener('change', e => {
  selectedFiles = [...selectedFiles, ...Array.from(e.target.files)];
  renderFiles();
});

async function sendSelectedFiles() {
  const device_id = document.getElementById('device').value;
  if (!device_id) return showPopup('No Device Selected', 'Please pair and select a target device first.');
  if (!selectedFiles.length) return showPopup('No Files Selected', 'Drop or browse one or more files to send.');

  const wrap = document.getElementById('progressWrap');
  const fill = document.getElementById('barFill');
  const label = document.getElementById('progLabel');
  const pct = document.getElementById('progPct');
  wrap.style.display = 'block';
  fill.style.width = '10%';
  label.textContent = 'Sending ' + selectedFiles.length + ' file(s)...';
  pct.textContent = '10%';

  const fd = new FormData();
  fd.append('device_id', device_id);
  selectedFiles.forEach(f => fd.append('files', f));

  const xhr = new XMLHttpRequest();
  xhr.open('POST', '/local/api/send-uploaded');
  xhr.upload.onprogress = e => {
    if (e.lengthComputable) {
      const p = Math.round((e.loaded / e.total) * 100);
      fill.style.width = p + '%';
      pct.textContent = p + '%';
    }
  };
  xhr.onload = async () => {
    wrap.style.display = 'none';
    if (xhr.status >= 200 && xhr.status < 300) {
      clearFiles();
      await showPopup('Transfer Started', 'Your files are being delivered to the target device.');
    } else {
      let msg = 'Failed to send files.';
      try { msg = JSON.parse(xhr.responseText).error || msg; } catch {}
      await showPopup('Send Failed', msg);
    }
  };
  xhr.onerror = async () => {
    wrap.style.display = 'none';
    await showPopup('Transfer Error', 'Could not reach QuickDrop local service.');
  };
  xhr.send(fd);
}

async function sendPath() {
  const device_id = document.getElementById('device').value;
  const path = document.getElementById('path').value.trim();
  if (!device_id) return showPopup('No Device Selected', 'Please pair and select a target device first.');
  if (!path) return showPopup('Missing Path', 'Enter a valid file or folder path on your PC.');
  const res = await fetch('/local/api/send-path', { method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify({device_id, path}) });
  if (res.ok) {
    await showPopup('Transfer Started', 'Sending path to target device.');
  } else {
    const err = await res.json().catch(() => ({}));
    await showPopup('Send Failed', err.error || 'Could not start transfer.');
  }
}

async function sendText() {
  const device_id = document.getElementById('device').value;
  const text = document.getElementById('text').value.trim();
  if (!device_id) return showPopup('No Device Selected', 'Please pair and select a target device first.');
  if (!text) return showPopup('Empty Text', 'Type or paste some text to send.');
  const res = await fetch('/local/api/send-text', { method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify({device_id, text}) });
  if (res.ok) {
    document.getElementById('text').value = '';
    await showPopup('Text Sent', 'Text delivered and auto-copied on target device!');
  } else {
    const err = await res.json().catch(() => ({}));
    await showPopup('Send Failed', err.error || 'Could not send text.');
  }
}

async function previewAndSendClipboard() {
  const device_id = document.getElementById('device').value;
  if (!device_id) return showPopup('No Device Selected', 'Please pair and select a target device first.');
  const pr = await fetch('/local/api/clipboard-preview');
  const p = await pr.json();
  if (p.type === 'empty') {
    return showPopup('Clipboard Empty', 'Copy text or an image on your PC first.');
  }
  let ok = false;
  if (p.type === 'image') {
    ok = await showPopup('Send Clipboard Image?', 'Send this copied image to the selected device?', { confirm: true, confirmLabel: 'Send Image', imgUri: p.data_uri });
  } else {
    const snippet = p.text.length > 220 ? p.text.slice(0, 220) + '...' : p.text;
    ok = await showPopup('Send Clipboard Text?', snippet, { confirm: true, confirmLabel: 'Send Text' });
  }
  if (!ok) return;

  const res = await fetch('/local/api/send-clipboard', { method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify({device_id}) });
  if (res.ok) {
    await showPopup('Clipboard Sent', 'Clipboard content sent & auto-copied on target device!');
  } else {
    const err = await res.json().catch(() => ({}));
    await showPopup('Clipboard Send Failed', err.error || 'Could not send clipboard.');
  }
}

syncTheme();
loadDevices();
</script>
</body>
</html>`
const settingsHTML = `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<title>QuickDrop — Settings & Transfers</title>
<link rel="icon" type="image/png" href="/local/logo.png">
<link rel="shortcut icon" href="/favicon.ico">
<style>
  body { margin:0; font-family:'Segoe UI',system-ui,sans-serif; background:#0f172a; color:#f1f5f9; padding:20px; }
  h2 { margin:0 0 14px; font-size:18px; }
  h3 { margin:18px 0 10px; font-size:13px; color:#38bdf8; text-transform:uppercase; letter-spacing:0.05em; }
  .card { background:#1e293b; border:1px solid #334155; border-radius:12px; padding:14px; margin-bottom:14px; }
  .row { display:flex; justify-content:space-between; align-items:center; padding:8px 0; border-bottom:1px solid #334155; font-size:13px; }
  .row:last-child { border-bottom:none; }
  input[type=text], select { background:#0f172a; border:1px solid #475569; color:#f8fafc; border-radius:8px; padding:6px 10px; font-size:13px; width:220px; }
  button { background:#0ea5e9; color:#fff; border:none; border-radius:8px; padding:8px 14px; font-size:13px; font-weight:600; cursor:pointer; }
  button.secondary { background:#334155; margin-left:8px; }
  button.accept { background:#22c55e; padding:5px 10px; font-size:12px; margin-right:6px; }
  button.danger { background:#ef4444; padding:5px 10px; font-size:12px; }
  .dot { display:inline-block; width:8px; height:8px; border-radius:50%; margin-right:6px; }
  .on { background:#22c55e; } .off { background:#64748b; }
  #msg { font-size:12px; color:#4ade80; margin-left:10px; }
</style>
</head>
<body>
  <h2>QuickDrop LAN Settings</h2>
  <div id="approvals-wrap" style="display:none;">
    <h3>Pending Transfer Approvals</h3>
    <div class="card" id="approvals"></div>
  </div>

  <div class="card">
    <div class="row"><span>Device Name</span><input id="device_name" type="text"></div>
    <div class="row"><span>Save Folder</span><input id="save_dir" type="text"></div>
    <div class="row"><span>Start with Windows</span><input id="start_with_windows" type="checkbox"></div>
    <div class="row"><span>Windows Right-Click "Send via QuickDrop"</span><input id="context_menu" type="checkbox"></div>
    <div class="row"><span>Global Auto-Accept (Trusted Devices)</span><input id="global_auto_accept" type="checkbox"></div>
    <div class="row"><span>Auto-Copy Received Text to Clipboard</span><input id="auto_copy_text" type="checkbox"></div>
    <div class="row"><span>Auto-Organize Files by Type</span><input id="auto_organize" type="checkbox"></div>
    <div class="row"><span>Keep PC Awake During Transfers</span><input id="keep_awake" type="checkbox"></div>
    <div class="row"><span>Duplicate File Policy</span>
      <select id="duplicate_policy">
        <option value="auto_rename">Auto-Rename (e.g. file (1).pdf)</option>
        <option value="overwrite">Overwrite Existing</option>
        <option value="skip">Skip Duplicate</option>
      </select>
    </div>
    <div style="margin-top:12px;">
      <button onclick="saveSettings()">Save Settings</button>
      <button class="secondary" onclick="fixFirewall()">Fix Windows Firewall</button>
      <span id="msg"></span>
    </div>
  </div>

  <h3>Saved Devices</h3>
  <div class="card" id="devices">Loading...</div>

  <h3>Recent & Resumable Transfers</h3>
  <div class="card" id="transfers">No transfers yet.</div>

<script>
async function load() {
  const res = await fetch('/local/api/state');
  const data = await res.json();
  const s = data.settings;
  document.getElementById('device_name').value = s.device_name;
  document.getElementById('save_dir').value = s.save_dir;
  document.getElementById('start_with_windows').checked = s.start_with_windows;
  document.getElementById('context_menu').checked = s.context_menu;
  document.getElementById('global_auto_accept').checked = s.global_auto_accept;
  document.getElementById('auto_copy_text').checked = s.auto_copy_text;
  document.getElementById('auto_organize').checked = s.auto_organize;
  document.getElementById('keep_awake').checked = s.keep_awake;
  document.getElementById('duplicate_policy').value = s.duplicate_policy;

  const appWrap = document.getElementById('approvals-wrap');
  const appBox = document.getElementById('approvals');
  if (data.approvals && data.approvals.length) {
    appWrap.style.display = 'block';
    appBox.innerHTML = data.approvals.map(a =>
      '<div class="row">' +
        '<div><strong>' + a.file_name + '</strong> from ' + a.device_name + '</div>' +
        '<div>' +
          '<button class="accept" data-id="' + a.transfer_id + '" onclick="decide(this.dataset.id, true)">Accept</button>' +
          '<button class="danger" data-id="' + a.transfer_id + '" onclick="decide(this.dataset.id, false)">Decline</button>' +
        '</div>' +
      '</div>'
    ).join('');
  } else {
    appWrap.style.display = 'none';
  }

  const devBox = document.getElementById('devices');
  if (!data.devices.length) {
    devBox.innerHTML = '<div class="row">No paired devices yet. Scan the QR code from your phone.</div>';
  } else {
    devBox.innerHTML = data.devices.map(d =>
      '<div class="row">' +
        '<div><span class="dot ' + (d.online ? 'on' : 'off') + '"></span><strong>' + d.name + '</strong> (' + (d.online ? 'Online' : 'Offline') + ')</div>' +
        '<div>' +
          '<label style="margin-right:10px;"><input type="checkbox" data-id="' + d.id + '" ' + (d.trusted ? 'checked' : '') + ' onchange="toggleTrust(this.dataset.id, this.checked)"> Auto-Accept</label>' +
          '<button class="danger" data-id="' + d.id + '" onclick="removeDev(this.dataset.id)">Remove</button>' +
        '</div>' +
      '</div>'
    ).join('');
  }

  const trBox = document.getElementById('transfers');
  if (!data.transfers.length) {
    trBox.innerHTML = '<div class="row">No transfers yet.</div>';
  } else {
    trBox.innerHTML = data.transfers.map(t => {
      const pct = t.total_size > 0 ? Math.round((t.received_bytes / t.total_size) * 100) : 100;
      const dir = t.direction === 'send' ? 'SENT' : 'RECV';
      return '<div class="row"><div>[' + dir + '] <strong>' + t.file_name + '</strong> — ' + t.status + ' (' + pct + '%)</div></div>';
    }).join('');
  }
}

async function saveSettings() {
  const payload = {
    device_name: document.getElementById('device_name').value,
    save_dir: document.getElementById('save_dir').value,
    start_with_windows: document.getElementById('start_with_windows').checked,
    context_menu: document.getElementById('context_menu').checked,
    global_auto_accept: document.getElementById('global_auto_accept').checked,
    auto_copy_text: document.getElementById('auto_copy_text').checked,
    auto_organize: document.getElementById('auto_organize').checked,
    keep_awake: document.getElementById('keep_awake').checked,
    duplicate_policy: document.getElementById('duplicate_policy').value,
  };
  const res = await fetch('/local/api/settings', { method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify(payload) });
  document.getElementById('msg').textContent = res.ok ? 'Saved!' : 'Error saving settings.';
  setTimeout(() => document.getElementById('msg').textContent = '', 2500);
}

async function fixFirewall() {
  await fetch('/local/api/fix-firewall', { method:'POST' });
  document.getElementById('msg').textContent = 'Firewall prompt opened.';
}

async function decide(transfer_id, accept) {
  await fetch('/local/api/approval', { method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify({transfer_id, accept}) });
  load();
}

async function toggleTrust(id, trusted) {
  await fetch('/local/api/device/trust', { method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify({device_id:id, trusted}) });
}

async function removeDev(id) {
  await fetch('/local/api/device/remove', { method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify({device_id:id}) });
  load();
}

load();
setInterval(load, 3000);
</script>
</body>
</html>`
