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
	SpeedBPS      float64 `json:"speed_bps,omitempty"`
	Status        string  `json:"status"`
}

type PendingApproval struct {
	TransferID string    `json:"transfer_id"`
	DeviceID   string    `json:"device_id"`
	DeviceName string    `json:"device_name"`
	FileName   string    `json:"file_name"`
	FileCount  int       `json:"file_count"`
	TotalSize  int64     `json:"total_size"`
	CreatedAt  time.Time `json:"-"`
}

type batchApprovalState struct {
	done      chan struct{}
	accepted  bool
	createdAt time.Time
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

	approvalMu     sync.Mutex
	approvals      map[string]*PendingApproval
	batchDecisions map[string]*batchApprovalState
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
		approvals:      make(map[string]*PendingApproval),
		batchDecisions: make(map[string]*batchApprovalState),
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
	mux.HandleFunc("/api/open-link", s.handleOpenLink)
	mux.HandleFunc("/api/remote", s.handleRemoteControl)
	mux.HandleFunc("/api/screenshot", s.handleRemoteScreenshot)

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
	mux.HandleFunc("/local/approval", s.handleLocalApprovalPage)
	mux.HandleFunc("/local/bubble", s.handleLocalBubblePage)
	mux.HandleFunc("/local/api/device/permissions", s.handleLocalDevicePermissions)
	mux.HandleFunc("/local/api/send-screenshot", s.handleLocalSendScreenshot)
	mux.HandleFunc("/local/api/copy-text", s.handleLocalCopyText)
	mux.HandleFunc("/local/api/clear-clipboard", s.handleLocalClearClipboard)
	mux.HandleFunc("/local/api/open-file", s.handleLocalOpenFile)
	mux.HandleFunc("/local/api/locate-file", s.handleLocalLocateFile)
	mux.HandleFunc("/local/api/open-save-dir", s.handleLocalOpenSaveDir)
	mux.HandleFunc("/local/api/open-qr", s.handleLocalOpenQR)
	mux.HandleFunc("/local/api/open-bubble", s.handleLocalOpenBubble)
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

	clientIP := stripHostPort(r.RemoteAddr)
	// Clean up duplicate entries if the same phone reinstalled with a different legacy ID
	for existingID, existing := range c.TrustedDevices {
		if existingID != req.DeviceID && existing.DeviceType == req.DeviceType {
			if (clientIP != "" && existing.LastIP == clientIP) || (req.DeviceName != "" && existing.Name == req.DeviceName) {
				_ = s.cfg.RemoveDevice(existingID)
			}
		}
	}

	dev := config.TrustedDevice{
		ID:         req.DeviceID,
		Name:       req.DeviceName,
		DeviceType: req.DeviceType,
		Token:      c.PairToken,
		Trusted:    true,
		LastIP:     clientIP,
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

func (s *Server) requestManualApproval(transferID, batchID, devID, devName, fileName string, totalSize int64, batchCount int, batchTotalSize int64) bool {
	if batchCount <= 0 {
		batchCount = 1
	}
	key := transferID
	if batchID != "" {
		key = devID + ":" + batchID
	}

	s.approvalMu.Lock()
	// Clean expired batch decisions (>10m old)
	now := time.Now()
	for k, v := range s.batchDecisions {
		if now.Sub(v.createdAt) > 10*time.Minute {
			delete(s.batchDecisions, k)
		}
	}

	if existing, ok := s.batchDecisions[key]; ok {
		s.approvalMu.Unlock()
		select {
		case <-existing.done:
			return existing.accepted
		case <-time.After(65 * time.Second):
			return false
		}
	}

	st := &batchApprovalState{
		done:      make(chan struct{}),
		createdAt: now,
	}
	s.batchDecisions[key] = st

	displayName := fileName
	displaySize := totalSize
	if batchCount > 1 {
		displayName = fmt.Sprintf("%s (+%d more files)", fileName, batchCount-1)
		if batchTotalSize > 0 {
			displaySize = batchTotalSize
		}
	}

	alreadyOpen := len(s.approvals) > 0
	s.approvals[key] = &PendingApproval{
		TransferID: key,
		DeviceID:   devID,
		DeviceName: devName,
		FileName:   displayName,
		FileCount:  batchCount,
		TotalSize:  displaySize,
		CreatedAt:  now,
	}
	s.approvalMu.Unlock()

	if batchCount > 1 {
		platform.ShowNotification("Incoming Transfer Request",
			fmt.Sprintf("%s wants to send %d files (%s). Click Accept All or Decline in the QuickDrop popup.", devName, batchCount, formatBytes(displaySize)))
	} else {
		platform.ShowNotification("Incoming Transfer Request",
			fmt.Sprintf("%s wants to send %s (%s). Click Accept or Decline in the QuickDrop popup.", devName, fileName, formatBytes(displaySize)))
	}
	if !alreadyOpen {
		_ = platform.OpenCompactPopup(fmt.Sprintf("http://127.0.0.1:%d/local/approval", s.cfg.Get().Port), 440, 390)
	}

	select {
	case <-st.done:
		return st.accepted
	case <-time.After(65 * time.Second):
		s.approvalMu.Lock()
		delete(s.approvals, key)
		select {
		case <-st.done:
		default:
			st.accepted = false
			close(st.done)
		}
		s.approvalMu.Unlock()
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
	linkOpened := false
	trimmedText := strings.TrimSpace(req.Text)
	if c.AutoOpenLinks && !strings.ContainsAny(trimmedText, " \t\r\n") && (strings.HasPrefix(trimmedText, "http://") || strings.HasPrefix(trimmedText, "https://")) {
		if err := platform.OpenURL(trimmedText); err == nil {
			linkOpened = true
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

	writeJSON(w, http.StatusOK, map[string]any{"status": "received", "auto_copied": copied, "link_opened": linkOpened})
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
		TransferID     string `json:"transfer_id"`
		FileName       string `json:"file_name"`
		RelPath        string `json:"rel_path"`
		IsFolder       bool   `json:"is_folder"`
		TotalSize      int64  `json:"total_size"`
		ExpectedHash   string `json:"expected_hash"`
		BatchID        string `json:"batch_id"`
		BatchCount     int    `json:"batch_count"`
		BatchTotalSize int64  `json:"batch_total_size"`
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
		accepted := s.requestManualApproval(req.TransferID, req.BatchID, devID, fromName, req.FileName, req.TotalSize, req.BatchCount, req.BatchTotalSize)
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
	_, _ = w.Write(brand.FaviconICO)
}

func (s *Server) handleLogoPNG(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	_, _ = w.Write(brand.LogoPNG)
}

func (s *Server) handleLocalQRPage(w http.ResponseWriter, r *http.Request) {
	c := s.cfg.Get()
	ips := GetLocalIPs()
	ipDisplay := "No network"
	if len(ips) > 0 {
		ipDisplay = fmt.Sprintf("%s:%d", ips[0], c.Port)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprintf(w, `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<title>Pair — QuickDrop LAN</title>
<link rel="icon" type="image/png" href="/local/logo.png">
<link rel="shortcut icon" href="/favicon.ico">
<style>
  :root {
    color-scheme: light;
    --bg: #F5F7FB; --surface: #FFFFFF; --surface-2: #EEF2F8;
    --border: #E2E8F0; --text: #0F172A; --muted: #64748B; --accent: #4F46E5; --success: #10B981;
  }
  html.dark {
    color-scheme: dark;
    --bg: #0B0F1A; --surface: #131A2B; --surface-2: #1B253B;
    --border: #23304A; --text: #F8FAFC; --muted: #94A3B8; --accent: #818CF8; --success: #34D399;
  }
  * { box-sizing: border-box; -webkit-user-select: none; user-select: none; }
  input, textarea, select, .meta, .tr-name, .clip-text { -webkit-user-select: text; user-select: text; }
  body {
    margin: 0; font-family: 'Segoe UI Variable', 'Segoe UI', system-ui, sans-serif;
    background: var(--bg); color: var(--text);
    min-height: 100vh; display: flex; align-items: center; justify-content: center;
    padding: 12px; text-align: center; overflow: hidden;
  }
  .card {
    width: 100%%; max-width: 288px; background: var(--surface);
    border: 1px solid var(--border); border-radius: 18px; padding: 14px;
    box-shadow: 0 10px 28px rgba(0, 0, 0, 0.16);
  }
  h2 { margin: 0 0 10px; font-size: 14.5px; font-weight: 700; color: var(--text); }
  .qr-box {
    background: #FFFFFF; padding: 8px; border-radius: 12px; display: inline-block;
    margin-bottom: 10px; border: 1px solid rgba(15, 23, 42, 0.12);
  }
  .qr-box img { display: block; width: 192px; height: 192px; }
  .meta {
    background: var(--surface-2); border: 1px solid var(--border); border-radius: 10px;
    padding: 8px 10px; font-size: 11.5px; color: var(--text); text-align: left;
    line-height: 1.55; word-break: break-all;
  }
  .meta strong { color: var(--accent); }
  .state-box { display: none; padding: 48px 10px; }
  .spinner {
    width: 38px; height: 38px; border: 4px solid var(--border);
    border-top-color: var(--accent); border-radius: 50%%; margin: 0 auto 12px;
    animation: spin 0.8s linear infinite;
  }
  @keyframes spin { to { transform: rotate(360deg); } }
  .check {
    width: 48px; height: 48px; border-radius: 50%%; background: var(--success);
    color: #FFFFFF; font-size: 24px; display: flex; align-items: center;
    justify-content: center; margin: 0 auto 12px;
  }
</style>
</head>
<body>
  <div class="card">
    <div id="qrView">
      <h2>Pair with %s</h2>
      <div class="qr-box"><img src="/local/qr.png?t=%d" alt="Pairing QR Code"></div>
      <div class="meta">
        <div><strong>IP:</strong> %s</div>
        <div><strong>Code:</strong> %s</div>
      </div>
    </div>
    <div id="connectingView" class="state-box">
      <div class="spinner"></div>
      <h2>Connecting...</h2>
    </div>
    <div id="connectedView" class="state-box">
      <div class="check">&#10003;</div>
      <h2 id="connectedTitle">Connected!</h2>
    </div>
  </div>
<script>
try { window.resizeTo(320, 415); } catch {}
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
    setTimeout(() => { window.close(); }, 1300);
  }, 550);
}
try {
  const ws = new WebSocket('ws://' + location.host + '/ws');
  ws.onmessage = (ev) => {
    try {
      const msg = JSON.parse(ev.data);
      if (msg.type === 'paired') showConnected(msg.device_name);
    } catch {}
  };
} catch {}
</script>
</body>
</html>`, c.DeviceName, time.Now().Unix(), ipDisplay, c.PairToken)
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
		DeviceName           string `json:"device_name"`
		SaveDir              string `json:"save_dir"`
		StartWithWindows     bool   `json:"start_with_windows"`
		ContextMenu          bool   `json:"context_menu"`
		GlobalAutoAccept     bool   `json:"global_auto_accept"`
		AutoCopyText         bool   `json:"auto_copy_text"`
		AutoOpenLinks        bool   `json:"auto_open_links"`
		SaveClipboardHistory bool   `json:"save_clipboard_history"`
		AllowRemoteControl   bool   `json:"allow_remote_control"`
		AllowScreenshot      bool   `json:"allow_screenshot"`
		FloatingBubble       bool   `json:"floating_bubble"`
		AutoOrganize         bool   `json:"auto_organize"`
		KeepAwake            bool   `json:"keep_awake"`
		SoundEnabled         bool   `json:"sound_enabled"`
		DuplicatePolicy      string `json:"duplicate_policy"`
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
		cfg.AutoOpenLinks = req.AutoOpenLinks
		cfg.SaveClipboardHistory = req.SaveClipboardHistory
		cfg.AllowRemoteControl = req.AllowRemoteControl
		cfg.AllowScreenshot = req.AllowScreenshot
		cfg.FloatingBubble = req.FloatingBubble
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
		TransferID  string `json:"transfer_id"`
		Accept      bool   `json:"accept"`
		TrustDevice bool   `json:"trust_device"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid request."})
		return
	}
	s.approvalMu.Lock()
	pa, ok := s.approvals[req.TransferID]
	if ok {
		delete(s.approvals, req.TransferID)
	}
	st, stOk := s.batchDecisions[req.TransferID]
	if stOk {
		select {
		case <-st.done:
		default:
			st.accepted = req.Accept
			close(st.done)
		}
	}
	s.approvalMu.Unlock()
	if ok && req.Accept && req.TrustDevice && pa.DeviceID != "" {
		_ = s.cfg.SetDeviceTrusted(pa.DeviceID, true)
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleLocalApprovalPage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte(approvalHTML))
}

func (s *Server) handleLocalOpenFile(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Path string `json:"path"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.Path) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "File path is required."})
		return
	}
	if _, err := os.Stat(req.Path); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "File not found on disk (it may have been moved or deleted)."})
		return
	}
	if err := platform.OpenFile(req.Path); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "opened"})
}

func (s *Server) handleLocalLocateFile(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Path string `json:"path"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.Path) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "File path is required."})
		return
	}
	if _, err := os.Stat(req.Path); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "File not found on disk."})
		return
	}
	if err := platform.LocateFile(req.Path); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "located"})
}

func (s *Server) handleLocalOpenSaveDir(w http.ResponseWriter, r *http.Request) {
	_ = platform.OpenFolder(s.cfg.Get().SaveDir)
	writeJSON(w, http.StatusOK, map[string]string{"status": "opened"})
}

func (s *Server) handleLocalOpenQR(w http.ResponseWriter, r *http.Request) {
	port := s.cfg.Get().Port
	_ = platform.OpenCompactPopup(fmt.Sprintf("http://127.0.0.1:%d/local/qr", port), 320, 410)
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleLocalOpenBubble(w http.ResponseWriter, r *http.Request) {
	port := s.cfg.Get().Port
	_ = platform.OpenCompactPopup(fmt.Sprintf("http://127.0.0.1:%d/local/bubble", port), 170, 190)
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
	_ = platform.OpenCompactPopup(targetURL, 880, 560)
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
	http.Redirect(w, r, "/local/send#settings", http.StatusFound)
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
		sent, lastErr := s.SendBatchToDevice(devID, paths)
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


func (s *Server) handleOpenLink(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "Method not allowed."})
		return
	}
	devID, ok, _ := s.authorize(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Device not paired."})
		return
	}
	var req struct {
		URL string `json:"url"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.URL) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Valid URL is required."})
		return
	}
	c := s.cfg.Get()
	if !c.AutoOpenLinks {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Auto-Open Links is disabled in QuickDrop PC Settings."})
		return
	}
	if err := platform.OpenURL(req.URL); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	fromName := devID
	if d, exists := c.TrustedDevices[devID]; exists {
		fromName = d.Name
	}
	platform.ShowNotification("Link Opened", fmt.Sprintf("Opened link from %s", fromName))
	writeJSON(w, http.StatusOK, map[string]string{"status": "opened"})
}

func (s *Server) handleRemoteControl(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "Method not allowed."})
		return
	}
	devID, ok, _ := s.authorize(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Device not paired."})
		return
	}
	c := s.cfg.Get()
	dev, exists := c.TrustedDevices[devID]
	if !c.AllowRemoteControl || !exists || !dev.RemoteAllowed {
		writeJSON(w, http.StatusForbidden, map[string]string{
			"error": "PC Remote Control is not allowed for this device. Enable 'PC Remote Control' in Settings and 'Allow Remote' for this phone under PC Devices.",
		})
		return
	}
	var req struct {
		Action string `json:"action"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Action == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Remote action is required."})
		return
	}
	if err := platform.SendMediaKey(req.Action); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "executed", "action": req.Action})
}

func (s *Server) handleRemoteScreenshot(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "Method not allowed."})
		return
	}
	devID, ok, _ := s.authorize(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Device not paired."})
		return
	}
	c := s.cfg.Get()
	dev, exists := c.TrustedDevices[devID]
	if !c.AllowScreenshot || !exists || !dev.ScreenshotAllowed {
		writeJSON(w, http.StatusForbidden, map[string]string{
			"error": "PC Screenshot permission is disabled for this device. Enable 'Allow Screenshot' for this phone under PC Devices.",
		})
		return
	}
	pngBytes, err := platform.CaptureScreenshotPNG()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(pngBytes)
}

func (s *Server) handleLocalDevicePermissions(w http.ResponseWriter, r *http.Request) {
	var req struct {
		DeviceID          string `json:"device_id"`
		Trusted           bool   `json:"trusted"`
		RemoteAllowed     bool   `json:"remote_allowed"`
		ScreenshotAllowed bool   `json:"screenshot_allowed"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.DeviceID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid permission payload."})
		return
	}
	_ = s.cfg.SetDevicePermissions(req.DeviceID, req.Trusted, req.RemoteAllowed, req.ScreenshotAllowed)
	writeJSON(w, http.StatusOK, map[string]string{"status": "updated"})
}

func (s *Server) handleLocalSendScreenshot(w http.ResponseWriter, r *http.Request) {
	var req struct {
		DeviceID string `json:"device_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.DeviceID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Target device is required."})
		return
	}
	pngBytes, err := platform.CaptureScreenshotPNG()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	if err := s.SendClipboardImageToDevice(req.DeviceID, pngBytes); err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "sent"})
}

func (s *Server) handleLocalCopyText(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Text string `json:"text"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Text == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Text is required."})
		return
	}
	if err := platform.WriteClipboard(req.Text); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "copied"})
}

func (s *Server) handleLocalClearClipboard(w http.ResponseWriter, r *http.Request) {
	s.clipMu.Lock()
	s.clipHistory = nil
	s.clipMu.Unlock()
	writeJSON(w, http.StatusOK, map[string]string{"status": "cleared"})
}

func (s *Server) handleLocalBubblePage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte(bubbleHTML))
}

const sendHTML = `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<title>QuickDrop LAN</title>
<link rel="icon" type="image/png" href="/local/logo.png">
<link rel="shortcut icon" href="/favicon.ico">
<style>
  :root {
    color-scheme: light;
    --bg: #F5F7FB; --surface: #FFFFFF; --surface-2: #EEF2F8; --border: #E2E8F0;
    --text: #0F172A; --muted: #64748B; --accent: #4F46E5; --accent-hover: #4338CA;
    --accent-soft: #E0E7FF; --accent-text: #3730A3; --success: #10B981;
    --success-soft: rgba(16, 185, 129, 0.14); --danger: #EF4444;
    --danger-soft: rgba(239, 68, 68, 0.12); --shadow: 0 2px 10px rgba(15, 23, 42, 0.05);
  }
  html.dark {
    color-scheme: dark;
    --bg: #0B0F1A; --surface: #131A2B; --surface-2: #1B253B; --border: #23304A;
    --text: #F8FAFC; --muted: #94A3B8; --accent: #6366F1; --accent-hover: #4F46E5;
    --accent-soft: rgba(129, 140, 248, 0.16); --accent-text: #C7D2FE; --success: #34D399;
    --success-soft: rgba(52, 211, 153, 0.15); --danger: #F87171;
    --danger-soft: rgba(248, 113, 113, 0.14); --shadow: 0 6px 20px rgba(0, 0, 0, 0.35);
  }
  * { box-sizing: border-box; }
  body {
    margin: 0; font-family: 'Segoe UI Variable', 'Segoe UI', system-ui, -apple-system, sans-serif;
    background: var(--bg); color: var(--text); height: 100vh; display: flex; flex-direction: column; overflow: hidden;
  }
  .topbar {
    display: flex; align-items: center; justify-content: space-between;
    padding: 10px 16px; background: var(--surface); border-bottom: 1px solid var(--border); gap: 10px; flex-shrink: 0;
  }
  .nav-pills {
    display: flex; gap: 4px; background: var(--surface-2); padding: 4px;
    border-radius: 12px; border: 1px solid var(--border);
  }
  .nav-btn {
    border: none; background: transparent; color: var(--muted); font-family: inherit;
    font-size: 12.5px; font-weight: 600; padding: 7px 13px; border-radius: 9px;
    cursor: pointer; transition: all 0.2s cubic-bezier(0.2, 0.8, 0.2, 1);
  }
  .nav-btn:hover { color: var(--text); }
  .nav-btn.active { background: var(--accent); color: #fff; box-shadow: 0 2px 8px rgba(79,70,229,0.28); }
  html.dark .nav-btn.active { color: #FFFFFF; }
  .top-actions { display: flex; align-items: center; gap: 7px; }
  .pill-action {
    background: var(--surface-2); border: 1px solid var(--border); color: var(--text);
    border-radius: 10px; padding: 7px 11px; font-size: 12px; font-weight: 600; cursor: pointer;
  }
  .pill-action:hover { border-color: var(--accent); color: var(--accent); }
  .main { flex: 1; overflow: hidden; padding: 14px 16px; display: flex; flex-direction: column; min-height: 0; }
  .tab-view { display: none; height: 100%; min-height: 0; }
  .tab-view.active { display: flex; flex-direction: column; animation: fadeIn 0.18s ease-out; }
  @keyframes fadeIn { from { opacity: 0; transform: translateY(4px); } to { opacity: 1; transform: translateY(0); } }
  .send-grid { display: grid; grid-template-columns: 320px 1fr; gap: 14px; height: 100%; min-height: 0; }
  .col { display: flex; flex-direction: column; gap: 14px; min-height: 0; }
  .card { background: var(--surface); border: 1px solid var(--border); border-radius: 16px; padding: 15px; box-shadow: var(--shadow); }
  .card-head { display: flex; justify-content: space-between; align-items: center; margin-bottom: 10px; }
  .card-title { font-size: 11.5px; font-weight: 800; letter-spacing: 0.06em; text-transform: uppercase; color: var(--muted); }
  select, input[type=text], textarea {
    width: 100%; background: var(--surface-2); border: 1px solid var(--border); color: var(--text);
    border-radius: 10px; padding: 9px 12px; font-family: inherit; font-size: 13px; outline: none;
  }
  select:focus, input[type=text]:focus, textarea:focus { border-color: var(--accent); }
  select option { background: var(--surface); color: var(--text); }
  h1, h2, h3, strong, label { color: var(--text); }
  input::placeholder, textarea::placeholder { color: var(--muted); opacity: 0.85; }
  .btn {
    background: var(--accent); color: #fff; border: none; border-radius: 10px;
    padding: 9px 14px; font-family: inherit; font-size: 12.5px; font-weight: 700; cursor: pointer;
  }
  html.dark .btn { color: #FFFFFF; }
  .btn:hover { background: var(--accent-hover); }
  .btn.secondary { background: var(--surface-2); color: var(--text); border: 1px solid var(--border); }
  .btn.secondary:hover { border-color: var(--accent); }
  .btn.sm { padding: 6px 10px; font-size: 12px; border-radius: 8px; }
  .btn.danger { background: var(--danger-soft); color: var(--danger); }
  .btn.danger:hover { background: var(--danger); color: #fff; }
  .btn-row { display: flex; gap: 8px; margin-top: 10px; }
  .dropzone {
    border: 2px dashed var(--border); border-radius: 14px; padding: 22px 14px; text-align: center;
    background: var(--surface-2); cursor: pointer; transition: all 0.18s;
  }
  .dropzone:hover, .dropzone.over { border-color: var(--accent); background: var(--accent-soft); }
  .dropzone strong { display: block; font-size: 14px; margin-bottom: 4px; }
  .dropzone span { font-size: 12px; color: var(--muted); }
  .file-list { margin-top: 10px; max-height: 110px; overflow-y: auto; display: flex; flex-direction: column; gap: 5px; }
  .file-chip { display: flex; justify-content: space-between; align-items: center; padding: 6px 10px; border-radius: 9px; background: var(--surface-2); font-size: 12.5px; }
  .progress-wrap { margin-top: 10px; display: none; }
  .bar-bg { height: 7px; border-radius: 99px; background: var(--surface-2); overflow: hidden; }
  .bar-fill { height: 100%; width: 0%; background: linear-gradient(90deg, var(--accent), #06B6D4); border-radius: 99px; transition: width 0.16s linear; }
  .progress-meta { display: flex; justify-content: space-between; font-size: 12px; color: var(--muted); margin-top: 5px; font-weight: 600; }
  .tr-controls { display: flex; align-items: center; justify-content: space-between; gap: 12px; margin-bottom: 10px; flex-shrink: 0; }
  .seg-group { display: inline-flex; background: var(--surface); border: 1px solid var(--border); padding: 3px; border-radius: 11px; gap: 3px; }
  .seg-btn { border: none; background: transparent; color: var(--muted); font-size: 12.5px; font-weight: 700; padding: 6px 14px; border-radius: 8px; cursor: pointer; }
  .seg-btn.active { background: var(--accent); color: #fff; }
  html.dark .seg-btn.active { color: #FFFFFF; }
  .filter-bar { display: flex; gap: 6px; overflow-x: auto; padding-bottom: 4px; margin-bottom: 10px; flex-shrink: 0; }
  .chip { border: 1px solid var(--border); background: var(--surface); color: var(--muted); border-radius: 99px; padding: 5px 12px; font-size: 12px; font-weight: 600; cursor: pointer; white-space: nowrap; }
  .chip.active { background: var(--accent-soft); border-color: var(--accent); color: var(--accent-text); }
  .scroll-list { flex: 1; overflow-y: auto; display: flex; flex-direction: column; gap: 9px; padding-right: 4px; }
  .tr-card { background: var(--surface); border: 1px solid var(--border); border-radius: 14px; padding: 12px 14px; display: flex; align-items: center; gap: 12px; }
  .type-badge { width: 42px; height: 42px; border-radius: 12px; display: flex; align-items: center; justify-content: center; font-size: 11px; font-weight: 800; flex-shrink: 0; }
  .tr-info { flex: 1; min-width: 0; }
  .tr-name { font-size: 13.5px; font-weight: 700; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
  .tr-meta { font-size: 12px; color: var(--muted); margin-top: 2px; }
  .tr-actions { display: flex; gap: 6px; flex-shrink: 0; }
  .scroll-page { flex: 1; overflow-y: auto; padding-right: 4px; display: flex; flex-direction: column; gap: 12px; }
  .setting-row { display: flex; justify-content: space-between; align-items: center; padding: 10px 0; border-bottom: 1px solid var(--border); gap: 14px; font-size: 13px; }
  .setting-row:last-child { border-bottom: none; }
  .setting-sub { font-size: 11.5px; color: var(--muted); margin-top: 2px; }
  .perm-grid { display: flex; flex-wrap: wrap; gap: 12px; align-items: center; margin-top: 8px; }
  .perm-item { display: inline-flex; align-items: center; gap: 6px; font-size: 12px; color: var(--muted); font-weight: 600; }
  .switch { position: relative; display: inline-block; width: 40px; height: 22px; flex-shrink: 0; }
  .switch input { opacity: 0; width: 0; height: 0; }
  .slider { position: absolute; cursor: pointer; inset: 0; background: var(--border); border-radius: 99px; transition: 0.2s; }
  .slider:before { position: absolute; content: ""; height: 16px; width: 16px; left: 3px; bottom: 3px; background: #fff; border-radius: 50%; transition: 0.2s; }
  input:checked + .slider { background: var(--accent); }
  input:checked + .slider:before { transform: translateX(18px); }
  .status-pill { display: inline-flex; align-items: center; gap: 5px; padding: 3px 9px; border-radius: 99px; font-size: 11.5px; font-weight: 700; }
  .status-pill.on { background: var(--success-soft); color: var(--success); }
  .status-pill.off { background: var(--surface-2); color: var(--muted); }
  .dot { width: 7px; height: 7px; border-radius: 50%; background: currentColor; }
  .empty-state { text-align: center; padding: 48px 20px; color: var(--muted); font-size: 13.5px; }
  .modal-backdrop { position: fixed; inset: 0; background: rgba(15, 23, 42, 0.52); backdrop-filter: blur(4px); display: none; align-items: center; justify-content: center; z-index: 999; }
  .modal-backdrop.show { display: flex; }
  .modal { background: var(--surface); border: 1px solid var(--border); border-radius: 18px; width: 390px; max-width: 92vw; padding: 20px; box-shadow: 0 20px 45px rgba(0,0,0,0.35); text-align: center; }
  .modal h3 { margin: 0 0 8px; font-size: 16px; }
  .modal p { margin: 0 0 16px; font-size: 13px; color: var(--muted); line-height: 1.5; white-space: pre-wrap; word-break: break-word; }
  .modal img { max-width: 100%; max-height: 160px; border-radius: 10px; margin-bottom: 14px; border: 1px solid var(--border); }
  .modal-actions { display: flex; justify-content: center; gap: 10px; }
  .modal-actions .btn { min-width: 96px; }
</style>
</head>
<body>
  <div class="topbar">
    <div class="nav-pills">
      <button class="nav-btn active" id="nav-send" onclick="switchTab('send')">Send</button>
      <button class="nav-btn" id="nav-transfers" onclick="switchTab('transfers')">Transfers</button>
      <button class="nav-btn" id="nav-clipboard" onclick="switchTab('clipboard')">Clipboard</button>
      <button class="nav-btn" id="nav-devices" onclick="switchTab('devices')">Devices</button>
      <button class="nav-btn" id="nav-settings" onclick="switchTab('settings')">Settings</button>
    </div>
    <div class="top-actions">
      <button class="pill-action" onclick="fetch('/local/api/open-bubble',{method:'POST'})">Drop Bubble</button>
      <button class="pill-action" onclick="openSaveDir()">Folder</button>
      <button class="pill-action" onclick="fetch('/local/api/open-qr',{method:'POST'})">Show QR</button>
    </div>
  </div>

  <div class="main">
    <!-- SEND TAB -->
    <div id="tab-send" class="tab-view active">
      <div class="send-grid">
        <div class="col">
          <div class="card">
            <div class="card-head">
              <span class="card-title">Target Device</span>
              <button class="btn secondary sm" onclick="loadState()">Refresh</button>
            </div>
            <select id="device"></select>
            <div class="btn-row">
              <button class="btn" style="flex:1" onclick="previewAndSendClipboard()">Send Clipboard</button>
              <button class="btn secondary" style="flex:1" onclick="sendScreenshot()">PC Screenshot</button>
            </div>
          </div>

          <div class="card" style="flex:1; display:flex; flex-direction:column;">
            <div class="card-head"><span class="card-title">Quick Text / Instant Link</span></div>
            <textarea id="text" style="flex:1; resize:none;" placeholder="Type text or paste an https:// link to auto-copy or open on your phone..."></textarea>
            <div class="btn-row">
              <button class="btn" style="flex:1" onclick="sendText()">Send Text / Link</button>
            </div>
          </div>
        </div>

        <div class="col">
          <div class="card" style="flex:1; display:flex; flex-direction:column;">
            <div class="card-head">
              <span class="card-title">Send Multiple Files</span>
              <span id="fileCount" style="font-size:12px; font-weight:700; color:var(--accent);">0 selected</span>
            </div>
            <div id="dropzone" class="dropzone" onclick="document.getElementById('fileInput').click()">
              <strong>Drop files here or click to browse</strong>
              <span>Photos, videos, ZIPs, documents, APKs & Windows programs</span>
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
            <div class="card-head"><span class="card-title">Folder / Direct File Path</span></div>
            <div style="display:flex; gap:8px;">
              <input id="path" type="text" placeholder="C:\Users\...\Folder or File path">
              <button class="btn" style="white-space:nowrap;" onclick="sendPath()">Send Path</button>
            </div>
          </div>
        </div>
      </div>
    </div>

    <!-- TRANSFERS TAB -->
    <div id="tab-transfers" class="tab-view">
      <div class="tr-controls">
        <div class="seg-group">
          <button class="seg-btn active" id="dir-receive" onclick="setTrDir('receive')">Received (<span id="cnt-recv">0</span>)</button>
          <button class="seg-btn" id="dir-send" onclick="setTrDir('send')">Sent (<span id="cnt-sent">0</span>)</button>
        </div>
        <button class="btn secondary sm" onclick="loadState()">Refresh</button>
      </div>
      <div class="filter-bar" id="catBar">
        <button class="chip active" data-cat="all" onclick="setCat('all')">All</button>
        <button class="chip" data-cat="photos" onclick="setCat('photos')">Photos</button>
        <button class="chip" data-cat="videos" onclick="setCat('videos')">Videos</button>
        <button class="chip" data-cat="documents" onclick="setCat('documents')">Documents</button>
        <button class="chip" data-cat="programs" onclick="setCat('programs')">Programs</button>
        <button class="chip" data-cat="archives" onclick="setCat('archives')">Archives</button>
        <button class="chip" data-cat="audio" onclick="setCat('audio')">Audio</button>
        <button class="chip" data-cat="folders" onclick="setCat('folders')">Folders</button>
      </div>
      <div id="trList" class="scroll-list"></div>
    </div>

    <!-- CLIPBOARD VAULT TAB -->
    <div id="tab-clipboard" class="tab-view">
      <div class="tr-controls">
        <span class="card-title">Clipboard History Vault (Last 30 Items)</span>
        <button class="btn danger sm" onclick="clearClipboardHistory()">Clear History</button>
      </div>
      <div id="clipList" class="scroll-list"></div>
    </div>

    <!-- DEVICES & PERMISSIONS TAB -->
    <div id="tab-devices" class="tab-view">
      <div class="scroll-page">
        <div class="card">
          <div class="card-head">
            <span class="card-title">Paired Devices & Per-Device Permissions</span>
            <button class="btn sm" onclick="fetch('/local/api/open-qr',{method:'POST'})">+ Pair New Device</button>
          </div>
          <div id="devicesList"></div>
        </div>
      </div>
    </div>

    <!-- SETTINGS TAB -->
    <div id="tab-settings" class="tab-view">
      <div class="scroll-page">
        <div class="card">
          <div class="card-head"><span class="card-title">Device Identity & Storage</span></div>
          <div class="setting-row">
            <div><strong>PC Display Name</strong><div class="setting-sub">Shown to paired phones when connecting or sending files</div></div>
            <input id="s_device_name" type="text" style="width:250px;">
          </div>
          <div class="setting-row">
            <div><strong>Save Folder</strong><div class="setting-sub">Auto-creates Photos, Videos, Documents, Programs & Folders</div></div>
            <input id="s_save_dir" type="text" style="width:250px;">
          </div>
          <div class="setting-row">
            <div><strong>Duplicate File Policy</strong><div class="setting-sub">How to handle incoming files with the same name</div></div>
            <select id="s_duplicate_policy" style="width:250px;">
              <option value="auto_rename">Auto-Rename (e.g. file (1).pdf)</option>
              <option value="overwrite">Overwrite Existing</option>
              <option value="skip">Skip Duplicate</option>
            </select>
          </div>
        </div>

        <div class="card">
          <div class="card-head"><span class="card-title">Features, Permissions & Automation</span></div>
          <div class="setting-row">
            <div><strong>Global Auto-Accept (Trusted Devices)</strong><div class="setting-sub">Receive files without asking every time</div></div>
            <label class="switch"><input id="s_global_auto_accept" type="checkbox"><span class="slider"></span></label>
          </div>
          <div class="setting-row">
            <div><strong>Enable PC Remote Media & Volume Control</strong><div class="setting-sub">Also requires enabling 'Allow Remote' per device in Devices tab</div></div>
            <label class="switch"><input id="s_allow_remote_control" type="checkbox"><span class="slider"></span></label>
          </div>
          <div class="setting-row">
            <div><strong>Allow Remote PC Screenshot Capture</strong><div class="setting-sub">Also requires enabling 'Allow Screenshot' per device in Devices tab</div></div>
            <label class="switch"><input id="s_allow_screenshot" type="checkbox"><span class="slider"></span></label>
          </div>
          <div class="setting-row">
            <div><strong>Auto-Open Received Links</strong><div class="setting-sub">Automatically open incoming http/https URLs in browser</div></div>
            <label class="switch"><input id="s_auto_open_links" type="checkbox"><span class="slider"></span></label>
          </div>
          <div class="setting-row">
            <div><strong>Auto-Copy Received Clipboard</strong><div class="setting-sub">Copy incoming text & images straight to Windows clipboard</div></div>
            <label class="switch"><input id="s_auto_copy_text" type="checkbox"><span class="slider"></span></label>
          </div>
          <div class="setting-row">
            <div><strong>Save Clipboard History Vault</strong><div class="setting-sub">Keep last 30 received clipboard items for quick re-copy</div></div>
            <label class="switch"><input id="s_save_clipboard_history" type="checkbox"><span class="slider"></span></label>
          </div>
          <div class="setting-row">
            <div><strong>Launch Floating Drop Bubble on Startup</strong><div class="setting-sub">Show mini desktop drop target automatically</div></div>
            <label class="switch"><input id="s_floating_bubble" type="checkbox"><span class="slider"></span></label>
          </div>
          <div class="setting-row">
            <div><strong>Auto-Organize Files by Type</strong><div class="setting-sub">Routes PC installers to Programs & media by category</div></div>
            <label class="switch"><input id="s_auto_organize" type="checkbox"><span class="slider"></span></label>
          </div>
          <div class="setting-row">
            <div><strong>Start with Windows</strong><div class="setting-sub">Run silently in system tray at Windows startup</div></div>
            <label class="switch"><input id="s_start_with_windows" type="checkbox"><span class="slider"></span></label>
          </div>
          <div class="setting-row">
            <div><strong>Right-Click "Send via QuickDrop"</strong><div class="setting-sub">Show QuickDrop in Windows Explorer context menu</div></div>
            <label class="switch"><input id="s_context_menu" type="checkbox"><span class="slider"></span></label>
          </div>
          <div class="setting-row">
            <div><strong>Keep PC Awake During Transfers</strong><div class="setting-sub">Prevents sleep during large multi-GB transfers</div></div>
            <label class="switch"><input id="s_keep_awake" type="checkbox"><span class="slider"></span></label>
          </div>
          <div class="btn-row" style="margin-top:14px;">
            <button class="btn" onclick="saveSettings()">Save Settings</button>
            <button class="btn secondary" onclick="fixFirewall()">Fix Windows Firewall</button>
          </div>
        </div>
      </div>
    </div>
  </div>

  <div id="modalBg" class="modal-backdrop">
    <div class="modal">
      <h3 id="modalTitle">Notice</h3>
      <img id="modalImg" style="display:none;" alt="Preview">
      <p id="modalMsg"></p>
      <div id="modalActions" class="modal-actions"></div>
    </div>
  </div>

<script>
let selectedFiles = [];
let appState = { devices: [], transfers: [], clipboard: [], settings: {} };
let trDir = 'receive';
let trCat = 'all';
let liveSpeeds = {};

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

function switchTab(name) {
  ['send', 'transfers', 'clipboard', 'devices', 'settings'].forEach(t => {
    document.getElementById('tab-' + t).classList.toggle('active', t === name);
    document.getElementById('nav-' + t).classList.toggle('active', t === name);
  });
  if (name !== 'send') loadState();
}

function showPopup(title, message, options = {}) {
  return new Promise(resolve => {
    const bg = document.getElementById('modalBg');
    const img = document.getElementById('modalImg');
    document.getElementById('modalTitle').textContent = title;
    document.getElementById('modalMsg').textContent = message;
    if (options.imgUri) { img.src = options.imgUri; img.style.display = 'block'; }
    else { img.style.display = 'none'; }
    const actions = document.getElementById('modalActions');
    actions.innerHTML = '';
    if (options.confirm) {
      const cBtn = document.createElement('button');
      cBtn.className = 'btn secondary'; cBtn.textContent = 'Cancel';
      cBtn.onclick = () => { bg.classList.remove('show'); resolve(false); };
      const okBtn = document.createElement('button');
      okBtn.className = 'btn'; okBtn.textContent = options.confirmLabel || 'Confirm';
      okBtn.onclick = () => { bg.classList.remove('show'); resolve(true); };
      actions.appendChild(cBtn); actions.appendChild(okBtn);
    } else {
      const okBtn = document.createElement('button');
      okBtn.className = 'btn'; okBtn.textContent = 'OK';
      okBtn.onclick = () => { bg.classList.remove('show'); resolve(true); };
      actions.appendChild(okBtn);
    }
    bg.classList.add('show');
  });
}

function fmtBytes(b) {
  if (!b || b < 1024) return (b || 0) + ' B';
  if (b < 1048576) return (b / 1024).toFixed(1) + ' KB';
  if (b < 1073741824) return (b / 1048576).toFixed(1) + ' MB';
  return (b / 1073741824).toFixed(2) + ' GB';
}

function escapeHtml(s) {
  return String(s || '').replace(/&/g,'&amp;').replace(/</g,'&lt;').replace(/>/g,'&gt;').replace(/"/g,'&quot;');
}

function classifyFile(t) {
  if (t.is_folder) return { cat: 'folders', badge: 'DIR', bg: 'rgba(245,158,11,0.15)', fg: '#D97706' };
  const ext = (t.file_name.split('.').pop() || '').toLowerCase();
  if (['jpg','jpeg','png','webp','gif','heic','bmp','svg'].includes(ext))
    return { cat: 'photos', badge: 'IMG', bg: 'rgba(59,130,246,0.15)', fg: '#2563EB' };
  if (['mp4','mkv','mov','avi','webm','3gp','m4v'].includes(ext))
    return { cat: 'videos', badge: 'VID', bg: 'rgba(168,85,247,0.15)', fg: '#9333EA' };
  if (['mp3','wav','flac','m4a','ogg','aac'].includes(ext))
    return { cat: 'audio', badge: 'AUD', bg: 'rgba(236,72,153,0.15)', fg: '#DB2777' };
  if (['zip','rar','7z','tar','gz'].includes(ext))
    return { cat: 'archives', badge: 'ZIP', bg: 'rgba(245,158,11,0.15)', fg: '#B45309' };
  if (['exe','msi','msix','appx','bat','cmd','ps1','iso','dmg','deb','rpm','apk','xapk'].includes(ext))
    return { cat: 'programs', badge: ext.toUpperCase().slice(0,4), bg: 'rgba(16,185,129,0.15)', fg: '#059669' };
  if (['pdf','doc','docx','xls','xlsx','ppt','pptx','txt','csv','md','rtf'].includes(ext))
    return { cat: 'documents', badge: ext.toUpperCase().slice(0,4), bg: 'rgba(79,70,229,0.15)', fg: '#4F46E5' };
  return { cat: 'other', badge: (ext || 'FILE').toUpperCase().slice(0,4), bg: 'rgba(100,116,139,0.15)', fg: '#64748B' };
}

function setTrDir(dir) {
  trDir = dir;
  document.getElementById('dir-receive').classList.toggle('active', dir === 'receive');
  document.getElementById('dir-send').classList.toggle('active', dir === 'send');
  renderTransfers();
}
function setCat(cat) {
  trCat = cat;
  document.querySelectorAll('#catBar .chip').forEach(el => el.classList.toggle('active', el.dataset.cat === cat));
  renderTransfers();
}

function renderTransfers() {
  const all = appState.transfers || [];
  const recv = all.filter(t => t.direction !== 'send');
  const sent = all.filter(t => t.direction === 'send');
  document.getElementById('cnt-recv').textContent = recv.length;
  document.getElementById('cnt-sent').textContent = sent.length;
  let list = trDir === 'receive' ? recv : sent;
  if (trCat !== 'all') list = list.filter(t => classifyFile(t).cat === trCat);

  const box = document.getElementById('trList');
  if (!list.length) {
    box.innerHTML = '<div class="empty-state">No ' + (trDir === 'receive' ? 'received' : 'sent') + ' files match this filter yet.</div>';
    return;
  }
  box.innerHTML = list.map(t => {
    const m = classifyFile(t);
    const pct = t.total_size > 0 ? Math.min(100, Math.round((t.received_bytes / t.total_size) * 100)) : 100;
    const sp = liveSpeeds[t.id] ? (' • ' + (liveSpeeds[t.id] / 1048576).toFixed(1) + ' MB/s') : '';
    const statusTxt = t.status === 'completed' ? 'Completed' : (t.status === 'in_progress' ? pct + '%' + sp : t.status);
    const pathEnc = encodeURIComponent(t.final_path || '');
    const openBtn = (t.status === 'completed' && t.final_path)
      ? '<button class="btn secondary sm" onclick="openFile(decodeURIComponent(\'' + pathEnc + '\'))">Open</button>' : '';
    const locBtn = (t.status === 'completed' && t.direction !== 'send' && t.final_path)
      ? '<button class="btn sm" onclick="locateFile(decodeURIComponent(\'' + pathEnc + '\'))">Locate</button>' : '';
    const bar = t.status === 'in_progress'
      ? '<div class="bar-bg" style="margin-top:6px;"><div class="bar-fill" style="width:' + pct + '%"></div></div>' : '';
    return '<div class="tr-card">' +
      '<div class="type-badge" style="background:' + m.bg + ';color:' + m.fg + ';">' + m.badge + '</div>' +
      '<div class="tr-info"><div class="tr-name">' + escapeHtml(t.file_name) + '</div>' +
      '<div class="tr-meta">' + fmtBytes(t.total_size) + ' • ' + escapeHtml(t.device_name || 'Device') + ' • ' + statusTxt + '</div>' + bar + '</div>' +
      '<div class="tr-actions">' + locBtn + openBtn + '</div></div>';
  }).join('');
}

function renderClipboardVault() {
  const clips = appState.clipboard || [];
  const box = document.getElementById('clipList');
  if (!clips.length) {
    box.innerHTML = '<div class="empty-state">No clipboard history yet. Received texts and links will appear here.</div>';
    return;
  }
  box.innerHTML = clips.map((c, idx) => {
    const enc = encodeURIComponent(c.text || '');
    return '<div class="tr-card">' +
      '<div class="type-badge" style="background:var(--accent-soft);color:var(--accent);">TXT</div>' +
      '<div class="tr-info"><div class="tr-name">' + escapeHtml(c.text) + '</div>' +
      '<div class="tr-meta">From ' + escapeHtml(c.from_device) + ' • ' + escapeHtml(c.received_at) + '</div></div>' +
      '<div class="tr-actions">' +
        '<button class="btn secondary sm" onclick="copyClipText(decodeURIComponent(\'' + enc + '\'))">Copy</button>' +
        '<button class="btn sm" onclick="resendClipText(decodeURIComponent(\'' + enc + '\'))">Resend</button>' +
      '</div></div>';
  }).join('');
}

async function copyClipText(text) {
  await fetch('/local/api/copy-text', { method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify({text}) });
  showPopup('Copied', 'Item copied back to your PC clipboard.');
}
async function resendClipText(text) {
  const device_id = document.getElementById('device').value;
  if (!device_id) return showPopup('No Device Selected', 'Pair a device first.');
  const res = await fetch('/local/api/send-text', { method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify({device_id, text}) });
  if (res.ok) showPopup('Sent', 'Clipboard item resent to selected device.');
  else showPopup('Send Failed', 'Could not reach selected device.');
}
async function clearClipboardHistory() {
  await fetch('/local/api/clear-clipboard', { method:'POST' });
  loadState();
}

async function openFile(path) {
  const res = await fetch('/local/api/open-file', { method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify({path}) });
  if (!res.ok) { const e = await res.json().catch(()=>({})); showPopup('Cannot Open File', e.error || 'File could not be opened.'); }
}
async function locateFile(path) {
  const res = await fetch('/local/api/locate-file', { method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify({path}) });
  if (!res.ok) { const e = await res.json().catch(()=>({})); showPopup('Cannot Locate File', e.error || 'File not found on disk.'); }
}
async function openSaveDir() { await fetch('/local/api/open-save-dir', { method:'POST' }); }

let settingsHydrated = false;
async function loadState() {
  try {
    const res = await fetch('/local/api/state');
    appState = await res.json();

    const sel = document.getElementById('device');
    const prevVal = sel.value;
    if (!appState.devices || !appState.devices.length) {
      sel.innerHTML = '<option value="">No paired devices — click Show QR</option>';
    } else {
      sel.innerHTML = appState.devices.map(d =>
        '<option value="' + d.id + '">' + escapeHtml(d.name) + ' (' + (d.online ? 'Online' : 'Offline') + ')</option>'
      ).join('');
      if (prevVal && appState.devices.some(d => d.id === prevVal)) sel.value = prevVal;
    }

    const dBox = document.getElementById('devicesList');
    if (!appState.devices || !appState.devices.length) {
      dBox.innerHTML = '<div class="empty-state">No paired devices yet. Click "+ Pair New Device" to scan QR from your phone.</div>';
    } else {
      dBox.innerHTML = appState.devices.map(d =>
        '<div class="setting-row" style="flex-direction:column;align-items:stretch;">' +
          '<div style="display:flex;justify-content:space-between;align-items:center;">' +
            '<div><strong>' + escapeHtml(d.name) + '</strong> ' +
              '<span class="status-pill ' + (d.online ? 'on' : 'off') + '"><span class="dot"></span>' + (d.online ? 'Online' : 'Offline') + '</span>' +
              '<div class="setting-sub">' + escapeHtml(d.last_ip || 'Auto-detect via LAN') + '</div>' +
            '</div>' +
            '<button class="btn danger sm" onclick="removeDev(\'' + d.id + '\')">Remove</button>' +
          '</div>' +
          '<div class="perm-grid">' +
            '<span class="perm-item">Auto-Accept <label class="switch"><input type="checkbox" id="tr_' + d.id + '" ' + (d.trusted ? 'checked' : '') + ' onchange="saveDevPerms(\'' + d.id + '\')"><span class="slider"></span></label></span>' +
            '<span class="perm-item">Allow Remote <label class="switch"><input type="checkbox" id="rm_' + d.id + '" ' + (d.remote_allowed ? 'checked' : '') + ' onchange="saveDevPerms(\'' + d.id + '\')"><span class="slider"></span></label></span>' +
            '<span class="perm-item">Allow Screenshot <label class="switch"><input type="checkbox" id="sc_' + d.id + '" ' + (d.screenshot_allowed ? 'checked' : '') + ' onchange="saveDevPerms(\'' + d.id + '\')"><span class="slider"></span></label></span>' +
          '</div>' +
        '</div>'
      ).join('');
    }

    if (!settingsHydrated && appState.settings) {
      const s = appState.settings;
      if (document.activeElement !== document.getElementById('s_device_name')) document.getElementById('s_device_name').value = s.device_name || '';
      if (document.activeElement !== document.getElementById('s_save_dir')) document.getElementById('s_save_dir').value = s.save_dir || '';
      document.getElementById('s_duplicate_policy').value = s.duplicate_policy || 'auto_rename';
      document.getElementById('s_global_auto_accept').checked = !!s.global_auto_accept;
      document.getElementById('s_allow_remote_control').checked = !!s.allow_remote_control;
      document.getElementById('s_allow_screenshot').checked = !!s.allow_screenshot;
      document.getElementById('s_auto_open_links').checked = !!s.auto_open_links;
      document.getElementById('s_auto_copy_text').checked = !!s.auto_copy_text;
      document.getElementById('s_save_clipboard_history').checked = !!s.save_clipboard_history;
      document.getElementById('s_floating_bubble').checked = !!s.floating_bubble;
      document.getElementById('s_auto_organize').checked = !!s.auto_organize;
      document.getElementById('s_start_with_windows').checked = !!s.start_with_windows;
      document.getElementById('s_context_menu').checked = !!s.context_menu;
      document.getElementById('s_keep_awake').checked = !!s.keep_awake;
      settingsHydrated = true;
    }

    renderTransfers();
    renderClipboardVault();
  } catch (e) {}
}

async function saveDevPerms(id) {
  const trusted = document.getElementById('tr_' + id).checked;
  const remote_allowed = document.getElementById('rm_' + id).checked;
  const screenshot_allowed = document.getElementById('sc_' + id).checked;
  await fetch('/local/api/device/permissions', {
    method: 'POST', headers: {'Content-Type': 'application/json'},
    body: JSON.stringify({ device_id: id, trusted, remote_allowed, screenshot_allowed })
  });
}

function renderFiles() {
  const list = document.getElementById('fileList');
  document.getElementById('fileCount').textContent = selectedFiles.length + ' selected';
  list.innerHTML = selectedFiles.map(f =>
    '<div class="file-chip"><span>' + escapeHtml(f.name) + '</span><span style="color:var(--muted);">' + fmtBytes(f.size) + '</span></div>'
  ).join('');
}
function clearFiles() { selectedFiles = []; document.getElementById('fileInput').value = ''; renderFiles(); }

const dz = document.getElementById('dropzone');
dz.addEventListener('dragover', e => { e.preventDefault(); dz.classList.add('over'); });
dz.addEventListener('dragleave', () => dz.classList.remove('over'));
dz.addEventListener('drop', e => {
  e.preventDefault(); dz.classList.remove('over');
  if (e.dataTransfer.files.length) { selectedFiles = [...selectedFiles, ...Array.from(e.dataTransfer.files)]; renderFiles(); }
});
document.getElementById('fileInput').addEventListener('change', e => {
  selectedFiles = [...selectedFiles, ...Array.from(e.target.files)]; renderFiles();
});

async function sendSelectedFiles() {
  const device_id = document.getElementById('device').value;
  if (!device_id) return showPopup('No Device Selected', 'Please pair and select a target device first.');
  if (!selectedFiles.length) return showPopup('No Files Selected', 'Drop or browse one or more files to send.');
  const wrap = document.getElementById('progressWrap');
  const fill = document.getElementById('barFill');
  const label = document.getElementById('progLabel');
  const pct = document.getElementById('progPct');
  wrap.style.display = 'block'; fill.style.width = '5%';
  label.textContent = 'Sending ' + selectedFiles.length + ' file(s)...'; pct.textContent = '5%';

  const fd = new FormData();
  fd.append('device_id', device_id);
  selectedFiles.forEach(f => fd.append('files', f));
  const xhr = new XMLHttpRequest();
  xhr.open('POST', '/local/api/send-uploaded');
  xhr.upload.onprogress = e => { if (e.lengthComputable) { const p = Math.round((e.loaded/e.total)*100); fill.style.width = p+'%'; pct.textContent = p+'%'; } };
  xhr.onload = async () => {
    wrap.style.display = 'none';
    if (xhr.status >= 200 && xhr.status < 300) {
      clearFiles();
      await showPopup('Transfer Started', 'Your files are being sent! Track live speed in Transfers.');
      switchTab('transfers'); setTrDir('send');
    } else {
      let msg = 'Failed to send files.'; try { msg = JSON.parse(xhr.responseText).error || msg; } catch {}
      await showPopup('Send Failed', msg);
    }
  };
  xhr.onerror = async () => { wrap.style.display = 'none'; await showPopup('Transfer Error', 'Could not reach QuickDrop local service.'); };
  xhr.send(fd);
}

async function sendPath() {
  const device_id = document.getElementById('device').value;
  const path = document.getElementById('path').value.trim();
  if (!device_id) return showPopup('No Device Selected', 'Please pair and select a target device first.');
  if (!path) return showPopup('Missing Path', 'Enter a valid file or folder path on your PC.');
  const res = await fetch('/local/api/send-path', { method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify({device_id, path}) });
  if (res.ok) { await showPopup('Transfer Started', 'Sending path to target device.'); switchTab('transfers'); setTrDir('send'); }
  else { const err = await res.json().catch(() => ({})); await showPopup('Send Failed', err.error || 'Could not start transfer.'); }
}

async function sendText() {
  const device_id = document.getElementById('device').value;
  const text = document.getElementById('text').value.trim();
  if (!device_id) return showPopup('No Device Selected', 'Please pair and select a target device first.');
  if (!text) return showPopup('Empty Text', 'Type or paste some text or link to send.');
  const res = await fetch('/local/api/send-text', { method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify({device_id, text}) });
  if (res.ok) { document.getElementById('text').value = ''; await showPopup('Sent', 'Delivered to target device!'); }
  else { const err = await res.json().catch(() => ({})); await showPopup('Send Failed', err.error || 'Could not send text.'); }
}

async function sendScreenshot() {
  const device_id = document.getElementById('device').value;
  if (!device_id) return showPopup('No Device Selected', 'Please pair and select a target device first.');
  const res = await fetch('/local/api/send-screenshot', { method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify({device_id}) });
  if (res.ok) await showPopup('Screenshot Sent', 'Captured PC screen & sent to your phone!');
  else { const err = await res.json().catch(() => ({})); await showPopup('Screenshot Failed', err.error || 'Could not capture/send screenshot.'); }
}

async function previewAndSendClipboard() {
  const device_id = document.getElementById('device').value;
  if (!device_id) return showPopup('No Device Selected', 'Please pair and select a target device first.');
  const pr = await fetch('/local/api/clipboard-preview');
  const p = await pr.json();
  if (p.type === 'empty') return showPopup('Clipboard Empty', 'Copy text or an image on your PC first.');
  let ok = false;
  if (p.type === 'image') ok = await showPopup('Send Clipboard Image?', 'Send this copied image to the selected device?', { confirm: true, confirmLabel: 'Send Image', imgUri: p.data_uri });
  else ok = await showPopup('Send Clipboard Text?', p.text.length > 220 ? p.text.slice(0,220)+'...' : p.text, { confirm: true, confirmLabel: 'Send Text' });
  if (!ok) return;
  const res = await fetch('/local/api/send-clipboard', { method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify({device_id}) });
  if (res.ok) await showPopup('Clipboard Sent', 'Clipboard content sent & auto-copied on target device!');
  else { const err = await res.json().catch(() => ({})); await showPopup('Clipboard Send Failed', err.error || 'Could not send clipboard.'); }
}

async function saveSettings() {
  const payload = {
    device_name: document.getElementById('s_device_name').value.trim(),
    save_dir: document.getElementById('s_save_dir').value.trim(),
    duplicate_policy: document.getElementById('s_duplicate_policy').value,
    global_auto_accept: document.getElementById('s_global_auto_accept').checked,
    allow_remote_control: document.getElementById('s_allow_remote_control').checked,
    allow_screenshot: document.getElementById('s_allow_screenshot').checked,
    auto_open_links: document.getElementById('s_auto_open_links').checked,
    auto_copy_text: document.getElementById('s_auto_copy_text').checked,
    save_clipboard_history: document.getElementById('s_save_clipboard_history').checked,
    floating_bubble: document.getElementById('s_floating_bubble').checked,
    auto_organize: document.getElementById('s_auto_organize').checked,
    start_with_windows: document.getElementById('s_start_with_windows').checked,
    context_menu: document.getElementById('s_context_menu').checked,
    keep_awake: document.getElementById('s_keep_awake').checked,
  };
  const res = await fetch('/local/api/settings', { method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify(payload) });
  if (res.ok) await showPopup('Settings Saved', 'Your QuickDrop LAN settings have been updated.');
  else await showPopup('Save Failed', 'Could not save settings.');
}

async function fixFirewall() {
  await fetch('/local/api/fix-firewall', { method:'POST' });
  await showPopup('Windows Firewall', 'Firewall permission prompt opened.');
}
async function removeDev(id) {
  const ok = await showPopup('Remove Device?', 'This device will need to scan QR again to reconnect.', { confirm: true, confirmLabel: 'Remove' });
  if (!ok) return;
  await fetch('/local/api/device/remove', { method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify({device_id:id}) });
  loadState();
}

try {
  const ws = new WebSocket((location.protocol === 'https:' ? 'wss://' : 'ws://') + location.host + '/ws');
  ws.onmessage = ev => {
    try {
      const m = JSON.parse(ev.data);
      if (m.type === 'progress') {
        if (m.speed_bps) liveSpeeds[m.transfer_id] = m.speed_bps;
        const item = (appState.transfers || []).find(x => x.id === m.transfer_id);
        if (item) { item.received_bytes = m.received_bytes; item.status = m.status; renderTransfers(); }
        else loadState();
      } else if (m.type === 'paired' || m.type === 'clipboard') loadState();
    } catch {}
  };
} catch {}

const params = new URLSearchParams(window.location.search);
if (params.get('path')) document.getElementById('path').value = params.get('path');
const hash = (window.location.hash || '').replace('#', '');
if (['send', 'transfers', 'clipboard', 'devices', 'settings'].includes(hash)) switchTab(hash);
syncTheme();
loadState();
setInterval(loadState, 10000);
</script>
</body>
</html>`

const approvalHTML = `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<title>Incoming File — QuickDrop LAN</title>
<link rel="icon" type="image/png" href="/local/logo.png">
<link rel="shortcut icon" href="/favicon.ico">
<style>
  :root { color-scheme:light; --bg:#F5F7FB; --surface:#FFFFFF; --surface-2:#EEF2F8; --border:#E2E8F0; --text:#0F172A; --muted:#64748B; --accent:#4F46E5; --accent-soft:#E0E7FF; }
  html.dark { color-scheme:dark; --bg:#0B0F1A; --surface:#131A2B; --surface-2:#1B253B; --border:#23304A; --text:#F8FAFC; --muted:#94A3B8; --accent:#6366F1; --accent-soft:rgba(129,140,248,0.16); }
  * { box-sizing:border-box; }
  body { margin:0; font-family:'Segoe UI Variable','Segoe UI',system-ui,sans-serif; background:var(--bg); color:var(--text); height:100vh; display:flex; align-items:center; justify-content:center; padding:14px; }
  .card { background:var(--surface); border:1px solid var(--border); border-radius:20px; width:100%; padding:22px; box-shadow:0 12px 30px rgba(0,0,0,0.15); text-align:center; }
  .icon-box { width:54px; height:54px; border-radius:16px; background:var(--accent-soft); color:var(--accent); display:inline-flex; align-items:center; justify-content:center; font-size:24px; font-weight:800; margin-bottom:12px; }
  h2 { margin:0 0 6px; font-size:17px; }
  .sender { font-size:13px; color:var(--muted); margin-bottom:14px; }
  .file-box { background:var(--surface-2); border:1px solid var(--border); border-radius:12px; padding:12px; margin-bottom:14px; text-align:left; }
  .fname { font-size:13.5px; font-weight:700; word-break:break-word; }
  .fsize { font-size:12px; color:var(--muted); margin-top:3px; }
  .trust-row { display:flex; align-items:center; justify-content:center; gap:8px; font-size:12.5px; color:var(--muted); margin-bottom:16px; cursor:pointer; }
  .actions { display:flex; gap:10px; }
  .btn { flex:1; border:none; border-radius:11px; padding:10px 14px; font-family:inherit; font-size:13.5px; font-weight:700; cursor:pointer; }
  .btn.accept { background:var(--accent); color:#fff; }
  html.dark .btn.accept { color: #FFFFFF; }
  .btn.decline { background:var(--surface-2); color:var(--text); border:1px solid var(--border); }
</style>
</head>
<body>
  <div class="card">
    <div class="icon-box">&#8595;</div>
    <h2>Incoming Transfer</h2>
    <div class="sender" id="sender">Checking pending request...</div>
    <div class="file-box">
      <div class="fname" id="fname">—</div>
      <div class="fsize" id="fsize">—</div>
    </div>
    <label class="trust-row"><input type="checkbox" id="trustChk"><span>Always Auto-Accept from this device</span></label>
    <div class="actions">
      <button class="btn decline" onclick="decide(false)">Decline</button>
      <button class="btn accept" onclick="decide(true)">Accept File</button>
    </div>
  </div>
<script>
let currentId = '';
function fmtBytes(b){if(!b||b<1024)return(b||0)+' B';if(b<1048576)return(b/1024).toFixed(1)+' KB';if(b<1073741824)return(b/1048576).toFixed(1)+' MB';return(b/1073741824).toFixed(2)+' GB';}
async function syncTheme(){try{const r=await fetch('/local/api/theme');const d=await r.json();document.documentElement.classList.toggle('dark',!!d.dark);}catch{}}
async function loadPending(){
  const res = await fetch('/local/api/state'); const data = await res.json();
  if(!data.approvals||!data.approvals.length){window.close();return;}
  const a=data.approvals[0]; currentId=a.transfer_id;
  const cnt = a.file_count || 1;
  document.getElementById('sender').textContent = cnt > 1
    ? (a.device_name + ' wants to send you ' + cnt + ' files')
    : (a.device_name + ' wants to send you a file');
  document.getElementById('fname').textContent = a.file_name;
  document.getElementById('fsize').textContent = (cnt > 1 ? 'Total Size: ' : 'Size: ') + fmtBytes(a.total_size);
  document.querySelector('.btn.accept').textContent = cnt > 1 ? ('Accept All (' + cnt + ')') : 'Accept File';
  document.querySelector('.btn.decline').textContent = cnt > 1 ? 'Decline All' : 'Decline';
}
async function decide(accept){
  if(!currentId)return window.close();
  await fetch('/local/api/approval',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({transfer_id:currentId,accept,trust_device:document.getElementById('trustChk').checked})});
  setTimeout(loadPending,250);
}
syncTheme(); loadPending();
</script>
</body>
</html>`

const bubbleHTML = `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<title>QuickDrop</title>
<link rel="icon" type="image/png" href="/local/logo.png">
<link rel="shortcut icon" href="/favicon.ico">
<style>
  :root { color-scheme:light; --bg:#F5F7FB; }
  html.dark { color-scheme:dark; --bg:#0B0F1A; }
  * { box-sizing:border-box; user-select:none; }
  body {
    margin:0; height:100vh; display:flex; align-items:center; justify-content:center;
    background:var(--bg,#F5F7FB); font-family:'Segoe UI Variable','Segoe UI',system-ui,sans-serif; overflow:hidden;
  }
  .bubble {
    width:118px; height:118px; border-radius:50%;
    background:linear-gradient(135deg,#4F46E5,#06B6D4);
    display:flex; flex-direction:column; align-items:center; justify-content:center;
    color:#fff; text-align:center; cursor:pointer; padding:10px;
    box-shadow:0 8px 24px rgba(79,70,229,0.45);
    border:2px solid rgba(255,255,255,0.28);
    transition:transform 0.18s, box-shadow 0.18s;
  }
  .bubble.over { transform:scale(1.08); box-shadow:0 0 0 6px rgba(129,140,248,0.4); }
  .bubble img { width:34px; height:34px; border-radius:9px; margin-bottom:5px; }
  .bubble span { font-size:11px; font-weight:800; line-height:1.2; }
  .bubble small { font-size:9.5px; opacity:0.85; margin-top:2px; }
</style>
</head>
<body>
  <div id="b" class="bubble" onclick="document.getElementById('fi').click()">
    <img src="/local/logo.png" alt="QD">
    <span id="lbl">Drop to Send</span>
    <small id="sub">Ready</small>
    <input id="fi" type="file" multiple style="display:none">
  </div>
<script>
let targetId = '';
async function loadTarget() {
  try {
    const r = await fetch('/local/api/state'); const d = await r.json();
    const on = (d.devices||[]).find(x=>x.online) || (d.devices||[])[0];
    if (on) { targetId = on.id; document.getElementById('sub').textContent = on.name.slice(0,12); }
    else { targetId = ''; document.getElementById('sub').textContent = 'No device'; }
  } catch {}
}
async function sendFiles(files) {
  if (!files.length) return;
  if (!targetId) { await loadTarget(); if (!targetId) { document.getElementById('lbl').textContent='Pair first'; return; } }
  const fd = new FormData();
  fd.append('device_id', targetId);
  Array.from(files).forEach(f => fd.append('files', f));
  document.getElementById('lbl').textContent = 'Sending...';
  const res = await fetch('/local/api/send-uploaded', { method:'POST', body:fd });
  document.getElementById('lbl').textContent = res.ok ? 'Sent!' : 'Failed';
  setTimeout(() => { document.getElementById('lbl').textContent = 'Drop to Send'; }, 1800);
}
const b = document.getElementById('b');
b.addEventListener('dragover', e => { e.preventDefault(); b.classList.add('over'); });
b.addEventListener('dragleave', () => b.classList.remove('over'));
b.addEventListener('drop', e => { e.preventDefault(); b.classList.remove('over'); sendFiles(e.dataTransfer.files); });
document.getElementById('fi').addEventListener('change', e => sendFiles(e.target.files));
try { window.resizeTo(170, 190); } catch {}
(async()=>{try{const r=await fetch('/local/api/theme');const d=await r.json();document.documentElement.classList.toggle('dark',!!d.dark);}catch{}})();
loadTarget(); setInterval(loadTarget, 5000);
</script>
</body>
</html>`
