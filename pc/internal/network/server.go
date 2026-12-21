package network

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
	"github.com/skip2/go-qrcode"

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

	// Crash-Proof Resumable Upload API
	mux.HandleFunc("/api/upload/init", s.handleUploadInit)
	mux.HandleFunc("/api/upload/status", s.handleUploadStatus)
	mux.HandleFunc("/api/upload/chunk", s.handleUploadChunk)
	mux.HandleFunc("/api/upload/finish", s.handleUploadFinish)
	mux.HandleFunc("/api/upload/discard", s.handleUploadDiscard)

	// Live Progress & Presence WebSocket
	mux.HandleFunc("/ws", s.handleWS)

	// Local-only Compact Popups (QR Code, Send File/Folder, Settings & Approvals — 100% English UI)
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
	writeJSON(w, http.StatusOK, map[string]any{
		"status":      "online",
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
		LastIP:     r.RemoteAddr,
		LastPort:   req.Port,
	}
	if err := s.cfg.UpsertDevice(dev); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to save paired device."})
		return
	}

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
<title>QuickDrop — Pair Device</title>
<style>
  body { margin:0; font-family:'Segoe UI',system-ui,sans-serif; background:#0f172a; color:#f8fafc; display:flex; align-items:center; justify-content:center; min-height:100vh; }
  .card { background:#1e293b; border:1px solid #334155; border-radius:16px; padding:24px; width:340px; text-align:center; box-shadow:0 20px 40px rgba(0,0,0,0.4); }
  h2 { margin:0 0 6px; font-size:18px; font-weight:600; }
  p { margin:0 0 18px; font-size:13px; color:#94a3b8; }
  .qr-box { background:#fff; padding:14px; border-radius:12px; display:inline-block; margin-bottom:16px; }
  .qr-box img { display:block; width:220px; height:220px; }
  .meta { background:#0f172a; border-radius:10px; padding:10px 12px; font-size:12px; color:#cbd5e1; text-align:left; line-height:1.6; }
  .meta strong { color:#38bdf8; }
</style>
</head>
<body>
  <div class="card">
    <h2>Pair with %s</h2>
    <p>Scan this QR code from the QuickDrop mobile app over Wi-Fi, Hotspot, or USB.</p>
    <div class="qr-box"><img src="/local/qr.png?t=%d" alt="Pairing QR Code"></div>
    <div class="meta">
      <div><strong>Address:</strong> %s</div>
      <div><strong>Save Folder:</strong> %s</div>
    </div>
  </div>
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
	_ = platform.OpenCompactPopup(targetURL, 480, 520)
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
<title>QuickDrop — Send to Device</title>
<style>
  body { margin:0; font-family:'Segoe UI',system-ui,sans-serif; background:#0f172a; color:#f1f5f9; padding:20px; }
  h2 { margin:0 0 14px; font-size:18px; }
  .card { background:#1e293b; border:1px solid #334155; border-radius:12px; padding:16px; margin-bottom:14px; }
  label { display:block; font-size:12px; color:#94a3b8; margin-bottom:6px; text-transform:uppercase; }
  select, input[type=text], textarea { width:100%; box-sizing:border-box; background:#0f172a; border:1px solid #475569; color:#f8fafc; border-radius:8px; padding:9px 10px; font-size:13px; margin-bottom:12px; }
  button { background:#0ea5e9; color:#fff; border:none; border-radius:8px; padding:9px 16px; font-size:13px; font-weight:600; cursor:pointer; width:100%; }
  #status { margin-top:10px; font-size:13px; color:#38bdf8; }
</style>
</head>
<body>
  <h2>Send via QuickDrop</h2>
  <div class="card">
    <label>Target Paired Device</label>
    <select id="device"></select>
    <label>File or Folder Path on PC</label>
    <input id="path" type="text" placeholder="C:\Users\...\file.mp4 or folder path">
    <button onclick="sendPath()">Send File / Folder</button>
  </div>
  <div class="card">
    <label>Send Text (Auto-Copy on Receiver)</label>
    <textarea id="text" rows="3" placeholder="Paste link, note, or text..."></textarea>
    <button onclick="sendText()">Send Text</button>
  </div>
  <div id="status"></div>
<script>
const params = new URLSearchParams(window.location.search);
if (params.get('path')) document.getElementById('path').value = params.get('path');

async function loadDevices() {
  const res = await fetch('/local/api/state');
  const data = await res.json();
  const sel = document.getElementById('device');
  if (!data.devices.length) {
    sel.innerHTML = '<option value="">No paired devices — scan QR first</option>';
    return;
  }
  sel.innerHTML = data.devices.map(d =>
    '<option value="' + d.id + '">' + d.name + ' (' + (d.online ? 'Online' : 'Offline') + ')</option>'
  ).join('');
}

async function sendPath() {
  const device_id = document.getElementById('device').value;
  const path = document.getElementById('path').value.trim();
  if (!device_id || !path) return;
  const res = await fetch('/local/api/send-path', { method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify({device_id, path}) });
  document.getElementById('status').textContent = res.ok ? 'Transfer started! Check Settings & Transfers for live progress.' : 'Failed to start transfer.';
}

async function sendText() {
  const device_id = document.getElementById('device').value;
  const text = document.getElementById('text').value.trim();
  if (!device_id || !text) return;
  const res = await fetch('/local/api/send-text', { method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify({device_id, text}) });
  document.getElementById('status').textContent = res.ok ? 'Text sent & auto-copied on target device!' : 'Failed to send text.';
}
loadDevices();
</script>
</body>
</html>`

const settingsHTML = `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<title>QuickDrop — Settings & Transfers</title>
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
