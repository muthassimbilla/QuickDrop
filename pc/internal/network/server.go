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

	lastRecvMu  sync.RWMutex
	lastRecv    *LastReceivedItem
	edgeHoverMu sync.RWMutex
	edgeHover   *EdgeHoverState
}

type EdgeHoverState struct {
	State      string `json:"state"` // "hover", "dropping", "cancel"
	FileName   string `json:"file_name"`
	DeviceName string `json:"device_name"`
	IsImage    bool   `json:"is_image"`
	IsVideo    bool   `json:"is_video"`
	ThumbB64   string `json:"thumb_b64"`
	UpdatedAt  int64  `json:"updated_at"`
}

type LastReceivedItem struct {
	ID         string `json:"id"`
	FileName   string `json:"file_name"`
	FinalPath  string `json:"final_path"`
	DeviceName string `json:"device_name"`
	Size       int64  `json:"size"`
	IsImage    bool   `json:"is_image"`
	IsVideo    bool   `json:"is_video"`
	ThumbB64   string `json:"thumb_b64,omitempty"`
	Timestamp  string `json:"timestamp"`
}

var upgrader = websocket.Upgrader{
	CheckOrigin: func(r *http.Request) bool { return true },
}

func NewServer(cfg *config.Store, resumer *storage.ResumeManager, disc *DiscoveryService) *Server {
	srv := &Server{
		cfg:       cfg,
		resumer:   resumer,
		discovery: disc,
		wsClients: make(map[*websocket.Conn]bool),
		approvals:      make(map[string]*PendingApproval),
		batchDecisions: make(map[string]*batchApprovalState),
	}
	if disc != nil {
		disc.OnPeerUpdate = func(b PeerBeacon) {
			cfg.UpdateDeviceEndpoint(b.DeviceID, b.IP, b.Port)
		}
	}
	return srv
}

func loopbackGuardMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/local/") {
			remoteHost := stripHostPort(r.RemoteAddr)
			ip := net.ParseIP(remoteHost)
			if ip == nil || !ip.IsLoopback() {
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "Local dashboard access restricted to localhost."})
				return
			}
			// DNS-Rebinding protection: Host header must be loopback/localhost
			reqHost := strings.ToLower(stripHostPort(r.Host))
			if reqHost != "" && reqHost != "127.0.0.1" && reqHost != "localhost" && reqHost != "::1" {
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "Invalid Host header for local endpoint."})
				return
			}
			// CSRF protection: block cross-origin browser requests to local APIs
			if origin := strings.TrimSpace(strings.ToLower(r.Header.Get("Origin"))); origin != "" {
				if !strings.HasPrefix(origin, "http://127.0.0.1:") &&
					!strings.HasPrefix(origin, "http://localhost:") &&
					origin != "http://127.0.0.1" &&
					origin != "http://localhost" {
					writeJSON(w, http.StatusForbidden, map[string]string{"error": "Cross-origin requests to local API are blocked."})
					return
				}
			}
			if fetchSite := strings.TrimSpace(strings.ToLower(r.Header.Get("Sec-Fetch-Site"))); fetchSite != "" {
				if fetchSite != "same-origin" && fetchSite != "none" {
					writeJSON(w, http.StatusForbidden, map[string]string{"error": "Cross-site fetch to local API is blocked."})
					return
				}
			}
		}
		next.ServeHTTP(w, r)
	})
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
	mux.HandleFunc("/api/edge-hover", s.handleEdgeHover)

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
	mux.HandleFunc("/local/splash", s.handleLocalSplashPage)
	mux.HandleFunc("/local/edge", s.handleLocalEdgePage)
	mux.HandleFunc("/local/preview", s.handleLocalPreviewPage)
	mux.HandleFunc("/local/api/last-received", s.handleLocalLastReceived)
	mux.HandleFunc("/local/api/edge-hover", s.handleLocalEdgeHover)
	mux.HandleFunc("/local/api/preview-thumb", s.handleLocalPreviewThumb)
	mux.HandleFunc("/local/api/preview-media", s.handleLocalPreviewMedia)
	mux.HandleFunc("/local/api/copy-image", s.handleLocalCopyImage)
	mux.HandleFunc("/local/api/open-edge", s.handleLocalOpenEdge)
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
	s.registerProRoutes(mux)

	port := s.cfg.Get().Port
	s.httpSrv = &http.Server{
		Addr:              fmt.Sprintf(":%d", port),
		Handler:           loopbackGuardMiddleware(mux),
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
	if ok && devID != "" {
		ip := r.RemoteAddr
		if h, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
			ip = h
		}
		if ip != "" && ip != "127.0.0.1" && ip != "::1" {
			c := s.cfg.Get()
			if dev, exists := c.TrustedDevices[devID]; exists {
				s.discovery.MarkPeerSeen(devID, dev.Name, dev.DeviceType, ip, dev.LastPort)
				s.cfg.UpdateDeviceEndpoint(devID, ip, dev.LastPort)
			}
		}
	}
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
		MarkSyncedClipboard(req.Text)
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

	if s.resumer.IsCancelled(id) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "Transfer cancelled by receiver."})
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

	ext := strings.ToLower(filepath.Ext(st.FileName))
	isImg := ext == ".jpg" || ext == ".jpeg" || ext == ".png" || ext == ".webp" || ext == ".gif" || ext == ".bmp"
	isVid := ext == ".mp4" || ext == ".mkv" || ext == ".mov" || ext == ".webm" || ext == ".3gp" || ext == ".avi" || ext == ".m4v"
	hoverThumb := ""
	s.edgeHoverMu.Lock()
	if s.edgeHover != nil {
		if s.edgeHover.ThumbB64 != "" {
			hoverThumb = s.edgeHover.ThumbB64
		}
		s.edgeHover = nil
	}
	s.edgeHoverMu.Unlock()
	s.lastRecvMu.Lock()
	s.lastRecv = &LastReceivedItem{
		ID:         id,
		FileName:   st.FileName,
		FinalPath:  st.FinalPath,
		DeviceName: st.DeviceName,
		Size:       st.TotalSize,
		IsImage:    isImg,
		IsVideo:    isVid,
		ThumbB64:   hoverThumb,
		Timestamp:  time.Now().Format("15:04:05"),
	}
	s.lastRecvMu.Unlock()
	cNow := s.cfg.Get()
	if cNow.ReceivePopupCard {
		go platform.ShowReceivePreview(cNow.Port, cNow.EdgePortalSide)
	} else if !st.IsFolder {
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
		p, isOn := online[d.ID]
		if isOn && p.IP != "" {
			d.LastIP = p.IP
		}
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
		"approvals":   pending,
		"bubble_open": platform.IsBubbleOpen(),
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
		AutoSyncClipboard    bool   `json:"auto_sync_clipboard"`
		OtpMirrorPopup       bool   `json:"otp_mirror_popup"`
		AllowRemoteControl   bool   `json:"allow_remote_control"`
		AllowScreenshot      bool   `json:"allow_screenshot"`
		FloatingBubble       bool   `json:"floating_bubble"`
		EdgePortal           bool   `json:"edge_portal"`
		EdgePortalSide       string `json:"edge_portal_side"`
		ReceivePopupCard     bool   `json:"receive_popup_card"`
		AutoOrganize         bool   `json:"auto_organize"`
		KeepAwake            bool   `json:"keep_awake"`
		SoundEnabled         bool   `json:"sound_enabled"`
		DuplicatePolicy      string `json:"duplicate_policy"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid settings payload."})
		return
	}
	prev := s.cfg.Get()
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
		cfg.AutoSyncClipboard = req.AutoSyncClipboard
		cfg.OtpMirrorPopup = req.OtpMirrorPopup
		cfg.AllowRemoteControl = req.AllowRemoteControl
		cfg.AllowScreenshot = req.AllowScreenshot
		cfg.FloatingBubble = req.FloatingBubble
		cfg.EdgePortal = req.EdgePortal
		if req.EdgePortalSide == "left" || req.EdgePortalSide == "right" {
			cfg.EdgePortalSide = req.EdgePortalSide
		}
		cfg.ReceivePopupCard = req.ReceivePopupCard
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
	updated := s.cfg.Get()
	if updated.FloatingBubble != platform.IsBubbleOpen() {
		_ = platform.ToggleBubble(updated.Port)
	}
	edgeChanged := updated.EdgePortal != prev.EdgePortal || updated.EdgePortalSide != prev.EdgePortalSide
	if updated.EdgePortal {
		if edgeChanged || !platform.IsEdgePortalOpen() {
			platform.OpenEdgePortal(updated.Port, updated.EdgePortalSide)
		}
	} else if platform.IsEdgePortalOpen() {
		platform.CloseEdgePortal()
	}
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
	s.discovery.RemovePeer(req.DeviceID)
	s.resumer.RemoveByDevice(req.DeviceID)
	s.approvalMu.Lock()
	for tid, pa := range s.approvals {
		if pa.DeviceID == req.DeviceID {
			delete(s.approvals, tid)
			if st, ok := s.batchDecisions[tid]; ok {
				select {
				case <-st.done:
				default:
					st.accepted = false
					close(st.done)
				}
			}
		}
	}
	s.approvalMu.Unlock()
	s.edgeHoverMu.Lock()
	s.edgeHover = nil
	s.edgeHoverMu.Unlock()
	go platform.HideReceivePreview()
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
	_, _ = w.Write(renderThemedHTML(approvalHTML))
}

func (s *Server) handleLocalOpenFile(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Path string `json:"path"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.Path) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "File path is required."})
		return
	}
	if !s.isAllowedLocalPath(req.Path) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Opening files outside QuickDrop storage is not allowed."})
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
	if !s.isAllowedLocalPath(req.Path) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Locating files outside QuickDrop storage is not allowed."})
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
	open := platform.ToggleBubble(port)
	_ = s.cfg.Update(func(cfg *config.Settings) {
		cfg.FloatingBubble = open
	})
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "open": open})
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
		Path  string   `json:"path"`
		Paths []string `json:"paths"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid request."})
		return
	}
	paths := req.Paths
	if req.Path != "" {
		paths = append(paths, req.Path)
	}
	if len(paths) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Path is required."})
		return
	}
	s.EnqueueQuickSend(paths)
	writeJSON(w, http.StatusOK, map[string]any{"status": "queued", "count": len(paths)})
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
	if req.DeviceID == "__ALL__" {
		ids := s.OnlineTrustedDeviceIDs()
		if len(ids) == 0 {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "No paired devices are online."})
			return
		}
		for _, id := range ids {
			go func(target string) {
				dmu := getDeviceSendMutex(target)
				dmu.Lock()
				defer dmu.Unlock()
				_ = s.SendPathToDevice(target, req.Path)
			}(id)
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": "started", "targets": len(ids)})
		return
	}
	if err := s.EnsureDeviceOnline(req.DeviceID); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
		return
	}
	go func() {
		dmu := getDeviceSendMutex(req.DeviceID)
		dmu.Lock()
		defer dmu.Unlock()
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
	if req.DeviceID == "__ALL__" {
		ids := s.OnlineTrustedDeviceIDs()
		if len(ids) == 0 {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "No paired devices are online."})
			return
		}
		sent := 0
		for _, id := range ids {
			if err := s.SendTextToDevice(id, req.Text); err == nil {
				sent++
			}
		}
		if sent == 0 {
			writeJSON(w, http.StatusBadGateway, map[string]string{"error": "Failed to deliver text to online devices."})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": "sent", "targets": sent})
		return
	}
	if err := s.EnsureDeviceOnline(req.DeviceID); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
		return
	}
	if err := s.SendTextToDevice(req.DeviceID, req.Text); err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "sent"})
}

func (s *Server) SwitchHubTab(tab string) {
	s.broadcast(map[string]any{"type": "switch_tab", "tab": tab})
}

func renderThemedHTML(raw string) []byte {
	if platform.IsWindowsDarkMode() {
		return []byte(strings.Replace(raw, `<html lang="en">`, `<html lang="en" class="dark">`, 1))
	}
	return []byte(raw)
}

func (s *Server) handleLocalSendPage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(renderThemedHTML(sendHTML))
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
	var targets []string
	if req.DeviceID == "__ALL__" {
		targets = s.OnlineTrustedDeviceIDs()
		if len(targets) == 0 {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "No paired devices are online."})
			return
		}
	} else {
		if err := s.EnsureDeviceOnline(req.DeviceID); err != nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
			return
		}
		targets = []string{req.DeviceID}
	}
	if imgBytes, err := platform.ReadClipboardImage(); err == nil && len(imgBytes) > 0 {
		sent := 0
		var lastErr error
		for _, id := range targets {
			if err := s.SendClipboardImageToDevice(id, imgBytes); err != nil {
				lastErr = err
			} else {
				sent++
			}
		}
		if sent == 0 && lastErr != nil {
			writeJSON(w, http.StatusBadGateway, map[string]string{"error": lastErr.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": "sent", "type": "image", "targets": sent})
		return
	}
	text, err := platform.ReadClipboard()
	if err != nil || strings.TrimSpace(text) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Your PC clipboard is empty."})
		return
	}
	sent := 0
	var lastErr error
	for _, id := range targets {
		if err := s.SendTextToDevice(id, text); err != nil {
			lastErr = err
		} else {
			sent++
		}
	}
	if sent == 0 && lastErr != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": lastErr.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "sent", "type": "text", "targets": sent})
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
	var targets []string
	if deviceID == "__ALL__" {
		targets = s.OnlineTrustedDeviceIDs()
		if len(targets) == 0 {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "No paired devices are online."})
			return
		}
	} else {
		if err := s.EnsureDeviceOnline(deviceID); err != nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
			return
		}
		targets = []string{deviceID}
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

	go func(targetIDs []string, paths []string, dir string) {
		defer os.RemoveAll(dir)
		var wg sync.WaitGroup
		var okCount int64
		var mu sync.Mutex
		var lastErr error
		for _, tid := range targetIDs {
			wg.Add(1)
			go func(id string) {
				defer wg.Done()
				dmu := getDeviceSendMutex(id)
				dmu.Lock()
				defer dmu.Unlock()
				sent, err := s.SendBatchToDevice(id, paths)
				mu.Lock()
				okCount += int64(sent)
				if err != nil {
					lastErr = err
				}
				mu.Unlock()
			}(tid)
		}
		wg.Wait()
		if lastErr != nil && okCount == 0 {
			platform.ShowNotification("QuickDrop Send Failed", lastErr.Error())
		} else if okCount > 0 {
			platform.ShowNotification("QuickDrop Transfer Complete", fmt.Sprintf("Sent %d transfer(s) across %d device(s).", okCount, len(targetIDs)))
		}
	}(targets, staged, tmpDir)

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
	if err := s.EnsureDeviceOnline(req.DeviceID); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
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

func (s *Server) handleLocalSplashPage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(renderThemedHTML(splashHTML))
}

const splashHTML = `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<title>QuickDrop LAN Splash</title>
<style>
  :root {
    --bg: #ffffff;
    --fg: #1c1c1e;
    --sub: #6e6e73;
    --border: rgba(0, 0, 0, 0.08);
    --track: #e5e5ea;
    --blue: #007aff;
  }
  html.dark {
    --bg: #1c1c1e;
    --fg: #f5f5f7;
    --sub: #98989d;
    --border: rgba(255, 255, 255, 0.12);
    --track: #2c2c2e;
    --blue: #0a84ff;
  }
  * { box-sizing: border-box; margin: 0; padding: 0; user-select: none; }
  html, body {
    width: 100%; height: 100%; overflow: hidden;
    background: var(--bg); color: var(--fg);
    font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", sans-serif;
  }
  .card {
    width: 100%; height: 100%;
    border: 1px solid var(--border);
    border-radius: 20px;
    padding: 20px 22px;
    display: flex; flex-direction: column; justify-content: center; gap: 14px;
    opacity: 1; transition: opacity 280ms ease;
  }
  .card.fade { opacity: 0; }
  .top { display: flex; align-items: center; gap: 14px; }
  .logo {
    width: 52px; height: 52px; border-radius: 14px; flex-shrink: 0;
    box-shadow: 0 8px 20px rgba(0, 122, 255, 0.25);
  }
  .title { font-size: 18px; font-weight: 800; letter-spacing: -0.02em; }
  .sub { font-size: 12px; color: var(--sub); margin-top: 2px; }
  .bar-bg {
    width: 100%; height: 5px; border-radius: 99px;
    background: var(--track); overflow: hidden;
  }
  .bar-fill {
    height: 100%; width: 0%; border-radius: 99px;
    background: linear-gradient(90deg, #0051d5, var(--blue), #30d158);
    animation: loadBar 1.9s cubic-bezier(.22,.61,.36,1) forwards;
  }
  @keyframes loadBar {
    0% { width: 8%; }
    65% { width: 82%; }
    100% { width: 100%; }
  }
  .foot { font-size: 11px; color: var(--sub); display: flex; justify-content: space-between; }
</style>
</head>
<body>
  <div class="card" id="card">
    <div class="top">
      <img class="logo" src="/local/logo.png" alt="QuickDrop">
      <div>
        <div class="title">QuickDrop LAN</div>
        <div class="sub">Ready on your local network</div>
      </div>
    </div>
    <div class="bar-bg"><div class="bar-fill"></div></div>
    <div class="foot"><span>Starting background service...</span><span>System Tray</span></div>
  </div>
<script>
  requestAnimationFrame(function() {
    requestAnimationFrame(function() {
      if (window.qdSplashReady) window.qdSplashReady();
    });
  });
  setTimeout(function() {
    var c = document.getElementById('card');
    if (c) c.classList.add('fade');
    setTimeout(function() {
      if (window.qdCloseSplash) window.qdCloseSplash();
      else window.close();
    }, 280);
  }, 1950);
</script>
</body>
</html>`

func (s *Server) handleLocalBubblePage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(renderThemedHTML(bubbleHTML))
}

const sendHTML = `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>QuickDrop LAN</title>
<link rel="icon" href="/favicon.ico">
<style>
:root {
  color-scheme: light;
  --bg: #F5F5F7;
  --surface: #FFFFFF;
  --surface-2: #F2F2F7;
  --row-hover: #EBF3FF;
  --row-sel: #DCEBFF;
  --border: #E5E5EA;
  --border-soft: #EBEBF0;
  --text: #1D1D1F;
  --text-2: #3A3A3C;
  --muted: #6E6E73;
  --accent: #007AFF;
  --accent-hover: #0066D6;
  --accent-soft: rgba(0,122,255,0.11);
  --emerald: #34C759;
  --emerald-soft: rgba(52,199,89,0.14);
  --danger: #FF3B30;
  --danger-soft: rgba(255,59,48,0.11);
  --btn-fg: #FFFFFF;
  --bar-bg: #E5E5EA;
}
html.dark {
  color-scheme: dark;
  --bg: #1C1C1E;
  --surface: #2C2C2E;
  --surface-2: #242426;
  --row-hover: #323236;
  --row-sel: #1F3552;
  --border: #38383A;
  --border-soft: #2F2F32;
  --text: #F5F5F7;
  --text-2: #D1D1D6;
  --muted: #98989D;
  --accent: #0A84FF;
  --accent-hover: #0071E3;
  --accent-soft: rgba(10,132,255,0.18);
  --emerald: #30D158;
  --emerald-soft: rgba(48,209,88,0.16);
  --danger: #FF453A;
  --danger-soft: rgba(255,69,58,0.16);
  --btn-fg: #FFFFFF;
  --bar-bg: #3A3A3C;
}
* { box-sizing: border-box; margin: 0; padding: 0; }
html, body {
  height: 100%; width: 100%; overflow: hidden;
  font-family: -apple-system, BlinkMacSystemFont, "SF Pro Text", "Segoe UI Variable", "Segoe UI", system-ui, sans-serif;
  font-variant-numeric: tabular-nums;
  font-size: 13px; color: var(--text); background: var(--bg);
  user-select: none; -webkit-font-smoothing: antialiased;
}
input, textarea, select { user-select: text; font-family: inherit; font-size: 12.5px; }

.app { display: flex; flex-direction: column; height: 100vh; width: 100vw; }

/* TOP IDM ICON RIBBON TOOLBAR */
.ribbon {
  height: 54px; flex-shrink: 0; overflow: hidden;
  background: var(--surface); border-bottom: 1px solid var(--border);
  display: flex; align-items: center; gap: 2px; padding: 0 8px;
}
.tool-btn {
  display: flex; flex-direction: column; align-items: center; justify-content: center;
  gap: 2px; height: 42px; min-width: 52px; padding: 0 6px; flex-shrink: 0;
  border: 1px solid transparent; border-radius: 8px;
  background: transparent; color: var(--text-2); cursor: pointer;
  transition: background 150ms cubic-bezier(0.25,0.46,0.45,0.94), color 150ms ease;
  font-size: 10.5px; font-weight: 600; white-space: nowrap;
}
.tool-btn:hover { background: var(--row-hover); color: var(--text); border-color: var(--border-soft); }
.tool-btn:active { background: var(--row-sel); }
.tool-btn.primary { background: var(--accent); color: var(--btn-fg); border-color: var(--accent); }
.tool-btn.primary:hover { background: var(--accent-hover); color: var(--btn-fg); }
.tool-btn.active { background: var(--accent-soft); color: var(--accent); border-color: var(--accent); }
.tool-btn svg { width: 17px; height: 17px; stroke: currentColor; fill: none; stroke-width: 1.9; stroke-linecap: round; stroke-linejoin: round; }
.ribbon-sep { width: 1px; height: 28px; background: var(--border); margin: 0 3px; flex-shrink: 0; }
.ribbon-right { margin-left: auto; display: flex; align-items: center; gap: 8px; padding-right: 6px; min-width: 0; flex-shrink: 1; }
@media (max-width: 840px) {
  .tool-btn { min-width: 44px; padding: 0 4px; font-size: 10px; }
  .dev-select { width: 120px; }
  .sidebar { width: 158px; }
}

.dev-select {
  height: 30px; width: 148px; min-width: 96px; max-width: 175px; flex-shrink: 1; padding: 0 6px;
  border-radius: 6px; border: 1px solid var(--border);
  background: var(--surface-2); color: var(--text); font-size: 12px; font-weight: 600; outline: none;
}
.dev-select:focus { border-color: var(--accent); }
.search-box {
  height: 30px; width: 128px; min-width: 78px; flex-shrink: 1; padding: 0 8px;
  border-radius: 6px; border: 1px solid var(--border);
  background: var(--surface-2); color: var(--text); font-size: 12px; outline: none;
}
@media (max-width: 860px) {
  .tool-btn { min-width: 44px; padding: 0 4px; font-size: 10px; }
  .dev-select { width: 118px; }
  .search-box { width: 92px; }
  .sidebar { width: 164px !important; }
}
.search-box:focus { border-color: var(--accent); }
.search-box::placeholder { color: var(--muted); }

/* MAIN SPLIT WORKSPACE */
.workspace { flex: 1; min-height: 0; display: flex; overflow: hidden; }

/* LEFT IDM CATEGORY TREE */
.sidebar {
  width: 182px; flex-shrink: 0;
  background: var(--surface); border-right: 1px solid var(--border);
  overflow-y: auto; padding: 8px 6px; display: flex; flex-direction: column; gap: 2px;
}
.tree-head {
  font-size: 10.5px; font-weight: 700; letter-spacing: 0.06em; color: var(--muted);
  padding: 8px 10px 4px; text-transform: uppercase;
}
.tree-item {
  display: flex; align-items: center; gap: 8px;
  height: 30px; padding: 0 10px; border-radius: 5px;
  color: var(--text-2); cursor: pointer; font-size: 12.5px; font-weight: 500;
}
.tree-item:hover { background: var(--row-hover); color: var(--text); }
.tree-item.active { background: var(--accent-soft); color: var(--accent); font-weight: 700; }
.tree-item svg { width: 15px; height: 15px; flex-shrink: 0; stroke: currentColor; fill: none; stroke-width: 1.9; stroke-linecap: round; stroke-linejoin: round; }
.tree-cnt {
  margin-left: auto; font-size: 11px; font-weight: 700;
  padding: 1px 6px; border-radius: 10px;
  background: var(--surface-2); color: var(--muted); border: 1px solid var(--border-soft);
}
.tree-item.active .tree-cnt { background: var(--accent); color: var(--btn-fg); border-color: var(--accent); }
.tree-cnt.live { background: var(--emerald-soft); color: var(--emerald); border-color: transparent; }

/* CENTER MAIN PANE */
.main { flex: 1; min-width: 0; display: flex; flex-direction: column; background: var(--bg); overflow: hidden; position: relative; }
.pane { display: none; flex: 1; min-height: 0; flex-direction: column; overflow: hidden; }
.pane.active { display: flex; }

/* UPLOAD QUEUE STRIP (WHEN FILES SELECTED/DROPPED) */
.queue-strip {
  display: none; flex-shrink: 0; padding: 8px 12px;
  background: var(--surface-2); border-bottom: 1px solid var(--border);
  align-items: center; gap: 10px; flex-wrap: wrap;
}
.queue-strip.show { display: flex; }
.queue-files { display: flex; gap: 6px; flex-wrap: wrap; flex: 1; max-height: 54px; overflow-y: auto; }
.q-chip {
  font-size: 11.5px; padding: 2px 8px; border-radius: 4px;
  background: var(--surface); border: 1px solid var(--border); color: var(--text);
}

/* IDM TRANSFER TABLE */
.table-wrap { flex: 1; min-height: 0; overflow: auto; background: var(--surface); }
table.idm-table { width: 100%; border-collapse: collapse; table-layout: fixed; }
table.idm-table thead th {
  position: sticky; top: 0; z-index: 2;
  background: var(--surface-2); border-bottom: 1px solid var(--border);
  text-align: left; font-size: 11.5px; font-weight: 700; color: var(--muted);
  padding: 7px 10px; white-space: nowrap;
}
table.idm-table tbody tr { border-bottom: 1px solid var(--border-soft); height: 37px; }
table.idm-table tbody tr:hover { background: var(--row-hover); }
table.idm-table td {
  padding: 5px 10px; font-size: 12.5px; color: var(--text);
  overflow: hidden; text-overflow: ellipsis; white-space: nowrap; vertical-align: middle;
}
.col-name { width: auto; }
.col-size { width: 82px; text-align: right !important; font-variant-numeric: tabular-nums; overflow: visible !important; text-overflow: clip !important; }
.col-stat { width: 128px; }
.col-dev  { width: 98px; color: var(--muted); }
.col-act  { width: 146px; text-align: right !important; padding-right: 18px !important; overflow: visible !important; text-overflow: clip !important; }
.act-wrap { display: inline-flex; align-items: center; justify-content: flex-end; gap: 6px; }

.fn-cell { display: flex; align-items: center; gap: 7px; min-width: 0; }
.type-tag {
  display: inline-flex; align-items: center; justify-content: center;
  min-width: 34px; height: 20px; padding: 0 5px; border-radius: 4px;
  font-size: 10px; font-weight: 800; letter-spacing: 0.03em; flex-shrink: 0;
}
.dir-ico { font-size: 12px; font-weight: 800; flex-shrink: 0; }
.dir-in { color: var(--emerald); }
.dir-out { color: var(--accent); }
.fn-text { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; font-weight: 500; }

.stat-done { display: inline-flex; align-items: center; gap: 5px; color: var(--emerald); font-weight: 600; font-size: 12px; }
.stat-dot { width: 7px; height: 7px; border-radius: 50%; background: var(--emerald); display: inline-block; }
.prog-inline { display: flex; flex-direction: column; gap: 3px; }
.prog-meta { display: flex; justify-content: space-between; font-size: 11px; color: var(--accent); font-weight: 700; }
.bar-bg { width: 100%; height: 6px; border-radius: 3px; background: var(--bar-bg); overflow: hidden; }
.bar-fill { height: 100%; background: var(--accent); width: 0%; }

/* COMPACT BUTTONS */
.btn {
  display: inline-flex; align-items: center; justify-content: center; gap: 5px;
  height: 28px; padding: 0 11px; border-radius: 5px;
  border: 1px solid var(--accent); background: var(--accent); color: var(--btn-fg);
  font-size: 12px; font-weight: 600; cursor: pointer; white-space: nowrap;
}
.btn:hover { background: var(--accent-hover); }
.btn.sec { background: var(--surface-2); color: var(--text); border-color: var(--border); }
.btn.sec:hover { background: var(--row-hover); }
.btn.danger { background: var(--danger-soft); color: var(--danger); border-color: transparent; }
.btn.danger:hover { background: var(--danger); color: #FFFFFF; }
.btn.xs { height: 23px; padding: 0 8px; font-size: 11px; border-radius: 4px; }

/* SUB-PANES (DEVICES, CLIPBOARD, SETTINGS) */
.pane-bar {
  flex-shrink: 0; height: 42px; padding: 0 14px;
  background: var(--surface-2); border-bottom: 1px solid var(--border);
  display: flex; align-items: center; justify-content: space-between; gap: 10px;
}
.pane-title { font-size: 13.5px; font-weight: 700; color: var(--text); }
.pane-body { flex: 1; min-height: 0; overflow-y: auto; padding: 12px 14px; }

.card-row {
  background: var(--surface); border: 1px solid var(--border); border-radius: 7px;
  padding: 10px 12px; margin-bottom: 8px;
}
.dev-top { display: flex; justify-content: space-between; align-items: center; gap: 10px; }
.dev-sub { font-size: 11.5px; color: var(--muted); margin-top: 2px; }
.pill {
  display: inline-flex; align-items: center; gap: 5px; font-size: 11px; font-weight: 700;
  padding: 2px 7px; border-radius: 10px; margin-left: 6px;
}
.pill.on { background: var(--emerald-soft); color: var(--emerald); }
.pill.off { background: var(--surface-2); color: var(--muted); border: 1px solid var(--border); }
.perm-row {
  display: flex; gap: 18px; flex-wrap: wrap; margin-top: 9px; padding-top: 8px;
  border-top: 1px solid var(--border-soft); font-size: 12px; color: var(--text-2);
}
.perm-lbl { display: inline-flex; align-items: center; gap: 6px; cursor: pointer; }

/* MODERN WINDOWS 11 SETTINGS */
.set-stack { width: 100%; display: flex; flex-direction: column; gap: 12px; padding-bottom: 18px; }
.set-cols { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 12px; align-items: start; }
.set-col { display: flex; flex-direction: column; gap: 12px; min-width: 0; }
@media (max-width: 860px) { .set-cols { grid-template-columns: 1fr; } }
.set-card {
  background: var(--surface); border: 1px solid var(--border); border-radius: 10px;
  padding: 14px 16px; display: flex; flex-direction: column; gap: 4px;
}
.set-card h4 { font-size: 11px; font-weight: 800; text-transform: uppercase; letter-spacing: 0.08em; color: var(--accent); margin: 0 0 6px; }
.set-fields-3 { display: grid; grid-template-columns: 1fr 1fr 1.4fr; gap: 10px; }
@media (max-width: 860px) { .set-fields-3 { grid-template-columns: 1fr; } }
.field label { display: block; font-size: 11.5px; font-weight: 600; color: var(--muted); margin-bottom: 4px; }
.field input[type=text], .field select {
  width: 100%; height: 32px; padding: 0 10px; border-radius: 6px;
  border: 1px solid var(--border); background: var(--surface-2); color: var(--text); outline: none; font-size: 12.5px;
}
.field input[type=text]:focus, .field select:focus { border-color: var(--accent); }
.chk-row {
  display: flex; align-items: center; justify-content: space-between; gap: 14px;
  padding: 9px 0; border-bottom: 1px solid var(--border-soft);
}
.chk-row:last-child { border-bottom: none; padding-bottom: 2px; }
.chk-info { min-width: 0; }
.chk-title { font-size: 12.5px; font-weight: 600; color: var(--text); }
.chk-sub { font-size: 11px; color: var(--muted); margin-top: 2px; }
.sw { position: relative; display: inline-block; width: 38px; height: 21px; flex-shrink: 0; cursor: pointer; }
.sw input { opacity: 0; width: 0; height: 0; position: absolute; }
.sw-track { position: absolute; inset: 0; border-radius: 99px; background: var(--border); transition: background 0.16s ease; }
.sw-track::after { content: ''; position: absolute; width: 15px; height: 15px; left: 3px; top: 3px; border-radius: 50%; background: #fff; box-shadow: 0 1px 3px rgba(0,0,0,0.28); transition: transform 0.16s ease; }
.sw input:checked + .sw-track { background: var(--accent); }
.sw input:checked + .sw-track::after { transform: translateX(17px); }
.perm-lbl input[type=checkbox] { width: 15px; height: 15px; accent-color: var(--accent); cursor: pointer; }

/* CLIPBOARD QUICK SEND */
.clip-send-bar { display: flex; gap: 8px; margin-bottom: 10px; }
.clip-send-bar input {
  flex: 1; height: 32px; padding: 0 10px; border-radius: 6px;
  border: 1px solid var(--border); background: var(--surface); color: var(--text); outline: none;
}
.clip-send-bar input:focus { border-color: var(--accent); }
.clip-item {
  display: flex; align-items: center; gap: 10px;
  background: var(--surface); border: 1px solid var(--border); border-radius: 6px;
  padding: 8px 10px; margin-bottom: 6px;
}
.clip-text { flex: 1; min-width: 0; }
.clip-val { font-size: 12.5px; font-weight: 500; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.clip-meta { font-size: 11px; color: var(--muted); margin-top: 2px; }

/* EMPTY STATE */
.empty {
  padding: 44px 20px; text-align: center; color: var(--muted); font-size: 12.5px;
}
.empty strong { display: block; color: var(--text); font-size: 13.5px; margin-bottom: 4px; }

/* BOTTOM IDM STATUS BAR */
.statusbar {
  height: 26px; flex-shrink: 0;
  background: var(--surface); border-top: 1px solid var(--border);
  display: flex; align-items: center; gap: 12px; padding: 0 10px;
  font-size: 11.5px; color: var(--muted);
}
.sb-item { display: inline-flex; align-items: center; gap: 5px; white-space: nowrap; }
.sb-sep { width: 1px; height: 13px; background: var(--border); }
.sb-right { margin-left: auto; display: flex; align-items: center; gap: 8px; min-width: 0; overflow: hidden; }
.sb-link { cursor: pointer; color: var(--text-2); overflow: hidden; text-overflow: ellipsis; max-width: 240px; min-width: 60px; flex-shrink: 1; white-space: nowrap; }
.sb-link:hover { color: var(--accent); text-decoration: underline; }

/* DRAG & DROP OVERLAY */
.drop-overlay {
  display: none; position: fixed; inset: 0; z-index: 40;
  background: rgba(15, 23, 42, 0.55); align-items: center; justify-content: center;
}
.drop-overlay.show { display: flex; }
.drop-box {
  background: var(--surface); border: 2px dashed var(--accent); border-radius: 10px;
  padding: 28px 42px; text-align: center; color: var(--text);
}
.drop-box h3 { font-size: 16px; margin-bottom: 4px; color: var(--accent); }
.drop-box p { font-size: 12.5px; color: var(--muted); }

/* COMPACT MODAL */
.modal-bg {
  display: none; position: fixed; inset: 0; z-index: 50;
  background: rgba(11, 15, 26, 0.58); align-items: center; justify-content: center;
}
.modal-bg.show { display: flex; }
.modal {
  width: 390px; max-width: 92vw; background: var(--surface);
  border: 1px solid var(--border); border-radius: 8px; padding: 14px 16px;
}
.modal h3 { font-size: 14px; font-weight: 700; margin-bottom: 6px; color: var(--text); }
.modal p { font-size: 12.5px; color: var(--text-2); line-height: 1.45; margin-bottom: 10px; word-break: break-word; }
.modal input[type=text], .modal textarea {
  width: 100%; padding: 7px 9px; border-radius: 5px;
  border: 1px solid var(--border); background: var(--surface-2); color: var(--text);
  margin-bottom: 10px; outline: none;
}
.modal input[type=text]:focus, .modal textarea:focus { border-color: var(--accent); }
.modal img { max-width: 100%; max-height: 180px; border-radius: 6px; border: 1px solid var(--border); margin-bottom: 10px; display: block; }
.modal-acts { display: flex; justify-content: flex-end; gap: 8px; }
</style>
</head>
<body>
<input type="file" id="fileInput" multiple style="display:none">

<div class="app">
  <!-- TOP IDM RIBBON TOOLBAR -->
  <div class="ribbon">
    <button class="tool-btn primary" onclick="document.getElementById('fileInput').click()" title="Select files to send">
      <svg viewBox="0 0 24 24"><path d="M12 5v14M5 12h14"/></svg>
      <span>Add Files</span>
    </button>
    <button class="tool-btn" onclick="openPathModal()" title="Send a PC file or folder by path">
      <svg viewBox="0 0 24 24"><path d="M3 7a2 2 0 0 1 2-2h4l2 2h8a2 2 0 0 1 2 2v8a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2z"/></svg>
      <span>Send Folder</span>
    </button>
    <button class="tool-btn" onclick="openTextModal()" title="Send text or URL to phone">
      <svg viewBox="0 0 24 24"><path d="M4 6h16M4 12h16M4 18h10"/></svg>
      <span>Send Text</span>
    </button>
    <button class="tool-btn" onclick="previewAndSendClipboard()" title="Send PC clipboard text or image">
      <svg viewBox="0 0 24 24"><rect x="8" y="2" width="8" height="4" rx="1"/><path d="M16 4h2a2 2 0 0 1 2 2v14a2 2 0 0 1-2 2H6a2 2 0 0 1-2-2V6a2 2 0 0 1 2-2h2"/></svg>
      <span>Clipboard</span>
    </button>
    <button class="tool-btn" onclick="sendScreenshot()" title="Capture PC screenshot & send">
      <svg viewBox="0 0 24 24"><rect x="3" y="4" width="18" height="14" rx="2"/><path d="M8 21h8M12 18v3"/></svg>
      <span>Screenshot</span>
    </button>

    <div class="ribbon-sep"></div>

    <button class="tool-btn" onclick="openQR()" title="Show QR Code to pair a phone">
      <svg viewBox="0 0 24 24"><rect x="3" y="3" width="7" height="7"/><rect x="14" y="3" width="7" height="7"/><rect x="3" y="14" width="7" height="7"/><path d="M14 14h3v3h-3zM18 18h3v3h-3z"/></svg>
      <span>Pair QR</span>
    </button>
    <button class="tool-btn" onclick="openSaveDir()" title="Open Receive Folder in Explorer">
      <svg viewBox="0 0 24 24"><path d="M22 19a2 2 0 0 1-2 2H4a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h5l2 3h9a2 2 0 0 1 2 2z"/></svg>
      <span>Open Dir</span>
    </button>
    <button class="tool-btn" onclick="clearTransfers()" title="Clear completed transfer history">
      <svg viewBox="0 0 24 24"><polyline points="3 6 5 6 21 6"/><path d="M19 6l-1 14a2 2 0 0 1-2 2H8a2 2 0 0 1-2-2L5 6"/></svg>
      <span>Clear</span>
    </button>
    <button class="tool-btn" id="tb-settings" onclick="switchTab('settings')" title="QuickDrop Settings">
      <svg viewBox="0 0 24 24"><circle cx="12" cy="12" r="3"/><path d="M19.4 15a1.65 1.65 0 0 0 .33 1.82l.06.06a2 2 0 1 1-2.83 2.83l-.06-.06a1.65 1.65 0 0 0-1.82-.33 1.65 1.65 0 0 0-1 1.51V21a2 2 0 1 1-4 0v-.09a1.65 1.65 0 0 0-1-1.51 1.65 1.65 0 0 0-1.82.33l-.06.06a2 2 0 1 1-2.83-2.83l.06-.06a1.65 1.65 0 0 0 .33-1.82 1.65 1.65 0 0 0-1.51-1H3a2 2 0 1 1 0-4h.09a1.65 1.65 0 0 0 1.51-1 1.65 1.65 0 0 0-.33-1.82l-.06-.06a2 2 0 1 1 2.83-2.83l.06.06a1.65 1.65 0 0 0 1.82.33h.08a1.65 1.65 0 0 0 1-1.51V3a2 2 0 1 1 4 0v.09a1.65 1.65 0 0 0 1 1.51h.08a1.65 1.65 0 0 0 1.82-.33l.06-.06a2 2 0 1 1 2.83 2.83l-.06.06a1.65 1.65 0 0 0-.33 1.82v.08a1.65 1.65 0 0 0 1.51 1H21a2 2 0 1 1 0 4h-.09a1.65 1.65 0 0 0-1.51 1z"/></svg>
      <span>Settings</span>
    </button>

    <div class="ribbon-right">
      <select id="device" class="dev-select" title="Target paired device"></select>
      <select id="devFilter" class="dev-select" style="width:118px;" title="Filter transfers by device" onchange="renderTransfers()"><option value="all">All Devices</option></select>
      <input id="searchBox" class="search-box" type="text" placeholder="Search transfers..." oninput="renderTransfers()">
    </div>
  </div>

  <!-- SPLIT WORKSPACE -->
  <div class="workspace">
    <!-- LEFT IDM CATEGORY TREE -->
    <div class="sidebar">
      <div class="tree-head">Transfers</div>
      <div class="tree-item active" data-nav="tr" data-mode="all" onclick="selectTree('all')">
        <svg viewBox="0 0 24 24"><path d="M4 6h16M4 12h16M4 18h16"/></svg>
        <span>All Transfers</span><span class="tree-cnt" id="c-all">0</span>
      </div>
      <div class="tree-item" data-nav="tr" data-mode="receive" onclick="selectTree('receive')">
        <svg viewBox="0 0 24 24"><path d="M12 5v14M5 12l7 7 7-7"/></svg>
        <span>Received</span><span class="tree-cnt" id="c-recv">0</span>
      </div>
      <div class="tree-item" data-nav="tr" data-mode="send" onclick="selectTree('send')">
        <svg viewBox="0 0 24 24"><path d="M12 19V5M5 12l7-7 7 7"/></svg>
        <span>Sent</span><span class="tree-cnt" id="c-sent">0</span>
      </div>
      <div class="tree-item" data-nav="tr" data-mode="active" onclick="selectTree('active')">
        <svg viewBox="0 0 24 24"><path d="M13 2L3 14h9l-1 8 10-12h-9l1-8z"/></svg>
        <span>Active</span><span class="tree-cnt live" id="c-act">0</span>
      </div>

      <div class="tree-head">Tools</div>
      <div class="tree-item" data-nav="webshare" onclick="switchTab('webshare');loadWebShare()">
        <svg viewBox="0 0 24 24"><circle cx="12" cy="12" r="10"/><path d="M2 12h20M12 2a15.3 15.3 0 0 1 4 10 15.3 15.3 0 0 1-4 10 15.3 15.3 0 0 1-4-10 15.3 15.3 0 0 1 4-10z"/></svg>
        <span>Web Share</span>
      </div>
      <div class="tree-item" data-nav="phonefiles" onclick="switchTab('phonefiles');browsePhone('')">
        <svg viewBox="0 0 24 24"><path d="M22 19a2 2 0 0 1-2 2H4a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h5l2 3h9a2 2 0 0 1 2 2z"/></svg>
        <span>Phone Files</span>
      </div>
      <div class="tree-item" data-nav="devices" onclick="switchTab('devices');loadNearbyPCs()">
        <svg viewBox="0 0 24 24"><rect x="5" y="2" width="14" height="20" rx="2"/><path d="M12 18h.01"/></svg>
        <span>Devices</span><span class="tree-cnt" id="c-devs">0</span>
      </div>
      <div class="tree-item" data-nav="clipboard" onclick="switchTab('clipboard')">
        <svg viewBox="0 0 24 24"><rect x="8" y="2" width="8" height="4" rx="1"/><path d="M16 4h2a2 2 0 0 1 2 2v14a2 2 0 0 1-2 2H6a2 2 0 0 1-2-2V6a2 2 0 0 1 2-2h2"/></svg>
        <span>Clipboard</span><span class="tree-cnt" id="c-clip">0</span>
      </div>
      <div class="tree-item" data-nav="settings" onclick="switchTab('settings')">
        <svg viewBox="0 0 24 24"><circle cx="12" cy="12" r="3"/><path d="M12 2v3M12 19v3M4.9 4.9l2.1 2.1M17 17l2.1 2.1M2 12h3M19 12h3"/></svg>
        <span>Settings</span>
      </div>
    </div>

    <!-- CENTER PANE -->
    <div class="main">
      <!-- PANE 1: IDM TRANSFERS TABLE -->
      <div id="pane-transfers" class="pane active">
        <div id="queueStrip" class="queue-strip">
          <div class="queue-files" id="queueFiles"></div>
          <div id="uploadProgWrap" style="display:none;width:150px;">
            <div class="prog-meta"><span id="progLabel">Sending...</span><span id="progPct">0%</span></div>
            <div class="bar-bg"><div class="bar-fill" id="barFill"></div></div>
          </div>
          <button class="btn sec xs" onclick="clearFiles()">Clear</button>
          <button class="btn xs" onclick="sendSelectedFiles()">Send Now</button>
        </div>

        <div class="table-wrap">
          <table class="idm-table">
            <thead>
              <tr>
                <th class="col-name">File Name</th>
                <th class="col-size">Size</th>
                <th class="col-stat">Status / Speed</th>
                <th class="col-dev">Device</th>
                <th class="col-act">Actions</th>
              </tr>
            </thead>
            <tbody id="trBody"></tbody>
          </table>
          <div id="trEmpty" class="empty" style="display:none;">
            <strong>No transfers in this view</strong>
            Drag &amp; drop files anywhere onto this window or click <b>Add Files</b> above to send.
          </div>
        </div>
      </div>

      <!-- PANE: WEB SHARE (LOCAL WI-FI + PUBLIC INTERNET TUNNEL) -->
      <div id="pane-webshare" class="pane">
        <div class="pane-bar">
          <span class="pane-title">Web Share Mode (No App Needed — Browser Download &amp; Upload)</span>
          <div style="display:flex;gap:6px;">
            <input type="file" id="wsFileInput" multiple style="display:none" onchange="uploadWebShareFiles(this.files)">
            <button class="btn sec xs" onclick="document.getElementById('wsFileInput').click()">+ Share PC Files</button>
            <button class="btn xs" id="wsToggleBtn" onclick="toggleWebShare()">Start Web Share</button>
          </div>
        </div>
        <div class="pane-body" id="wsBody">
          <div class="empty"><strong>Web Share is Off</strong>Click <b>Start Web Share</b> above to generate a temporary QR &amp; browser link for any phone or PC — on Wi-Fi or over the Internet!</div>
        </div>
      </div>

      <!-- PANE: WIRELESS PHONE FILE BROWSER -->
      <div id="pane-phonefiles" class="pane">
        <div class="pane-bar">
          <span class="pane-title">Wireless Phone File Browser</span>
          <div style="display:flex;gap:6px;flex-wrap:wrap;">
            <button class="btn sec xs" onclick="browsePhone('DCIM/Camera')">Camera</button>
            <button class="btn sec xs" onclick="browsePhone('Download')">Downloads</button>
            <button class="btn sec xs" onclick="browsePhone('Pictures')">Pictures</button>
            <button class="btn sec xs" onclick="browsePhone('Documents')">Documents</button>
            <button class="btn sec xs" onclick="browsePhone('QuickDrop')">QuickDrop</button>
          </div>
        </div>
        <div class="pane-body" id="pfBody">
          <div class="empty"><strong>Select a folder above</strong>Browse your paired phone storage wirelessly without any USB cable.</div>
        </div>
      </div>

      <!-- PANE 2: PAIRED DEVICES -->
      <div id="pane-devices" class="pane">
        <div class="pane-bar">
          <span class="pane-title">Devices (PCs &amp; Phones)</span>
          <div style="display:flex;gap:8px;">
            <button class="btn sec xs" id="hubBubbleBtn" onclick="openBubble()">Show Floating Drop</button>
            <button class="btn sec xs" onclick="loadNearbyPCs()">Refresh PCs</button>
            <button class="btn xs" onclick="openQR()">+ Pair Phone (QR)</button>
          </div>
        </div>
        <div class="pane-body">
          <div id="pcPairBox" class="card-row" style="margin-bottom:12px;"></div>
          <div id="devicesList"></div>
        </div>
      </div>

      <!-- PANE 3: CLIPBOARD VAULT -->
      <div id="pane-clipboard" class="pane">
        <div class="pane-bar">
          <span class="pane-title">Clipboard (Last 30 Items)</span>
          <div style="display:flex;gap:8px;">
            <button class="btn xs" onclick="previewAndSendClipboard()">Send PC Clipboard</button>
            <button class="btn sec xs" onclick="clearClipboardHistory()">Clear History</button>
          </div>
        </div>
        <div class="pane-body">
          <div class="clip-send-bar">
            <input id="quickText" type="text" placeholder="Type or paste a link or note to send instantly to selected phone..." onkeydown="if(event.key==='Enter')sendQuickText()">
            <button class="btn" onclick="sendQuickText()">Send</button>
          </div>
          <div id="clipList"></div>
        </div>
      </div>

      <!-- PANE 4: SETTINGS -->
      <div id="pane-settings" class="pane">
        <div class="pane-bar">
          <span class="pane-title">QuickDrop LAN Settings</span>
          <div style="display:flex;gap:8px;">
            <button class="btn xs" onclick="saveSettings()">Save Settings</button>
          </div>
        </div>
        <div class="pane-body">
          <div class="set-stack">
            <div class="set-card">
              <h4>General &amp; Storage</h4>
              <div class="set-fields-3">
                <div class="field">
                  <label>PC Display Name</label>
                  <input type="text" id="s_device_name" placeholder="My Windows PC">
                </div>
                <div class="field">
                  <label>Duplicate File Policy</label>
                  <select id="s_duplicate_policy">
                    <option value="auto_rename">Auto-Rename (Recommended)</option>
                    <option value="overwrite">Overwrite Existing</option>
                    <option value="skip">Skip Duplicate</option>
                  </select>
                </div>
                <div class="field">
                  <label>Receive Folder Path</label>
                  <input type="text" id="s_save_dir">
                </div>
              </div>
            </div>

            <div class="set-cols">
              <div class="set-col">
                <div class="set-card">
                  <h4>Transfers &amp; Receiving</h4>
                  <div class="chk-row">
                    <div class="chk-info"><div class="chk-title">Global Auto-Accept</div><div class="chk-sub">Receive files automatically from trusted paired devices</div></div>
                    <label class="sw"><input type="checkbox" id="s_global_auto_accept"><span class="sw-track"></span></label>
                  </div>
                  <div class="chk-row">
                    <div class="chk-info"><div class="chk-title">Auto-Organize Received Files</div><div class="chk-sub">Sort incoming files into Photos, Videos, Documents &amp; Programs</div></div>
                    <label class="sw"><input type="checkbox" id="s_auto_organize"><span class="sw-track"></span></label>
                  </div>
                  <div class="chk-row">
                    <div class="chk-info"><div class="chk-title">Keep PC Awake During Transfers</div><div class="chk-sub">Prevent Windows sleep while large files or folders transfer</div></div>
                    <label class="sw"><input type="checkbox" id="s_keep_awake"><span class="sw-track"></span></label>
                  </div>
                </div>

                <div class="set-card">
                  <h4>Clipboard &amp; Links</h4>
                  <div class="chk-row">
                    <div class="chk-info"><div class="chk-title">Auto Two-Way Clipboard Sync</div><div class="chk-sub">Sync Ctrl+C text to online paired devices in real time</div></div>
                    <label class="sw"><input type="checkbox" id="s_auto_sync_clipboard"><span class="sw-track"></span></label>
                  </div>
                  <div class="chk-row">
                    <div class="chk-info"><div class="chk-title">Auto-Copy Received Clipboard</div><div class="chk-sub">Copy incoming text &amp; screenshots to Windows clipboard</div></div>
                    <label class="sw"><input type="checkbox" id="s_auto_copy_text"><span class="sw-track"></span></label>
                  </div>
                  <div class="chk-row">
                    <div class="chk-info"><div class="chk-title">Auto-Open Received Links</div><div class="chk-sub">Open incoming http/https URLs in your default browser</div></div>
                    <label class="sw"><input type="checkbox" id="s_auto_open_links"><span class="sw-track"></span></label>
                  </div>
                  <div class="chk-row">
                    <div class="chk-info"><div class="chk-title">Save Clipboard History</div><div class="chk-sub">Keep the last 30 sent &amp; received clipboard items</div></div>
                    <label class="sw"><input type="checkbox" id="s_save_clipboard_history"><span class="sw-track"></span></label>
                  </div>
                </div>
              </div>

              <div class="set-col">
                <div class="set-card">
                  <h4>Windows Integration &amp; Permissions</h4>
                  <div class="chk-row">
                    <div class="chk-info"><div class="chk-title">Start Automatically with Windows</div><div class="chk-sub">Run silently in the System Tray on Windows startup</div></div>
                    <label class="sw"><input type="checkbox" id="s_start_with_windows"><span class="sw-track"></span></label>
                  </div>
                  <div class="chk-row">
                    <div class="chk-info"><div class="chk-title">Explorer Right-Click Menu</div><div class="chk-sub">Add "Send via QuickDrop LAN" to File Explorer menu</div></div>
                    <label class="sw"><input type="checkbox" id="s_context_menu"><span class="sw-track"></span></label>
                  </div>
                  <div class="chk-row">
                    <div class="chk-info"><div class="chk-title">Screen-Edge Drop Portal (Borderless Share)</div><div class="chk-sub">Dock a slim drag-and-drop bar at the screen edge to shoot files to phone</div></div>
                    <div style="display:flex;align-items:center;gap:8px;">
                      <select id="s_edge_portal_side" style="padding:4px 8px;border-radius:8px;border:1px solid var(--border);background:var(--bg);color:var(--text);font-size:12px;">
                        <option value="right">Right Edge</option>
                        <option value="left">Left Edge</option>
                      </select>
                      <label class="sw"><input type="checkbox" id="s_edge_portal"><span class="sw-track"></span></label>
                    </div>
                  </div>
                  <div class="chk-row">
                    <div class="chk-info"><div class="chk-title">Floating Receive Preview Card</div><div class="chk-sub">Pop up a sleek preview card at the screen edge when a file arrives</div></div>
                    <label class="sw"><input type="checkbox" id="s_receive_popup_card"><span class="sw-track"></span></label>
                  </div>
                  <div class="chk-row">
                    <div class="chk-info"><div class="chk-title">Show Floating Drop Bubble</div><div class="chk-sub">Keep a compact always-on-top drop bubble on desktop</div></div>
                    <label class="sw"><input type="checkbox" id="s_floating_bubble"><span class="sw-track"></span></label>
                  </div>
                  <div class="chk-row">
                    <div class="chk-info"><div class="chk-title">Allow Phone Remote Control</div><div class="chk-sub">Let trusted phones control volume, media &amp; screen lock</div></div>
                    <label class="sw"><input type="checkbox" id="s_allow_remote_control"><span class="sw-track"></span></label>
                  </div>
                  <div class="chk-row">
                    <div class="chk-info"><div class="chk-title">Allow Phone Screenshot Requests</div><div class="chk-sub">Let trusted phones capture and pull a PC screenshot</div></div>
                    <label class="sw"><input type="checkbox" id="s_allow_screenshot"><span class="sw-track"></span></label>
                  </div>
                </div>

                <div class="set-card">
                  <h4>Network &amp; App Updates</h4>
                  <div class="chk-row">
                    <div class="chk-info"><div class="chk-title">Windows Firewall Rules</div><div class="chk-sub">Repair TCP 53317 &amp; UDP 53318 rules if devices cannot connect</div></div>
                    <button class="btn sec xs" onclick="fixFirewall()">Fix Firewall</button>
                  </div>
                  <div class="chk-row">
                    <div class="chk-info"><div class="chk-title">Software Updates (GitHub)</div><div class="chk-sub">Check for the latest Windows Setup release</div></div>
                    <button class="btn xs" onclick="checkUpdates()">Check Updates</button>
                  </div>
                </div>
              </div>
            </div>
          </div>
        </div>
      </div>
    </div>
  </div>

  <!-- BOTTOM IDM STATUS BAR -->
  <div class="statusbar">
    <span class="sb-item"><span class="stat-dot"></span><strong id="sbStatus" style="color:var(--text);">Online</strong></span>
    <span class="sb-sep"></span>
    <span class="sb-item" id="sbIP">LAN: detecting...</span>
    <span class="sb-sep"></span>
    <span class="sb-item" id="sbDevs">Devices: 0</span>
    <span class="sb-sep"></span>
    <span class="sb-item" id="sbTr">Transfers: 0</span>
    <div class="sb-right">
      <span class="sb-link" id="sbDir" onclick="openSaveDir()" title="Click to open Receive Folder">Save to: ...</span>
      <span class="sb-sep"></span>
      <span>QuickDrop LAN v1.4.8</span>
    </div>
  </div>
</div>

<!-- FULL-WINDOW DRAG & DROP OVERLAY -->
<div id="dropOverlay" class="drop-overlay">
  <div class="drop-box">
    <h3>Drop Files to Queue &amp; Send</h3>
    <p id="dropTargetText">Release to add files for instant LAN transfer</p>
  </div>
</div>

<!-- MODAL DIALOG (INFO / CONFIRM / SEND PATH / SEND TEXT) -->
<div id="modalBg" class="modal-bg">
  <div class="modal">
    <h3 id="mTitle">Notice</h3>
    <p id="mBody"></p>
    <img id="mImg" style="display:none">
    <input id="mInput" type="text" style="display:none">
    <textarea id="mArea" rows="4" style="display:none"></textarea>
    <div class="modal-acts" id="mActs"></div>
  </div>
</div>

<script>
let appState = { devices: [], transfers: [], clipboard: [], settings: {}, ips: [] };
let treeMode = 'all';
let selectedFiles = [];
let liveSpeeds = {};
let settingsHydrated = false;
let wsConnected = false;

async function syncTheme() {
  try {
    const r = await fetch('/local/api/theme');
    const d = await r.json();
    document.documentElement.classList.toggle('dark', !!d.dark);
  } catch {}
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
  if (t.is_folder) return { cat: 'folders', badge: 'DIR', bg: 'rgba(245,158,11,0.16)', fg: '#D97706' };
  const ext = ((t.file_name || '').split('.').pop() || '').toLowerCase();
  if (['jpg','jpeg','png','webp','gif','heic','bmp','svg'].includes(ext))
    return { cat: 'photos', badge: 'IMG', bg: 'rgba(59,130,246,0.16)', fg: '#2563EB' };
  if (['mp4','mkv','mov','avi','webm','3gp','m4v'].includes(ext))
    return { cat: 'videos', badge: 'VID', bg: 'rgba(168,85,247,0.16)', fg: '#9333EA' };
  if (['mp3','wav','flac','m4a','ogg','aac'].includes(ext))
    return { cat: 'audio', badge: 'AUD', bg: 'rgba(236,72,153,0.16)', fg: '#DB2777' };
  if (['zip','rar','7z','tar','gz'].includes(ext))
    return { cat: 'archives', badge: 'ZIP', bg: 'rgba(245,158,11,0.16)', fg: '#B45309' };
  if (['exe','msi','msix','appx','bat','cmd','ps1','iso','dmg','deb','rpm','apk','xapk'].includes(ext))
    return { cat: 'programs', badge: ext.toUpperCase().slice(0,4), bg: 'rgba(16,185,129,0.16)', fg: '#059669' };
  if (['pdf','doc','docx','xls','xlsx','ppt','pptx','txt','csv','md','rtf'].includes(ext))
    return { cat: 'documents', badge: ext.toUpperCase().slice(0,4), bg: 'rgba(79,70,229,0.16)', fg: '#4F46E5' };
  return { cat: 'other', badge: (ext || 'FILE').toUpperCase().slice(0,4), bg: 'rgba(100,116,139,0.16)', fg: '#64748B' };
}

function switchTab(tab) {
  const mapped = (tab === 'send' || tab === 'transfers') ? 'transfers' : tab;
  document.querySelectorAll('.pane').forEach(p => p.classList.remove('active'));
  const target = document.getElementById('pane-' + mapped) || document.getElementById('pane-transfers');
  target.classList.add('active');
  document.getElementById('tb-settings').classList.toggle('active', mapped === 'settings');
  document.querySelectorAll('.tree-item').forEach(el => {
    if (mapped === 'transfers') {
      el.classList.toggle('active', el.dataset.nav === 'tr' && el.dataset.mode === treeMode);
    } else {
      el.classList.toggle('active', el.dataset.nav === mapped);
    }
  });
}

function selectTree(mode) {
  treeMode = mode;
  switchTab('transfers');
  renderTransfers();
}

function showPopup(title, body, opts = {}) {
  return new Promise(resolve => {
    const bg = document.getElementById('modalBg');
    document.getElementById('mTitle').textContent = title;
    const p = document.getElementById('mBody');
    p.textContent = body || '';
    p.style.display = body ? 'block' : 'none';
    const img = document.getElementById('mImg');
    if (opts.imgUri) { img.src = opts.imgUri; img.style.display = 'block'; } else { img.style.display = 'none'; }
    const inp = document.getElementById('mInput');
    const area = document.getElementById('mArea');
    inp.style.display = opts.input ? 'block' : 'none';
    area.style.display = opts.textarea ? 'block' : 'none';
    if (opts.input) { inp.value = opts.defaultVal || ''; inp.placeholder = opts.placeholder || ''; }
    if (opts.textarea) { area.value = opts.defaultVal || ''; area.placeholder = opts.placeholder || ''; }
    const acts = document.getElementById('mActs');
    acts.innerHTML = '';
    const close = (val) => { bg.classList.remove('show'); resolve(val); };
    if (opts.confirm || opts.input || opts.textarea) {
      const cBtn = document.createElement('button');
      cBtn.className = 'btn sec'; cBtn.textContent = 'Cancel';
      cBtn.onclick = () => close(null);
      acts.appendChild(cBtn);
      const okBtn = document.createElement('button');
      okBtn.className = 'btn'; okBtn.textContent = opts.confirmLabel || 'OK';
      okBtn.onclick = () => close(opts.input ? inp.value : (opts.textarea ? area.value : true));
      acts.appendChild(okBtn);
    } else {
      const okBtn = document.createElement('button');
      okBtn.className = 'btn'; okBtn.textContent = 'OK';
      okBtn.onclick = () => close(true);
      acts.appendChild(okBtn);
    }
    bg.classList.add('show');
    if (opts.input) setTimeout(() => inp.focus(), 20);
    if (opts.textarea) setTimeout(() => area.focus(), 20);
  });
}

function renderTransfers() {
  const all = appState.transfers || [];
  const recv = all.filter(t => t.direction !== 'send');
  const sent = all.filter(t => t.direction === 'send');
  const act = all.filter(t => t.status === 'in_progress');

  document.getElementById('c-all').textContent = all.length;
  document.getElementById('c-recv').textContent = recv.length;
  document.getElementById('c-sent').textContent = sent.length;
  document.getElementById('c-act').textContent = act.length;
  document.getElementById('sbTr').textContent = 'Transfers: ' + all.length;

  const cats = { photos:0, videos:0, audio:0, documents:0, archives:0, programs:0, folders:0, other:0 };
  all.forEach(t => { const c = classifyFile(t).cat; if (cats[c] !== undefined) cats[c]++; });
  Object.keys(cats).forEach(k => { const el = document.getElementById('c-' + k); if (el) el.textContent = cats[k]; });

  let list = all;
  if (treeMode === 'receive') list = recv;
  else if (treeMode === 'send') list = sent;
  else if (treeMode === 'active') list = act;
  else if (treeMode.startsWith('cat:')) {
    const want = treeMode.slice(4);
    list = all.filter(t => classifyFile(t).cat === want);
  }

  const dfEl = document.getElementById('devFilter');
  if (dfEl) {
    const prevDf = dfEl.value || 'all';
    const seenDevs = new Map();
    (appState.devices || []).forEach(d => {
      if (d && d.id) seenDevs.set(d.id, d.name || d.id);
    });
    let dfHtml = '<option value="all">All Devices</option>';
    seenDevs.forEach((nm, id) => { dfHtml += '<option value="' + escapeHtml(id) + '">' + escapeHtml(nm) + '</option>'; });
    if (dfEl.innerHTML !== dfHtml) {
      dfEl.innerHTML = dfHtml;
      dfEl.value = seenDevs.has(prevDf) ? prevDf : 'all';
    }
    if (dfEl.value && dfEl.value !== 'all') {
      const selName = seenDevs.get(dfEl.value) || '';
      list = list.filter(t => t.device_id === dfEl.value || (selName && t.device_name === selName));
    }
  }

  const q = (document.getElementById('searchBox').value || '').trim().toLowerCase();
  if (q) {
    list = list.filter(t =>
      (t.file_name || '').toLowerCase().includes(q) ||
      (t.device_name || '').toLowerCase().includes(q)
    );
  }

  const tbody = document.getElementById('trBody');
  const empty = document.getElementById('trEmpty');
  if (!list.length) {
    tbody.innerHTML = '';
    empty.style.display = 'block';
    return;
  }
  empty.style.display = 'none';
  tbody.innerHTML = list.map(t => {
    const m = classifyFile(t);
    const pct = t.total_size > 0 ? Math.min(100, Math.round((t.received_bytes / t.total_size) * 100)) : 100;
    const sp = liveSpeeds[t.id] ? ((liveSpeeds[t.id] / 1048576).toFixed(1) + ' MB/s') : '';
    const isSend = t.direction === 'send';
    const dirIco = isSend ? '<span class="dir-ico dir-out" title="Sent">&#8593;</span>' : '<span class="dir-ico dir-in" title="Received">&#8595;</span>';
    let statHtml = '<span class="stat-done"><span class="stat-dot"></span>Completed</span>';
    if (t.status === 'in_progress') {
      statHtml = '<div class="prog-inline"><div class="prog-meta"><span>' + pct + '%</span><span>' + sp + '</span></div>' +
        '<div class="bar-bg"><div class="bar-fill" style="width:' + pct + '%"></div></div></div>';
    } else if (t.status !== 'completed') {
      statHtml = '<span style="color:var(--muted);font-weight:600;">' + escapeHtml(t.status) + '</span>';
    }
    const pathEnc = encodeURIComponent(t.final_path || '');
    const canOpen = t.status === 'completed' && t.final_path;
    const dbl = canOpen ? ' ondblclick="openFile(decodeURIComponent(\'' + pathEnc + '\'))"' : '';
    const locBtn = (canOpen && !isSend) ? '<button class="btn sec xs" onclick="locateFile(decodeURIComponent(\'' + pathEnc + '\'))">Folder</button> ' : '';
    const canResume = isSend && (t.status === 'paused' || t.status === 'failed') && t.final_path;
    const openBtn = canOpen ? '<button class="btn xs" onclick="openFile(decodeURIComponent(\'' + pathEnc + '\'))">Open</button>' : (t.status === 'in_progress' ? '<button class="btn danger xs" onclick="cancelTransfer(\'' + t.id + '\')">Cancel</button>' : (canResume ? '<button class="btn xs" onclick="resumeTransfer(\'' + t.id + '\')">Resume</button>' : ''));
    return '<tr' + dbl + '>' +
      '<td class="col-name" title="' + escapeHtml(t.file_name) + '"><div class="fn-cell">' +
        '<span class="type-tag" style="background:' + m.bg + ';color:' + m.fg + ';">' + m.badge + '</span>' +
        dirIco + '<span class="fn-text">' + escapeHtml(t.file_name) + '</span></div></td>' +
      '<td class="col-size">' + fmtBytes(t.total_size) + '</td>' +
      '<td class="col-stat">' + statHtml + '</td>' +
      '<td class="col-dev">' + escapeHtml(t.device_name || 'Device') + '</td>' +
      '<td class="col-act"><div class="act-wrap">' + locBtn + openBtn + '</div></td></tr>';
  }).join('');
}

function renderClipboardVault() {
  const clips = appState.clipboard || [];
  document.getElementById('c-clip').textContent = clips.length;
  const box = document.getElementById('clipList');
  if (!clips.length) {
    box.innerHTML = '<div class="empty"><strong>No clipboard history yet</strong>Received texts and links from your phone will appear here.</div>';
    return;
  }
  box.innerHTML = clips.map(c => {
    const enc = encodeURIComponent(c.text || '');
    return '<div class="clip-item">' +
      '<span class="type-tag" style="background:var(--accent-soft);color:var(--accent);">TXT</span>' +
      '<div class="clip-text"><div class="clip-val" title="' + escapeHtml(c.text) + '">' + escapeHtml(c.text) + '</div>' +
      '<div class="clip-meta">From ' + escapeHtml(c.from_device) + ' &bull; ' + escapeHtml(c.received_at) + '</div></div>' +
      '<button class="btn sec xs" onclick="copyClipText(decodeURIComponent(\'' + enc + '\'))">Copy</button>' +
      '<button class="btn xs" onclick="resendClipText(decodeURIComponent(\'' + enc + '\'))">Send</button></div>';
  }).join('');
}

async function loadState() {
  try {
    const res = await fetch('/local/api/state');
    appState = await res.json();

    const devs = appState.devices || [];
    const onlineCnt = devs.filter(d => d.online).length;
    document.getElementById('c-devs').textContent = devs.length;
    document.getElementById('sbDevs').textContent = 'Devices: ' + devs.length + ' (' + onlineCnt + ' online)';

    const port = (appState.settings && appState.settings.port) ? appState.settings.port : 53317;
    const ip = (appState.ips && appState.ips.length) ? appState.ips[0] : '127.0.0.1';
    document.getElementById('sbIP').textContent = 'LAN: ' + ip + ':' + port;
    if (appState.settings && appState.settings.save_dir) {
      document.getElementById('sbDir').textContent = 'Save to: ' + appState.settings.save_dir;
    }
    const hb = document.getElementById('hubBubbleBtn');
    if (hb) hb.textContent = appState.bubble_open ? 'Hide Floating Drop' : 'Show Floating Drop';
    const fbChk = document.getElementById('s_floating_bubble');
    if (fbChk) fbChk.checked = !!appState.bubble_open;

    const sel = document.getElementById('device');
    const prevVal = sel.value;
    if (!devs.length) {
      sel.innerHTML = '<option value="">No paired phone — Pair QR</option>';
    } else {
      const allOpt = onlineCnt >= 2 ? '<option value="__ALL__">All Online Devices (' + onlineCnt + ')</option>' : '';
      sel.innerHTML = allOpt + devs.map(d =>
        '<option value="' + d.id + '">' + escapeHtml(d.name) + ' (' + (d.online ? 'Online' : 'Offline') + ')</option>'
      ).join('');
      const prevDev = devs.find(d => d.id === prevVal);
      const firstOnline = devs.find(d => d.online);
      if (prevVal === '__ALL__' && onlineCnt >= 2) sel.value = '__ALL__';
      else if (prevDev && (prevDev.online || !firstOnline)) sel.value = prevVal;
      else if (firstOnline) sel.value = firstOnline.id;
    }

    const dBox = document.getElementById('devicesList');
    if (!devs.length) {
      dBox.innerHTML = '<div class="empty"><strong>No paired devices yet</strong>Connect another PC above or click <b>+ Pair Phone (QR)</b>.</div>';
    } else {
      dBox.innerHTML = devs.map(d =>
        '<div class="card-row">' +
          '<div class="dev-top"><div><span class="type-tag" style="margin-right:6px;background:var(--accent-soft);color:var(--accent);">' + (d.device_type === 'pc' ? 'PC' : 'PHONE') + '</span><strong>' + escapeHtml(d.name) + '</strong>' +
            '<span class="pill ' + (d.online ? 'on' : 'off') + '">' + (d.online ? 'Online' : 'Offline') + '</span>' +
            '<div class="dev-sub">' + escapeHtml(d.last_ip || 'Auto-detect via LAN') + '</div></div>' +
            '<button class="btn danger xs" onclick="removeDev(\'' + d.id + '\')">Remove</button></div>' +
          '<div class="perm-row">' +
            '<label class="perm-lbl"><input type="checkbox" id="tr_' + d.id + '" ' + (d.trusted ? 'checked' : '') + ' onchange="saveDevPerms(\'' + d.id + '\')"> Auto-Accept</label>' +
            '<label class="perm-lbl"><input type="checkbox" id="rm_' + d.id + '" ' + (d.remote_allowed ? 'checked' : '') + ' onchange="saveDevPerms(\'' + d.id + '\')"> Allow Remote</label>' +
            '<label class="perm-lbl"><input type="checkbox" id="sc_' + d.id + '" ' + (d.screenshot_allowed ? 'checked' : '') + ' onchange="saveDevPerms(\'' + d.id + '\')"> Allow Screenshot</label>' +
          '</div></div>'
      ).join('');
    }

    if (!settingsHydrated && appState.settings) {
      const s = appState.settings;
      document.getElementById('s_device_name').value = s.device_name || '';
      document.getElementById('s_save_dir').value = s.save_dir || '';
      document.getElementById('s_duplicate_policy').value = s.duplicate_policy || 'auto_rename';
      document.getElementById('s_global_auto_accept').checked = !!s.global_auto_accept;
      document.getElementById('s_allow_remote_control').checked = !!s.allow_remote_control;
      document.getElementById('s_allow_screenshot').checked = !!s.allow_screenshot;
      document.getElementById('s_auto_open_links').checked = !!s.auto_open_links;
      document.getElementById('s_auto_sync_clipboard').checked = !!s.auto_sync_clipboard;
      document.getElementById('s_auto_copy_text').checked = !!s.auto_copy_text;
      document.getElementById('s_save_clipboard_history').checked = !!s.save_clipboard_history;
      document.getElementById('s_floating_bubble').checked = !!s.floating_bubble;
      document.getElementById('s_edge_portal').checked = !!s.edge_portal;
      document.getElementById('s_edge_portal_side').value = s.edge_portal_side || 'right';
      document.getElementById('s_receive_popup_card').checked = !!s.receive_popup_card;
      document.getElementById('s_auto_organize').checked = !!s.auto_organize;
      document.getElementById('s_start_with_windows').checked = !!s.start_with_windows;
      document.getElementById('s_context_menu').checked = !!s.context_menu;
      document.getElementById('s_keep_awake').checked = !!s.keep_awake;
      settingsHydrated = true;
    }

    renderTransfers();
    renderClipboardVault();
  } catch {}
}

function renderQueue() {
  const strip = document.getElementById('queueStrip');
  const box = document.getElementById('queueFiles');
  if (!selectedFiles.length) { strip.classList.remove('show'); box.innerHTML = ''; return; }
  strip.classList.add('show');
  box.innerHTML = selectedFiles.map(f =>
    '<span class="q-chip">' + escapeHtml(f.name) + ' (' + fmtBytes(f.size) + ')</span>'
  ).join('');
}
function clearFiles() { selectedFiles = []; document.getElementById('fileInput').value = ''; renderQueue(); }

document.getElementById('fileInput').addEventListener('change', e => {
  if (e.target.files.length) {
    selectedFiles = [...selectedFiles, ...Array.from(e.target.files)];
    switchTab('transfers');
    renderQueue();
  }
});

let dragDepth = 0;
window.addEventListener('dragenter', e => {
  e.preventDefault(); dragDepth++;
  const sel = document.getElementById('device');
  const label = sel.options[sel.selectedIndex] ? sel.options[sel.selectedIndex].text : 'paired phone';
  document.getElementById('dropTargetText').textContent = 'Target: ' + label;
  document.getElementById('dropOverlay').classList.add('show');
});
window.addEventListener('dragover', e => e.preventDefault());
window.addEventListener('dragleave', () => {
  dragDepth = Math.max(0, dragDepth - 1);
  if (dragDepth === 0) document.getElementById('dropOverlay').classList.remove('show');
});
window.addEventListener('drop', e => {
  e.preventDefault(); dragDepth = 0;
  document.getElementById('dropOverlay').classList.remove('show');
  if (e.dataTransfer && e.dataTransfer.files && e.dataTransfer.files.length) {
    selectedFiles = [...selectedFiles, ...Array.from(e.dataTransfer.files)];
    switchTab('transfers');
    renderQueue();
  }
});

function getOnlineDeviceId() {
  const device_id = document.getElementById('device').value;
  if (!device_id) {
    showPopup('No Phone Paired', 'Click Pair QR to connect your phone first.');
    return null;
  }
  const dev = (appState.devices || []).find(d => d.id === device_id);
  if (!dev || !dev.online) {
    showPopup('Device Offline', (dev ? dev.name : 'Selected phone') + ' is currently offline. Open QuickDrop on your phone on the same Wi-Fi/Hotspot and try again.');
    return null;
  }
  return device_id;
}

async function sendSelectedFiles() {
  const device_id = getOnlineDeviceId();
  if (!device_id) return;
  if (!selectedFiles.length) return;
  const wrap = document.getElementById('uploadProgWrap');
  const fill = document.getElementById('barFill');
  const pct = document.getElementById('progPct');
  wrap.style.display = 'block'; fill.style.width = '5%'; pct.textContent = '5%';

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
      selectTree('send');
      loadState();
    } else {
      let msg = 'Failed to send files.'; try { msg = JSON.parse(xhr.responseText).error || msg; } catch {}
      await showPopup('Send Failed', msg);
    }
  };
  xhr.onerror = async () => { wrap.style.display = 'none'; await showPopup('Transfer Error', 'Could not reach QuickDrop local service.'); };
  xhr.send(fd);
}

async function openPathModal(prefill) {
  const device_id = getOnlineDeviceId();
  if (!device_id) return;
  const path = await showPopup('Send File or Folder Path', 'Enter a local file or folder path on your PC:', {
    input: true, defaultVal: prefill || '', placeholder: 'C:\\Users\\...\\FolderOrFile', confirmLabel: 'Send'
  });
  if (!path || !path.trim()) return;
  const res = await fetch('/local/api/send-path', { method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify({device_id, path: path.trim()}) });
  if (res.ok) { selectTree('send'); loadState(); }
  else { const err = await res.json().catch(()=>({})); showPopup('Send Failed', err.error || 'Could not start transfer.'); }
}

async function openTextModal() {
  const device_id = getOnlineDeviceId();
  if (!device_id) return;
  const text = await showPopup('Send Text or Link', 'Paste text or a URL to deliver instantly:', {
    textarea: true, placeholder: 'Type or paste message / URL...', confirmLabel: 'Send'
  });
  if (!text || !text.trim()) return;
  const res = await fetch('/local/api/send-text', { method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify({device_id, text: text.trim()}) });
  if (res.ok) showPopup('Sent', 'Delivered to selected phone!');
  else { const err = await res.json().catch(()=>({})); showPopup('Send Failed', err.error || 'Could not send text.'); }
}

async function sendQuickText() {
  const device_id = getOnlineDeviceId();
  if (!device_id) return;
  const inp = document.getElementById('quickText');
  const text = inp.value.trim();
  if (!text) return;
  const res = await fetch('/local/api/send-text', { method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify({device_id, text}) });
  if (res.ok) { inp.value = ''; loadState(); }
  else { const err = await res.json().catch(()=>({})); showPopup('Send Failed', err.error || 'Could not send text.'); }
}

async function sendScreenshot() {
  const device_id = getOnlineDeviceId();
  if (!device_id) return;
  const res = await fetch('/local/api/send-screenshot', { method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify({device_id}) });
  if (res.ok) showPopup('Screenshot Sent', 'Captured PC screen & sent to your phone!');
  else { const err = await res.json().catch(()=>({})); showPopup('Screenshot Failed', err.error || 'Could not capture/send screenshot.'); }
}

async function previewAndSendClipboard() {
  const device_id = getOnlineDeviceId();
  if (!device_id) return;
  const pr = await fetch('/local/api/clipboard-preview');
  const p = await pr.json();
  if (p.type === 'empty') return showPopup('Clipboard Empty', 'Copy text or an image on your PC first.');
  let ok = false;
  if (p.type === 'image') ok = await showPopup('Send Clipboard Image?', 'Send this copied image to the selected phone?', { confirm: true, confirmLabel: 'Send Image', imgUri: p.data_uri });
  else ok = await showPopup('Send Clipboard Text?', p.text.length > 240 ? p.text.slice(0,240)+'...' : p.text, { confirm: true, confirmLabel: 'Send Text' });
  if (!ok) return;
  const res = await fetch('/local/api/send-clipboard', { method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify({device_id}) });
  if (res.ok) showPopup('Clipboard Sent', 'Sent & auto-copied on target phone!');
  else { const err = await res.json().catch(()=>({})); showPopup('Clipboard Failed', err.error || 'Could not send clipboard.'); }
}

async function copyClipText(text) {
  await fetch('/local/api/copy-text', { method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify({text}) });
}
async function resendClipText(text) {
  const device_id = getOnlineDeviceId();
  if (!device_id) return;
  const res = await fetch('/local/api/send-text', { method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify({device_id, text}) });
  if (!res.ok) showPopup('Send Failed', 'Could not reach selected phone.');
}
async function clearClipboardHistory() { await fetch('/local/api/clear-clipboard', { method:'POST' }); loadState(); }
async function openFile(path) {
  const res = await fetch('/local/api/open-file', { method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify({path}) });
  if (!res.ok) { const e = await res.json().catch(()=>({})); showPopup('Cannot Open File', e.error || 'File not found.'); }
}
async function locateFile(path) {
  const res = await fetch('/local/api/locate-file', { method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify({path}) });
  if (!res.ok) { const e = await res.json().catch(()=>({})); showPopup('Cannot Locate File', e.error || 'File not found.'); }
}
async function openSaveDir() { await fetch('/local/api/open-save-dir', { method:'POST' }); }
async function openQR() { await fetch('/local/api/open-qr', { method:'POST' }); }
async function openBubble() { const r = await fetch('/local/api/open-bubble', { method:'POST' }); const d = await r.json().catch(()=>({})); const hb = document.getElementById('hubBubbleBtn'); if (hb && typeof d.open === 'boolean') hb.textContent = d.open ? 'Hide Floating Drop' : 'Show Floating Drop'; }

async function saveDevPerms(id) {
  const trusted = document.getElementById('tr_' + id).checked;
  const remote_allowed = document.getElementById('rm_' + id).checked;
  const screenshot_allowed = document.getElementById('sc_' + id).checked;
  await fetch('/local/api/device/permissions', {
    method:'POST', headers:{'Content-Type':'application/json'},
    body:JSON.stringify({ device_id:id, trusted, remote_allowed, screenshot_allowed })
  });
}
async function removeDev(id) {
  const ok = await showPopup('Remove Device?', 'This device and its transfer history will be removed. It will need to scan QR again to reconnect.', { confirm: true, confirmLabel: 'Remove' });
  if (!ok) return;
  await fetch('/local/api/device/remove', { method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify({device_id:id}) });
  const dfEl = document.getElementById('devFilter');
  if (dfEl && dfEl.value === id) dfEl.value = 'all';
  loadState();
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
    auto_sync_clipboard: document.getElementById('s_auto_sync_clipboard').checked,
    auto_copy_text: document.getElementById('s_auto_copy_text').checked,
    save_clipboard_history: document.getElementById('s_save_clipboard_history').checked,
    floating_bubble: document.getElementById('s_floating_bubble').checked,
    edge_portal: document.getElementById('s_edge_portal').checked,
    edge_portal_side: document.getElementById('s_edge_portal_side').value,
    receive_popup_card: document.getElementById('s_receive_popup_card').checked,
    auto_organize: document.getElementById('s_auto_organize').checked,
    start_with_windows: document.getElementById('s_start_with_windows').checked,
    context_menu: document.getElementById('s_context_menu').checked,
    keep_awake: document.getElementById('s_keep_awake').checked,
  };
  const res = await fetch('/local/api/settings', { method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify(payload) });
  if (res.ok) { settingsHydrated = false; loadState(); showPopup('Settings Saved', 'Your QuickDrop LAN settings have been updated.'); }
  else showPopup('Save Failed', 'Could not save settings.');
}
async function fixFirewall() {
  await fetch('/local/api/fix-firewall', { method:'POST' });
  showPopup('Windows Firewall', 'Firewall permission prompt opened.');
}

function connectWS() {
  try {
    const ws = new WebSocket((location.protocol === 'https:' ? 'wss://' : 'ws://') + location.host + '/ws');
    ws.onopen = () => { wsConnected = true; };
    ws.onclose = () => { wsConnected = false; setTimeout(connectWS, 3000); };
    ws.onmessage = ev => {
      try {
        const m = JSON.parse(ev.data);
        if (m.type === 'progress') {
          if (m.speed_bps) liveSpeeds[m.transfer_id] = m.speed_bps;
          const item = (appState.transfers || []).find(x => x.id === m.transfer_id);
          if (item) { item.received_bytes = m.received_bytes; item.status = m.status; renderTransfers(); }
          else loadState();
        } else if (m.type === 'switch_tab' && m.tab) {
          switchTab(m.tab); syncTheme(); loadState();
        } else if (m.type === 'quick_send_batch' && Array.isArray(m.paths) && m.paths.length) {
          handleQuickSendBatch(m.paths);
        } else if (m.type === 'paired' || m.type === 'clipboard') {
          loadState();
        }
      } catch {}
    };
  } catch {}
}



let qsModalActive = false;
async function handleQuickSendBatch(paths) {
  if (qsModalActive || !paths || !paths.length) return;
  qsModalActive = true;
  try {
    await loadState();
    const online = (appState.devices || []).filter(d => d.online);
    const names = paths.slice(0, 3).map(p => p.split(/[\\/]/).pop() || p).join(', ');
    const more = paths.length > 3 ? (' (+' + (paths.length - 3) + ' more)') : '';
    if (!online.length) {
      await showPopup('No Device Online', 'Ready to send ' + paths.length + ' item(s): ' + names + more + '. Open QuickDrop on your phone or PC, then try again.');
      await fetch('/local/api/quick-send/commit', { method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify({ cancel: true }) });
      return;
    }
    const sel = document.getElementById('device');
    let devId = (sel && sel.value && (sel.value === '__ALL__' || online.some(d => d.id === sel.value))) ? sel.value : online[0].id;
    let chosenId = devId;
    const ok = await new Promise(resolve => {
      const ov = document.createElement('div');
      ov.style.cssText = 'position:fixed;inset:0;background:rgba(0,0,0,0.48);z-index:9999;display:flex;align-items:center;justify-content:center;padding:16px;';
      const allOpt = online.length >= 2 ? '<option value="__ALL__"' + (devId === '__ALL__' ? ' selected' : '') + '>All Online Devices (' + online.length + ')</option>' : '';
      const opts = allOpt + online.map(d => '<option value="' + escapeHtml(d.id) + '"' + (d.id === devId ? ' selected' : '') + '>' + escapeHtml(d.name) + ' (' + escapeHtml(d.last_ip || 'LAN') + ')</option>').join('');
      ov.innerHTML =
        '<div style="background:var(--surface);border:1px solid var(--border);border-radius:14px;max-width:420px;width:100%;padding:18px;box-shadow:0 20px 44px rgba(0,0,0,0.35);">' +
          '<div style="font-size:15px;font-weight:800;margin-bottom:6px;">Send ' + paths.length + ' Item(s) from Explorer</div>' +
          '<div style="font-size:12px;color:var(--muted);margin-bottom:12px;word-break:break-word;">' + escapeHtml(names + more) + '</div>' +
          '<label style="display:block;font-size:11px;font-weight:700;color:var(--muted);margin-bottom:5px;">TARGET DEVICE (' + online.length + ' ONLINE)</label>' +
          '<select id="qsPickDev" style="width:100%;height:34px;padding:0 10px;border-radius:8px;border:1px solid var(--border);background:var(--surface-2);color:var(--text);font-size:12.5px;font-weight:600;margin-bottom:14px;">' + opts + '</select>' +
          '<div style="display:flex;justify-content:flex-end;gap:8px;">' +
            '<button id="qsNo" class="btn sec xs">Cancel</button>' +
            '<button id="qsYes" class="btn xs">Send All</button>' +
          '</div>' +
        '</div>';
      document.body.appendChild(ov);
      ov.querySelector('#qsNo').onclick = () => { ov.remove(); resolve(false); };
      ov.querySelector('#qsYes').onclick = () => {
        chosenId = ov.querySelector('#qsPickDev').value;
        ov.remove();
        resolve(true);
      };
    });
    if (ok) {
      devId = chosenId;
      const r = await fetch('/local/api/quick-send/commit', {
        method:'POST', headers:{'Content-Type':'application/json'},
        body:JSON.stringify({ device_id: devId, paths })
      });
      if (!r.ok) {
        const e = await r.json().catch(()=>({}));
        showPopup('Send Failed', e.error || 'Could not start transfer.');
      } else {
        switchTab('all');
        loadState();
      }
    } else {
      await fetch('/local/api/quick-send/commit', { method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify({ cancel: true }) });
    }
  } finally {
    qsModalActive = false;
  }
}

async function checkPendingQuickSend() {
  try {
    const r = await fetch('/local/api/quick-send/pending');
    const d = await r.json();
    if (d && Array.isArray(d.paths) && d.paths.length) handleQuickSendBatch(d.paths);
  } catch {}
}

let wsState = { active: false };
let wsTimerHandle = null;
let wsPrefPin = '';
let wsPrefExp = 0;

function fmtRemain(sec) {
  if (!sec || sec <= 0) return 'No Expiry';
  const h = Math.floor(sec / 3600), m = Math.floor((sec % 3600) / 60), s = sec % 60;
  return (h > 0 ? h + 'h ' : '') + String(m).padStart(2, '0') + ':' + String(s).padStart(2, '0');
}
function genRandomPin() {
  const pin = String(Math.floor(1000 + Math.random() * 9000));
  const inp = document.getElementById('wsPinInp');
  if (inp) inp.value = pin;
  wsPrefPin = pin;
}
async function applyWebShareSecurity() {
  const pin = (document.getElementById('wsPinInp')?.value || '').trim();
  const exp = parseInt(document.getElementById('wsExpSel')?.value || '0', 10) || 0;
  wsPrefPin = pin;
  wsPrefExp = exp;
  if (wsState.active) {
    await fetch('/local/api/webshare/security', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ pin, expire_minutes: exp })
    });
    loadWebShare();
  }
}
function buildWsSecurityCard() {
  const curPin = wsState.active ? (wsState.pin || '') : wsPrefPin;
  const badgePin = curPin
    ? '<span class="pill on" style="margin-left:6px;">PIN: ' + escapeHtml(curPin) + '</span>'
    : '<span class="pill off" style="margin-left:6px;">No PIN</span>';
  const badgeExp = (wsState.active && wsState.remaining_sec > 0)
    ? '<span class="pill on" id="wsRemBadge" style="margin-left:6px;">Expires in ' + fmtRemain(wsState.remaining_sec) + '</span>'
    : '';
  return '<div class="card-row">' +
    '<div class="dev-top"><div><strong>Security &amp; Auto-Expiry</strong>' + badgePin + badgeExp +
    '<div class="dev-sub">Optional 4-digit PIN/password lock &amp; automatic link expiration timer.</div></div>' +
    (curPin ? '<button class="btn sec xs" onclick="copyClipText(\'' + escapeHtml(curPin) + '\')">Copy PIN</button>' : '') + '</div>' +
    '<div style="display:flex;gap:6px;margin-top:8px;flex-wrap:wrap;align-items:center;">' +
      '<input id="wsPinInp" type="text" value="' + escapeHtml(curPin) + '" placeholder="Optional PIN (e.g. 4829)" style="width:155px;height:30px;padding:0 9px;border-radius:6px;border:1px solid var(--border);background:var(--surface-2);color:var(--text);font-size:12px;">' +
      '<button class="btn sec xs" style="height:30px;" onclick="genRandomPin()">4-Digit PIN</button>' +
      '<select id="wsExpSel" style="height:30px;padding:0 8px;border-radius:6px;border:1px solid var(--border);background:var(--surface-2);color:var(--text);font-size:12px;">' +
        '<option value="0"' + (wsPrefExp === 0 ? ' selected' : '') + '>No Expiry</option>' +
        '<option value="5"' + (wsPrefExp === 5 ? ' selected' : '') + '>5 Minutes</option>' +
        '<option value="15"' + (wsPrefExp === 15 ? ' selected' : '') + '>15 Minutes</option>' +
        '<option value="30"' + (wsPrefExp === 30 ? ' selected' : '') + '>30 Minutes</option>' +
        '<option value="60"' + (wsPrefExp === 60 ? ' selected' : '') + '>1 Hour</option>' +
        '<option value="180"' + (wsPrefExp === 180 ? ' selected' : '') + '>3 Hours</option>' +
      '</select>' +
      (wsState.active ? '<button class="btn xs" style="height:30px;" onclick="applyWebShareSecurity()">Apply Lock</button>' : '') +
    '</div></div>';
}

async function loadWebShare() {
  try {
    if (wsTimerHandle) { clearInterval(wsTimerHandle); wsTimerHandle = null; }
    const r = await fetch('/local/api/webshare/status');
    wsState = await r.json();
    const btn = document.getElementById('wsToggleBtn');
    btn.textContent = wsState.active ? 'Stop Web Share' : 'Start Web Share';
    btn.className = wsState.active ? 'btn danger xs' : 'btn xs';
    const box = document.getElementById('wsBody');
    const secCard = buildWsSecurityCard();
    if (!wsState.active) {
      box.innerHTML = secCard + '<div class="empty"><strong>Web Share is Off</strong>Set an optional PIN or Timer above, then click <b>Start Web Share</b>.</div>';
      return;
    }
    const pubBlock = wsState.public_url
      ? '<div class="card-row"><div class="dev-top"><div><strong>Public Internet Link (Works Anywhere)</strong><div class="dev-sub">' + escapeHtml(wsState.public_url) + '</div></div>' +
        '<button class="btn sec xs" onclick="copyClipText(\'' + escapeHtml(wsState.public_url) + '\')">Copy Link</button></div>' +
        '<img src="/local/api/webshare/qr.png?mode=public&t=' + Date.now() + '" style="width:140px;height:140px;margin-top:8px;border-radius:8px;background:#fff;padding:4px;"></div>'
      : '<div class="card-row"><div class="dev-top"><div><strong>Outside Network Sharing (Public Internet)</strong><div class="dev-sub">' +
        (wsState.tunnel_busy ? 'Starting free Cloudflare tunnel (first time downloads helper)...' : (wsState.tunnel_err || 'Create a temporary HTTPS link that works over Mobile Data / anywhere.')) +
        '</div></div><button class="btn xs" ' + (wsState.tunnel_busy ? 'disabled' : '') + ' onclick="enablePublicTunnel()">' + (wsState.tunnel_busy ? 'Starting...' : 'Enable Public Link') + '</button></div></div>';

    const filesHtml = (wsState.files && wsState.files.length)
      ? wsState.files.map(f => '<div class="clip-item"><span class="type-tag" style="background:var(--accent-soft);color:var(--accent);">FILE</span><div class="clip-text"><div class="clip-val">' + escapeHtml(f.name) + '</div><div class="clip-meta">' + fmtBytes(f.size) + '</div></div></div>').join('')
      : '<div style="font-size:12px;color:var(--muted);padding:6px 0;">No PC files added yet. Click "+ Share PC Files" or let visitors upload to your PC.</div>';

    box.innerHTML =
      secCard +
      '<div class="card-row"><div class="dev-top"><div><strong>Local Wi-Fi Link (Offline, Max Speed)</strong><div class="dev-sub">' + escapeHtml(wsState.local_url) + '</div></div>' +
      '<button class="btn sec xs" onclick="copyClipText(\'' + escapeHtml(wsState.local_url) + '\')">Copy Link</button></div>' +
      '<img src="/local/api/webshare/qr.png?mode=local&t=' + Date.now() + '" style="width:140px;height:140px;margin-top:8px;border-radius:8px;background:#fff;padding:4px;"></div>' +
      pubBlock +
      '<div class="card-row"><strong>Shared PC Files (' + (wsState.files ? wsState.files.length : 0) + ')</strong><div style="margin-top:6px;">' + filesHtml + '</div></div>';

    if (wsState.remaining_sec > 0) {
      let rem = wsState.remaining_sec;
      wsTimerHandle = setInterval(() => {
        rem--;
        const b = document.getElementById('wsRemBadge');
        if (rem <= 0) {
          clearInterval(wsTimerHandle); wsTimerHandle = null;
          loadWebShare();
        } else if (b) {
          b.textContent = 'Expires in ' + fmtRemain(rem);
        }
      }, 1000);
    }
    if (wsState.tunnel_busy) setTimeout(loadWebShare, 2000);
  } catch {}
}
async function toggleWebShare() {
  if (wsState.active) {
    await fetch('/local/api/webshare/stop', { method: 'POST' });
  } else {
    wsPrefPin = (document.getElementById('wsPinInp')?.value || '').trim();
    wsPrefExp = parseInt(document.getElementById('wsExpSel')?.value || '0', 10) || 0;
    await fetch('/local/api/webshare/start', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ pin: wsPrefPin, expire_minutes: wsPrefExp })
    });
  }
  loadWebShare();
}
async function enablePublicTunnel() {
  await fetch('/local/api/webshare/tunnel', { method: 'POST' });
  loadWebShare();
}
async function uploadWebShareFiles(files) {
  if (!files || !files.length) return;
  const fd = new FormData();
  Array.from(files).forEach(f => fd.append('files', f));
  await fetch('/local/api/webshare/add-files', { method: 'POST', body: fd });
  document.getElementById('wsFileInput').value = '';
  loadWebShare();
}

let pfCurPath = '';
async function browsePhone(subPath) {
  const devId = getOnlineDeviceId();
  const box = document.getElementById('pfBody');
  if (!devId) {
    box.innerHTML = '<div class="empty"><strong>No Online Phone</strong>Open QuickDrop on your phone on the same Wi-Fi/Hotspot to browse its files.</div>';
    return;
  }
  pfCurPath = subPath || '';
  box.innerHTML = '<div class="empty">Loading phone folder...</div>';
  try {
    const r = await fetch('/local/api/phone/list?device_id=' + encodeURIComponent(devId) + '&path=' + encodeURIComponent(pfCurPath));
    const d = await r.json();
    if (!r.ok) { box.innerHTML = '<div class="empty"><strong>Could not browse phone</strong>' + escapeHtml(d.error || 'Error') + '</div>'; return; }
    const entries = d.entries || [];
    const upBtn = pfCurPath ? '<button class="btn sec xs" onclick="browsePhone(decodeURIComponent(\'' + encodeURIComponent(d.parent || '') + '\'))">&#8593; Up</button>' : '';
    let html = '<div style="display:flex;align-items:center;gap:8px;margin-bottom:8px;">' + upBtn + '<span style="font-size:12px;color:var(--muted);">/' + escapeHtml(pfCurPath) + ' (' + entries.length + ' items)</span></div>';
    if (!entries.length) {
      html += '<div class="empty">This folder is empty.</div>';
    } else {
      html += entries.map(e => {
        const pEnc = encodeURIComponent(e.path);
        const nEnc = encodeURIComponent(e.name);
        if (e.is_dir) {
          return '<div class="clip-item" style="cursor:pointer;" onclick="browsePhone(decodeURIComponent(\'' + pEnc + '\'))"><span class="type-tag" style="background:rgba(245,158,11,0.16);color:#D97706;">DIR</span><div class="clip-text"><div class="clip-val">' + escapeHtml(e.name) + '</div></div><span style="font-size:11px;color:var(--muted);">Open &#8250;</span></div>';
        }
        return '<div class="clip-item"><span class="type-tag" style="background:var(--accent-soft);color:var(--accent);">FILE</span><div class="clip-text"><div class="clip-val">' + escapeHtml(e.name) + '</div><div class="clip-meta">' + fmtBytes(e.size) + '</div></div><button class="btn xs" onclick="pullPhoneFile(decodeURIComponent(\'' + pEnc + '\'), decodeURIComponent(\'' + nEnc + '\'))">Download</button></div>';
      }).join('');
    }
    box.innerHTML = html;
  } catch {
    box.innerHTML = '<div class="empty">Could not reach phone storage.</div>';
  }
}
async function pullPhoneFile(path, name) {
  const devId = getOnlineDeviceId();
  if (!devId) return;
  const r = await fetch('/local/api/phone/pull', { method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify({ device_id: devId, path, name }) });
  if (r.ok) { loadState(); showPopup('Downloaded', name + ' saved to your PC QuickDrop folder!'); }
  else { const e = await r.json().catch(()=>({})); showPopup('Download Failed', e.error || 'Could not download file.'); }
}

async function clearTransfers() {
  await fetch('/local/api/transfers/clear', { method: 'POST' });
  loadState();
}
async function resumeTransfer(id) {
  try {
    const r = await fetch('/local/api/transfers/resume', { method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify({ id }) });
    if (!r.ok) {
      const e = await r.json().catch(()=>({}));
      showPopup('Resume Failed', e.error || 'Could not resume transfer.');
    } else {
      loadState();
    }
  } catch (e) {
    showPopup('Resume Failed', String(e));
  }
}

async function cancelTransfer(id) {
  await fetch('/local/api/transfers/cancel', { method: 'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify({ id }) });
  loadState();
}
async function checkUpdates() {
  let ov = document.getElementById('qdUpdModal');
  if (ov) ov.remove();
  ov = document.createElement('div');
  ov.id = 'qdUpdModal';
  ov.style.cssText = 'position:fixed;inset:0;background:rgba(0,0,0,0.48);z-index:9999;display:flex;align-items:center;justify-content:center;padding:16px;';
  const closeModal = () => { if (ov) ov.remove(); };
  ov.innerHTML =
    '<style>@keyframes qdSpin{to{transform:rotate(360deg)}}</style>' +
    '<div style="background:var(--surface);border:1px solid var(--border);border-radius:18px;max-width:360px;width:100%;padding:22px 20px;text-align:center;box-shadow:0 24px 54px rgba(0,0,0,0.34);">' +
      '<img src="/local/logo.png" style="width:52px;height:52px;border-radius:14px;margin-bottom:12px;box-shadow:0 6px 16px rgba(0,122,255,0.22);" alt="">' +
      '<div id="updBadge" style="display:flex;justify-content:center;margin-bottom:10px;"><div style="width:26px;height:26px;border:3px solid var(--border);border-top-color:var(--accent);border-radius:50%;animation:qdSpin .75s linear infinite;"></div></div>' +
      '<div id="updTitle" style="font-size:16px;font-weight:800;margin-bottom:6px;">Checking for Updates...</div>' +
      '<div id="updDesc" style="font-size:12.5px;color:var(--muted);line-height:1.45;margin-bottom:16px;">Contacting GitHub Releases for the latest QuickDrop LAN version.</div>' +
      '<div id="updActs" style="display:flex;justify-content:center;gap:8px;"><button id="updCancel" class="btn sec xs">Cancel</button></div>' +
    '</div>';
  document.body.appendChild(ov);
  ov.querySelector('#updCancel').onclick = closeModal;

  const setResult = (badgeHtml, title, desc, buttonsHtml, onWire) => {
    if (!document.body.contains(ov)) return;
    ov.querySelector('#updBadge').innerHTML = badgeHtml;
    ov.querySelector('#updTitle').textContent = title;
    ov.querySelector('#updDesc').textContent = desc;
    ov.querySelector('#updActs').innerHTML = buttonsHtml;
    if (onWire) onWire();
  };

  try {
    const r = await fetch('/local/api/check-update');
    const d = await r.json().catch(() => ({}));
    if (!r.ok) {
      setResult(
        '<span style="display:inline-flex;align-items:center;justify-content:center;width:30px;height:30px;border-radius:50%;background:rgba(255,59,48,0.14);color:#ff3b30;font-weight:800;">!</span>',
        'Update Check Failed',
        d.error || 'Could not contact GitHub Releases.',
        '<button id="updClose" class="btn sec xs">Close</button><button id="updRetry" class="btn xs">Retry</button>',
        () => {
          ov.querySelector('#updClose').onclick = closeModal;
          ov.querySelector('#updRetry').onclick = () => checkUpdates();
        }
      );
      return;
    }
    if (d.update_available && d.release_url) {
      setResult(
        '<span style="display:inline-flex;align-items:center;padding:3px 10px;border-radius:99px;background:rgba(0,122,255,0.14);color:var(--accent);font-size:11.5px;font-weight:800;">NEW ' + escapeHtml(d.latest_version || '') + '</span>',
        'Update Available',
        d.message || ('Version ' + d.latest_version + ' is ready to download.'),
        '<button id="updLater" class="btn sec xs">Later</button><button id="updDl" class="btn xs">Download Update</button>',
        () => {
          ov.querySelector('#updLater').onclick = closeModal;
          ov.querySelector('#updDl').onclick = () => {
            fetch('/local/api/open-url', { method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify({ url: d.release_url }) });
            closeModal();
          };
        }
      );
    } else if (d.release_url && (d.message || '').includes('No PC GitHub Release')) {
      setResult(
        '<span style="display:inline-flex;align-items:center;justify-content:center;width:30px;height:30px;border-radius:50%;background:rgba(255,159,10,0.16);color:#ff9f0a;font-weight:800;">i</span>',
        'No Release Found',
        d.message,
        '<button id="updClose" class="btn sec xs">Close</button><button id="updOpen" class="btn xs">Open Releases</button>',
        () => {
          ov.querySelector('#updClose').onclick = closeModal;
          ov.querySelector('#updOpen').onclick = () => {
            fetch('/local/api/open-url', { method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify({ url: d.release_url }) });
            closeModal();
          };
        }
      );
    } else {
      setResult(
        '<span style="display:inline-flex;align-items:center;justify-content:center;width:30px;height:30px;border-radius:50%;background:rgba(48,209,88,0.16);color:#30d158;font-size:16px;font-weight:800;">&#10003;</span>',
        'QuickDrop LAN is Up to Date',
        d.message || ('You are running ' + (d.current_version || 'the latest version') + '.'),
        '<button id="updDone" class="btn xs">Done</button>',
        () => { ov.querySelector('#updDone').onclick = closeModal; }
      );
    }
  } catch (e) {
    setResult(
      '<span style="display:inline-flex;align-items:center;justify-content:center;width:30px;height:30px;border-radius:50%;background:rgba(255,59,48,0.14);color:#ff3b30;font-weight:800;">!</span>',
      'Connection Error',
      'Could not reach the update service. Check your internet connection and try again.',
      '<button id="updClose" class="btn sec xs">Close</button><button id="updRetry" class="btn xs">Retry</button>',
      () => {
        ov.querySelector('#updClose').onclick = closeModal;
        ov.querySelector('#updRetry').onclick = () => checkUpdates();
      }
    );
  }
}

async function loadNearbyPCs() {
  const box = document.getElementById('pcPairBox');
  if (!box) return;
  try {
    const r = await fetch('/local/api/nearby-pcs');
    const d = await r.json();
    const myInfo = escapeHtml(d.my_ip || '') + ':' + (d.my_port || 53317) + ' &bull; Code: <strong>' + escapeHtml(d.my_pair_token || '') + '</strong>';
    const near = d.nearby_pcs || [];
    const nearHtml = near.length
      ? '<div style="margin-top:8px;display:flex;flex-direction:column;gap:6px;">' + near.map(p =>
          '<div class="clip-item"><span class="type-tag" style="background:rgba(16,185,129,0.16);color:var(--emerald);">PC</span>' +
          '<div class="clip-text"><div class="clip-val">' + escapeHtml(p.device_name || 'QuickDrop PC') + '</div><div class="clip-meta">' + escapeHtml(p.ip) + ':' + p.port + ' &bull; Nearby on LAN</div></div>' +
          '<button class="btn xs" onclick="promptPairPC(\'' + encodeURIComponent(p.ip) + '\',' + p.port + ',\'' + encodeURIComponent(p.device_name || 'PC') + '\')">Pair PC</button></div>'
        ).join('') + '</div>'
      : '<div style="font-size:11.5px;color:var(--muted);margin-top:6px;">Open QuickDrop on another PC on the same Wi-Fi/LAN to detect it automatically, or enter its IP &amp; Pair Code below.</div>';

    box.innerHTML =
      '<div class="dev-top"><div><strong>PC-to-PC Direct Pairing</strong><div class="dev-sub">This PC: ' + myInfo + '</div></div>' +
      '<button class="btn sec xs" onclick="copyClipText(\'' + escapeHtml(d.my_pair_token || '') + '\')">Copy My Code</button></div>' +
      nearHtml +
      '<div style="display:flex;gap:6px;margin-top:10px;flex-wrap:wrap;">' +
        '<input id="pcIpInp" type="text" placeholder="Other PC IP (e.g. 192.168.1.12)" style="flex:1;min-width:150px;height:30px;padding:0 9px;border-radius:6px;border:1px solid var(--border);background:var(--surface-2);color:var(--text);font-size:12px;">' +
        '<input id="pcCodeInp" type="text" placeholder="Other PC Pair Code" style="flex:1;min-width:140px;height:30px;padding:0 9px;border-radius:6px;border:1px solid var(--border);background:var(--surface-2);color:var(--text);font-size:12px;">' +
        '<button class="btn xs" style="height:30px;" onclick="pairPCManual()">Connect PC</button>' +
      '</div>';
  } catch {}
}
async function promptPairPC(ipEnc, port, nameEnc) {
  const ip = decodeURIComponent(ipEnc);
  const name = decodeURIComponent(nameEnc);
  const code = await showPopup('Pair with ' + name, 'Enter the Pair Code shown on ' + name + ' (' + ip + '):', { input: true, placeholder: 'Paste Pair Code here...', confirmLabel: 'Pair PC' });
  if (!code || !code.trim()) return;
  await doPairPC(ip, port, code.trim());
}
async function pairPCManual() {
  const ip = (document.getElementById('pcIpInp').value || '').trim();
  const code = (document.getElementById('pcCodeInp').value || '').trim();
  if (!ip || !code) return showPopup('Missing Info', 'Enter both the target PC IP address and its Pair Code.');
  await doPairPC(ip, 53317, code);
}
async function doPairPC(ip, port, pair_token) {
  const r = await fetch('/local/api/pair-pc', { method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify({ ip, port, pair_token }) });
  const d = await r.json().catch(()=>({}));
  if (r.ok) {
    loadState();
    loadNearbyPCs();
    showPopup('PC Paired', 'Connected two-way with ' + ((d.device && d.device.name) || ip) + '! Select it in the top dropdown to send files.');
  } else {
    showPopup('PC Pairing Failed', d.error || 'Could not pair with target PC.');
  }
}

connectWS();
checkPendingQuickSend();
syncTheme();
loadState();
setInterval(() => { if (!wsConnected || document.visibilityState === 'visible') loadState(); }, 15000);

const params = new URLSearchParams(window.location.search);
const hash = (window.location.hash || '').replace('#', '');
if (['send', 'transfers', 'clipboard', 'devices', 'settings'].includes(hash)) switchTab(hash);
if (params.get('path')) setTimeout(() => openPathModal(params.get('path')), 250);
</script>
</body>
</html>`

const approvalHTML = `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<title>Incoming Transfer — QuickDrop LAN</title>
<link rel="icon" type="image/png" href="/local/logo.png">
<link rel="shortcut icon" href="/favicon.ico">
<style>
  :root { color-scheme:light; --bg:#F5F5F7; --surface:#FFFFFF; --surface-2:#F2F2F7; --border:#E5E5EA; --text:#1C1C1E; --muted:#6E6E73; --accent:#007AFF; --accent-soft:rgba(0,122,255,0.12); }
  html.dark { color-scheme:dark; --bg:#141416; --surface:#1C1C1E; --surface-2:#2C2C2E; --border:#38383A; --text:#F5F5F7; --muted:#98989D; --accent:#0A84FF; --accent-soft:rgba(10,132,255,0.18); }
  * { box-sizing:border-box; user-select:none; }
  html, body { margin:0; width:100%; height:100%; overflow:hidden; font-family:-apple-system,BlinkMacSystemFont,'SF Pro Text','Segoe UI Variable','Segoe UI',system-ui,sans-serif; background:var(--bg); color:var(--text); display:flex; align-items:center; justify-content:center; padding:12px; }
  .card { background:var(--surface); border:1px solid var(--border); border-radius:18px; width:100%; padding:18px; box-shadow:0 10px 28px rgba(0,0,0,0.16); text-align:center; }
  .icon-box { width:46px; height:46px; border-radius:14px; background:var(--accent-soft); color:var(--accent); display:inline-flex; align-items:center; justify-content:center; font-size:22px; font-weight:800; margin-bottom:10px; }
  h2 { margin:0 0 4px; font-size:16px; font-weight:800; }
  .sender { font-size:12.5px; color:var(--muted); margin-bottom:12px; }
  .file-box { background:var(--surface-2); border:1px solid var(--border); border-radius:12px; padding:10px 12px; margin-bottom:12px; text-align:left; }
  .fname { font-size:13px; font-weight:700; word-break:break-word; display:-webkit-box; -webkit-line-clamp:2; -webkit-box-orient:vertical; overflow:hidden; }
  .fsize { font-size:11.5px; color:var(--muted); margin-top:2px; }
  .trust-row { display:flex; align-items:center; justify-content:center; gap:7px; font-size:12px; color:var(--muted); margin-bottom:14px; cursor:pointer; }
  .actions { display:flex; gap:9px; }
  .btn { flex:1; border:none; border-radius:11px; padding:10px 12px; font-family:inherit; font-size:13px; font-weight:700; cursor:pointer; transition:opacity 140ms ease; }
  .btn:disabled { opacity:0.6; cursor:default; }
  .btn.accept { background:var(--accent); color:#FFFFFF; }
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
      <button class="btn decline" id="btnDecline" onclick="decide(false)">Decline</button>
      <button class="btn accept" id="btnAccept" onclick="decide(true)">Accept File</button>
    </div>
  </div>
<script>
let currentId = '';
let busy = false;
function closePopup(){
  if(typeof window.qdCloseWindow === 'function') window.qdCloseWindow();
  else window.close();
}
function fmtBytes(b){if(!b||b<1024)return(b||0)+' B';if(b<1048576)return(b/1024).toFixed(1)+' KB';if(b<1073741824)return(b/1048576).toFixed(1)+' MB';return(b/1073741824).toFixed(2)+' GB';}
async function syncTheme(){try{const r=await fetch('/local/api/theme');const d=await r.json();document.documentElement.classList.toggle('dark',!!d.dark);}catch{}}
async function loadPending(){
  try {
    const res = await fetch('/local/api/state');
    const data = await res.json();
    if(!data.approvals||!data.approvals.length){closePopup();return;}
    const a=data.approvals[0]; currentId=a.transfer_id; busy=false;
    const cnt = a.file_count || 1;
    document.getElementById('sender').textContent = cnt > 1
      ? (a.device_name + ' wants to send you ' + cnt + ' files')
      : (a.device_name + ' wants to send you a file');
    document.getElementById('fname').textContent = a.file_name;
    document.getElementById('fsize').textContent = (cnt > 1 ? 'Total Size: ' : 'Size: ') + fmtBytes(a.total_size);
    const btnA = document.getElementById('btnAccept');
    const btnD = document.getElementById('btnDecline');
    btnA.disabled = false; btnD.disabled = false;
    btnA.textContent = cnt > 1 ? ('Accept All (' + cnt + ')') : 'Accept File';
    btnD.textContent = cnt > 1 ? 'Decline All' : 'Decline';
  } catch (e) { closePopup(); }
}
async function decide(accept){
  if(busy) return;
  if(!currentId){ closePopup(); return; }
  busy = true;
  const btnA = document.getElementById('btnAccept');
  const btnD = document.getElementById('btnDecline');
  btnA.disabled = true; btnD.disabled = true;
  if(accept) btnA.textContent = 'Accepting...'; else btnD.textContent = 'Declining...';
  try {
    await fetch('/local/api/approval',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({transfer_id:currentId,accept,trust_device:document.getElementById('trustChk').checked})});
  } catch (e) {}
  setTimeout(loadPending, 180);
}
syncTheme(); loadPending();
</script>
</body>
</html>`

const bubbleHTML = `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<title>QuickDrop Drop Bubble</title>
<link rel="icon" type="image/png" href="/local/logo.png">
<link rel="shortcut icon" href="/favicon.ico">
<style>
  * { box-sizing: border-box; user-select: none; margin: 0; padding: 0; }
  html, body {
    width: 100%; height: 100%; overflow: hidden;
    background: #0A0A0C;
    color: #F5F5F7;
    font-family: -apple-system, BlinkMacSystemFont, "SF Pro Text", "Segoe UI Variable", "Segoe UI", system-ui, sans-serif;
    -webkit-font-smoothing: antialiased;
  }
  .notch {
    width: 100%; height: 100%;
    background: #0A0A0C;
    border-bottom: 1px solid rgba(255,255,255,0.13);
    border-left: 1px solid rgba(255,255,255,0.08);
    border-right: 1px solid rgba(255,255,255,0.08);
    border-radius: 0 0 10px 10px;
    display: flex; align-items: center; justify-content: center;
    transition: border-color 160ms ease, background 160ms ease;
    position: relative;
  }
  .notch.over {
    background: #0F172A;
    border-color: #0A84FF;
  }
  /* IDLE PEEK BAR */
  .peek {
    display: flex; align-items: center; justify-content: center; gap: 6px;
    width: 100%; height: 100%; padding: 0 10px;
    opacity: 1; transition: opacity 120ms ease;
  }
  .notch.expanded .peek { display: none; }
  .dot {
    width: 6px; height: 6px; border-radius: 50%; flex-shrink: 0;
    background: #30D158;
    box-shadow: 0 0 6px rgba(48,209,88,0.8);
  }
  .dot.off { background: #636366; box-shadow: none; }
  .handle {
    width: 46px; height: 3px; border-radius: 99px;
    background: rgba(255,255,255,0.34);
  }
  /* EXPANDED LANDSCAPE DYNAMIC ISLAND PILL */
  .island {
    display: none;
    width: 100%; height: 100%;
    padding: 0 12px;
    align-items: center; justify-content: space-between; gap: 10px;
  }
  .notch.expanded { border-radius: 0 0 20px 20px; }
  .notch.expanded .island { display: flex; }
  .left {
    display: flex; align-items: center; gap: 9px; min-width: 0; flex: 1;
    cursor: pointer;
  }
  .logo-wrap { position: relative; flex-shrink: 0; width: 30px; height: 30px; }
  .logo-wrap img { width: 30px; height: 30px; border-radius: 8px; display: block; pointer-events: none; }
  .logo-dot {
    position: absolute; right: -2px; bottom: -2px;
    width: 9px; height: 9px; border-radius: 50%;
    background: #30D158; border: 2px solid #0A0A0C;
  }
  .logo-dot.off { background: #636366; }
  .meta { min-width: 0; display: flex; flex-direction: column; }
  .title {
    font-size: 12px; font-weight: 700; color: #FFFFFF; line-height: 1.2;
    white-space: nowrap; overflow: hidden; text-overflow: ellipsis;
  }
  .sub {
    font-size: 10.5px; color: #98989D; line-height: 1.2; margin-top: 2px;
    white-space: nowrap; overflow: hidden; text-overflow: ellipsis;
  }
  .acts { display: flex; align-items: center; gap: 5px; flex-shrink: 0; }
  .pbtn {
    height: 28px; padding: 0 10px; border-radius: 99px; border: 1px solid rgba(255,255,255,0.12);
    background: #1C1C1E; color: #F5F5F7; font-size: 11px; font-weight: 600;
    cursor: pointer; display: inline-flex; align-items: center; justify-content: center;
    transition: background 140ms ease, transform 120ms ease;
  }
  .pbtn:hover { background: #2C2C2E; }
  .pbtn:active { transform: scale(0.96); }
  .pbtn.primary { background: #0A84FF; border-color: #0A84FF; color: #FFFFFF; }
  .pbtn.primary:hover { background: #0071E3; }
</style>
</head>
<body>
  <div id="notch" class="notch">
    <div class="peek" title="Hover or drop files to send via QuickDrop LAN">
      <span id="pdot" class="dot off"></span>
      <span class="handle"></span>
    </div>
    <div class="island">
      <div class="left" onclick="pickFiles()" title="Click or drop files to send">
        <div class="logo-wrap">
          <img src="/local/logo.png" alt="QD">
          <span id="idot" class="logo-dot off"></span>
        </div>
        <div class="meta">
          <div class="title" id="lbl">Drop to Send</div>
          <div class="sub" id="sub" onclick="cycleDevice(event)" style="cursor:pointer;">No device online</div>
        </div>
      </div>
      <div class="acts">
        <button class="pbtn primary" onclick="pickFiles()" title="Send Files">Send</button>
        <button class="pbtn" onclick="sendClip()" title="Send PC Clipboard">Clip</button>
        <button class="pbtn" onclick="openHub()" title="Open QuickDrop Hub">Hub</button>
      </div>
    </div>
    <input id="fi" type="file" multiple style="display:none">
  </div>
<script>
let targetId = '';
let targetName = '';
let onlineList = [];
let isOnline = false;
let expanded = false;
let collapseTimer = null;
let pickerOpen = false;

const notch = document.getElementById('notch');

function setExpanded(next) {
  if (collapseTimer) { clearTimeout(collapseTimer); collapseTimer = null; }
  if (expanded === next) return;
  expanded = next;
  notch.classList.toggle('expanded', next);
  if (typeof window.qdPillState === 'function') {
    window.qdPillState(next);
  }
  if (next) loadTarget();
}

function scheduleCollapse() {
  if (pickerOpen) return;
  if (collapseTimer) clearTimeout(collapseTimer);
  collapseTimer = setTimeout(() => {
    if (!pickerOpen) setExpanded(false);
  }, 420);
}

notch.addEventListener('mouseenter', () => setExpanded(true));
notch.addEventListener('mouseleave', () => scheduleCollapse());

async function loadTarget() {
  try {
    const r = await fetch('/local/api/state');
    const d = await r.json();
    onlineList = (d.devices || []).filter(x => x.online);
    const on = onlineList.find(x => x.id === targetId) || onlineList[0];
    const pdot = document.getElementById('pdot');
    const idot = document.getElementById('idot');
    if (on) {
      targetId = on.id;
      targetName = on.name || 'Device';
      isOnline = true;
      pdot.classList.remove('off');
      idot.classList.remove('off');
      if (document.getElementById('lbl').textContent === 'No Device Online') {
        document.getElementById('lbl').textContent = 'Drop to Send';
      }
      const idx = onlineList.indexOf(on) + 1;
      document.getElementById('sub').textContent = onlineList.length > 1
        ? (targetName + ' (' + idx + '/' + onlineList.length + ' • Click to switch)')
        : (targetName + ' • Online');
    } else {
      targetId = '';
      targetName = '';
      isOnline = false;
      pdot.classList.add('off');
      idot.classList.add('off');
      document.getElementById('lbl').textContent = 'Drop to Send';
      document.getElementById('sub').textContent = (d.devices && d.devices.length) ? 'Devices offline' : 'Pair device in Hub';
    }
  } catch {}
}

function cycleDevice(e) {
  if (e) e.stopPropagation();
  if (onlineList.length < 2) return;
  const cur = onlineList.findIndex(x => x.id === targetId);
  const next = onlineList[(cur + 1) % onlineList.length];
  if (next) {
    targetId = next.id;
    targetName = next.name || 'Device';
    const idx = onlineList.indexOf(next) + 1;
    document.getElementById('sub').textContent = targetName + ' (' + idx + '/' + onlineList.length + ' • Click to switch)';
  }
}

function pickFiles() {
  if (!isOnline || !targetId) {
    document.getElementById('lbl').textContent = 'No Device Online';
    setTimeout(loadTarget, 1500);
    return;
  }
  pickerOpen = true;
  const onFocusBack = () => {
    window.removeEventListener('focus', onFocusBack);
    setTimeout(() => { pickerOpen = false; }, 300);
  };
  window.addEventListener('focus', onFocusBack);
  document.getElementById('fi').click();
}

async function sendClip() {
  await loadTarget();
  if (!isOnline || !targetId) {
    document.getElementById('lbl').textContent = 'No Device Online';
    setTimeout(loadTarget, 1500);
    return;
  }
  document.getElementById('lbl').textContent = 'Sending Clip...';
  try {
    const res = await fetch('/local/api/send-clipboard', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ device_id: targetId })
    });
    document.getElementById('lbl').textContent = res.ok ? 'Clipboard Sent!' : 'Clipboard Empty';
  } catch {
    document.getElementById('lbl').textContent = 'Failed';
  }
  setTimeout(() => { document.getElementById('lbl').textContent = 'Drop to Send'; }, 1600);
}

function openHub() {
  fetch('/local/api/open-hub', { method: 'POST' }).catch(() => {});
  setExpanded(false);
}

async function sendFiles(files) {
  if (!files || !files.length) return;
  setExpanded(true);
  await loadTarget();
  if (!isOnline || !targetId) {
    document.getElementById('lbl').textContent = 'No Device Online';
    setTimeout(loadTarget, 1600);
    return;
  }
  const fd = new FormData();
  fd.append('device_id', targetId);
  Array.from(files).forEach(f => fd.append('files', f));
  document.getElementById('lbl').textContent = 'Sending ' + files.length + ' file(s)...';
  try {
    const res = await fetch('/local/api/send-uploaded', { method: 'POST', body: fd });
    document.getElementById('lbl').textContent = res.ok ? 'Sent!' : 'Send Failed';
  } catch {
    document.getElementById('lbl').textContent = 'Send Failed';
  }
  setTimeout(() => {
    document.getElementById('lbl').textContent = 'Drop to Send';
    scheduleCollapse();
  }, 1800);
}

document.getElementById('fi').addEventListener('change', e => {
  pickerOpen = false;
  sendFiles(e.target.files);
  e.target.value = '';
});

window.addEventListener('dragenter', e => { e.preventDefault(); setExpanded(true); notch.classList.add('over'); });
window.addEventListener('dragover', e => { e.preventDefault(); setExpanded(true); notch.classList.add('over'); });
window.addEventListener('dragleave', e => {
  if (e.relatedTarget === null) {
    notch.classList.remove('over');
    scheduleCollapse();
  }
});
window.addEventListener('drop', e => {
  e.preventDefault();
  notch.classList.remove('over');
  sendFiles(e.dataTransfer.files);
});

loadTarget();
setInterval(loadTarget, 5000);
</script>
</body>
</html>`

func (s *Server) handleLocalOpenEdge(w http.ResponseWriter, r *http.Request) {
	c := s.cfg.Get()
	open := platform.ToggleEdgePortal(c.Port, c.EdgePortalSide)
	_ = s.cfg.Update(func(cfg *config.Settings) {
		cfg.EdgePortal = open
	})
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "open": open})
}

func (s *Server) handleLocalLastReceived(w http.ResponseWriter, r *http.Request) {
	s.lastRecvMu.RLock()
	item := s.lastRecv
	s.lastRecvMu.RUnlock()
	if item == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "No received file yet."})
		return
	}
	writeJSON(w, http.StatusOK, item)
}

func (s *Server) handleEdgeHover(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "Method not allowed."})
		return
	}
	if _, ok, _ := s.authorize(r); !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Unauthorized."})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 512*1024)
	var req EdgeHoverState
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid edge hover payload."})
		return
	}
	// Strictly validate base64 thumbnail payload (max 200KB, base64 charset only)
	if len(req.ThumbB64) > 200*1024 {
		req.ThumbB64 = ""
	} else if req.ThumbB64 != "" {
		valid := true
		for i := 0; i < len(req.ThumbB64); i++ {
			c := req.ThumbB64[i]
			if !((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '+' || c == '/' || c == '=') {
				valid = false
				break
			}
		}
		if !valid {
			req.ThumbB64 = ""
		}
	}
	req.UpdatedAt = time.Now().UnixMilli()
	if req.State == "cancel" {
		s.edgeHoverMu.Lock()
		s.edgeHover = nil
		s.edgeHoverMu.Unlock()
		s.broadcast(ProgressEvent{Type: "edge_hover", Status: "cancel"})
		go platform.HideReceivePreview()
		writeJSON(w, http.StatusOK, map[string]string{"status": "cancelled"})
		return
	}
	s.edgeHoverMu.Lock()
	if req.State == "dropping" && req.ThumbB64 == "" && s.edgeHover != nil {
		req.ThumbB64 = s.edgeHover.ThumbB64
	}
	s.edgeHover = &req
	s.edgeHoverMu.Unlock()
	s.broadcast(ProgressEvent{Type: "edge_hover", Status: req.State, FileName: req.FileName})
	cNow := s.cfg.Get()
	if cNow.ReceivePopupCard {
		go platform.ShowReceivePreview(cNow.Port, cNow.EdgePortalSide)
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleLocalEdgeHover(w http.ResponseWriter, r *http.Request) {
	s.edgeHoverMu.Lock()
	h := s.edgeHover
	if h != nil {
		ageMs := time.Now().UnixMilli() - h.UpdatedAt
		maxAge := int64(15000)
		if h.State == "dropping" {
			maxAge = 45000
		}
		if ageMs > maxAge {
			s.edgeHover = nil
			h = nil
			go platform.HideReceivePreview()
		}
	}
	s.edgeHoverMu.Unlock()
	if h == nil {
		writeJSON(w, http.StatusOK, map[string]any{"active": false})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"active":      true,
		"state":       h.State,
		"file_name":   h.FileName,
		"device_name": h.DeviceName,
		"is_image":    h.IsImage,
		"is_video":    h.IsVideo,
		"thumb_b64":   h.ThumbB64,
		"updated_at":  h.UpdatedAt,
	})
}

func (s *Server) handleLocalPreviewThumb(w http.ResponseWriter, r *http.Request) {
	s.lastRecvMu.RLock()
	item := s.lastRecv
	s.lastRecvMu.RUnlock()
	if item == nil || !item.IsImage || item.FinalPath == "" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	http.ServeFile(w, r, item.FinalPath)
}

func (s *Server) handleLocalPreviewMedia(w http.ResponseWriter, r *http.Request) {
	s.lastRecvMu.RLock()
	item := s.lastRecv
	s.lastRecvMu.RUnlock()
	if item == nil || (!item.IsImage && !item.IsVideo) || item.FinalPath == "" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	http.ServeFile(w, r, item.FinalPath)
}

func (s *Server) isAllowedLocalPath(rawPath string) bool {
	cleaned := strings.TrimSpace(rawPath)
	if cleaned == "" {
		return false
	}
	absTarget, err := filepath.Abs(cleaned)
	if err != nil {
		return false
	}
	normTarget := strings.ToLower(filepath.Clean(absTarget))

	// Allow anything inside configured SaveDir
	if saveDir := s.cfg.Get().SaveDir; saveDir != "" {
		if absSave, err := filepath.Abs(saveDir); err == nil {
			normSave := strings.ToLower(filepath.Clean(absSave))
			if normTarget == normSave || strings.HasPrefix(normTarget, normSave+string(filepath.Separator)) {
				return true
			}
		}
	}
	// Allow exact match to latest received item
	s.lastRecvMu.RLock()
	lastPath := ""
	if s.lastRecv != nil {
		lastPath = s.lastRecv.FinalPath
	}
	s.lastRecvMu.RUnlock()
	if lastPath != "" {
		if absLast, err := filepath.Abs(lastPath); err == nil && strings.ToLower(filepath.Clean(absLast)) == normTarget {
			return true
		}
	}
	return false
}

func (s *Server) handleLocalCopyImage(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "Method not allowed."})
		return
	}
	var req struct {
		Path string `json:"path"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Path == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Missing file path."})
		return
	}
	if !s.isAllowedLocalPath(req.Path) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Path outside QuickDrop storage is not allowed."})
		return
	}
	info, err := os.Stat(req.Path)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "File not found."})
		return
	}
	const maxCopyBytes = 25 * 1024 * 1024
	if info.Size() > maxCopyBytes {
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "Image exceeds 25 MB clipboard copy limit."})
		return
	}
	raw, err := os.ReadFile(req.Path)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	if err := platform.WriteClipboardImage(raw); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "copied"})
}

func (s *Server) handleLocalEdgePage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(renderThemedHTML(edgePortalHTML))
}

func (s *Server) handleLocalPreviewPage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(renderThemedHTML(receivePreviewHTML))
}

const edgePortalHTML = `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<title>QuickDrop Edge Portal</title>
<style>
  * { box-sizing: border-box; user-select: none; margin: 0; padding: 0; }
  html, body {
    width: 100%; height: 100%; overflow: hidden;
    background: #007AFF;
    color: #FFFFFF;
    font-family: -apple-system, BlinkMacSystemFont, "SF Pro Text", "Segoe UI Variable", "Segoe UI", system-ui, sans-serif;
    -webkit-font-smoothing: antialiased;
  }
  .portal {
    width: 100%; height: 100%;
    background: #007AFF;
    display: flex; align-items: center; justify-content: center;
    position: relative;
    transition: background 150ms ease;
    cursor: pointer;
  }
  .portal.off { background: #48484A; }
  .portal.drag {
    background: #007AFF;
    box-shadow: inset 0 0 0 1.5px rgba(255,255,255,0.35);
  }
  .portal.caught {
    background: #007AFF;
    box-shadow: inset 0 0 0 1.5px rgba(255,255,255,0.45);
  }
  /* Idle / hover ultra-narrow indicator */
  .bar {
    width: 100%; height: 100%;
    display: flex; align-items: center; justify-content: center;
  }
  .bar-glow {
    width: 2px; height: 28px; border-radius: 99px;
    background: rgba(255,255,255,0.72);
  }
  .portal.drag .bar, .portal.caught .bar { display: none; }

  /* Drag-over compact magnetic catch capsule */
  .catch-zone {
    display: none;
    width: 100%; height: 100%;
    flex-direction: column;
    align-items: center;
    justify-content: center;
    gap: 5px;
    position: relative;
  }
  .portal.drag .catch-zone { display: flex; }
  .pulse-ring {
    width: 28px; height: 28px; border-radius: 50%;
    background: rgba(255,255,255,0.22);
    display: flex; align-items: center; justify-content: center;
    animation: pulseCatch 950ms ease-in-out infinite;
  }
  @keyframes pulseCatch {
    0%, 100% { transform: scale(1); box-shadow: 0 0 0 0 rgba(255,255,255,0.45); }
    50% { transform: scale(1.1); box-shadow: 0 0 0 8px rgba(255,255,255,0); }
  }
  .catch-lbl {
    font-size: 9px; font-weight: 800; letter-spacing: 0.7px;
    text-transform: uppercase; color: #FFFFFF;
  }

  /* Caught / sent feedback pill */
  .caught-pill {
    display: none;
    width: 100%; height: 100%;
    padding: 0 12px;
    align-items: center; justify-content: center; gap: 7px;
    animation: catchPop 220ms cubic-bezier(0.22, 1, 0.36, 1) forwards;
  }
  .portal.caught .caught-pill { display: flex; }
  @keyframes catchPop {
    from { opacity: 0; transform: scale(0.86); }
    to { opacity: 1; transform: scale(1); }
  }
  .chk {
    width: 20px; height: 20px; border-radius: 50%;
    background: rgba(255,255,255,0.24);
    display: flex; align-items: center; justify-content: center;
    flex-shrink: 0;
  }
  .caught-txt {
    font-size: 11.5px; font-weight: 700; color: #FFFFFF;
    white-space: nowrap; overflow: hidden; text-overflow: ellipsis;
  }
</style>
</head>
<body>
  <div id="portal" class="portal off" title="Drag files to screen edge to send via QuickDrop LAN">
    <div class="bar"><div class="bar-glow"></div></div>
    <div class="catch-zone">
      <div class="pulse-ring">
        <svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="#FFFFFF" stroke-width="2.8" stroke-linecap="round" stroke-linejoin="round">
          <path d="M12 19V5"></path><polyline points="5 12 12 5 19 12"></polyline>
        </svg>
      </div>
      <div class="catch-lbl">Drop</div>
    </div>
    <div class="caught-pill">
      <div class="chk">
        <svg width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="#FFFFFF" stroke-width="3.2" stroke-linecap="round" stroke-linejoin="round">
          <polyline points="20 6 9 17 4 12"></polyline>
        </svg>
      </div>
      <div id="caughtTxt" class="caught-txt">Sent!</div>
    </div>
  </div>
<script>
let targetId = '';
let targetName = '';
let onlineList = [];
let mode = 'idle'; // idle | hover | drag | caught
let resetTimer = null;
const portal = document.getElementById('portal');

function setMode(next) {
  if (mode === next) return;
  mode = next;
  portal.classList.toggle('drag', next === 'drag');
  portal.classList.toggle('caught', next === 'caught');
  if (typeof window.qdEdgeState === 'function') window.qdEdgeState(next);
}

function scheduleIdle(ms) {
  if (resetTimer) clearTimeout(resetTimer);
  resetTimer = setTimeout(() => setMode('idle'), ms);
}

portal.addEventListener('mouseenter', () => {
  if (mode === 'idle') {
    setMode('hover');
    loadTargets();
  }
});
portal.addEventListener('mouseleave', () => {
  if (mode === 'hover' || mode === 'drag') scheduleIdle(180);
});

async function loadTargets() {
  try {
    const r = await fetch('/local/api/state');
    const d = await r.json();
    onlineList = (d.devices || []).filter(x => x.online);
    if (onlineList.length > 0) {
      if (!onlineList.some(x => x.id === targetId)) targetId = onlineList[0].id;
      targetName = (onlineList.find(x => x.id === targetId) || onlineList[0]).name;
      portal.classList.remove('off');
    } else {
      targetId = '';
      targetName = '';
      portal.classList.add('off');
    }
  } catch (e) {}
}

async function uploadFiles(fileList) {
  if (!targetId) await loadTargets();
  if (resetTimer) clearTimeout(resetTimer);
  if (!targetId) {
    document.getElementById('caughtTxt').textContent = 'No device online';
    setMode('caught');
    scheduleIdle(1400);
    return;
  }
  const fd = new FormData();
  fd.append('device_id', targetId);
  for (const f of fileList) fd.append('files', f, f.name);
  document.getElementById('caughtTxt').textContent = 'Sending...';
  setMode('caught');
  try {
    const r = await fetch('/local/api/send-uploaded', { method: 'POST', body: fd });
    if (r.ok) {
      document.getElementById('caughtTxt').textContent = 'Sent to ' + targetName;
    } else {
      document.getElementById('caughtTxt').textContent = 'Send failed';
    }
  } catch (err) {
    document.getElementById('caughtTxt').textContent = 'Transfer error';
  }
  scheduleIdle(1400);
}

portal.addEventListener('dragenter', (e) => {
  e.preventDefault();
  if (resetTimer) clearTimeout(resetTimer);
  setMode('drag');
});
portal.addEventListener('dragover', (e) => {
  e.preventDefault();
  if (resetTimer) clearTimeout(resetTimer);
  setMode('drag');
});
portal.addEventListener('dragleave', (e) => {
  if (!portal.contains(e.relatedTarget) && mode === 'drag') scheduleIdle(160);
});
portal.addEventListener('drop', (e) => {
  e.preventDefault();
  if (e.dataTransfer && e.dataTransfer.files && e.dataTransfer.files.length) {
    uploadFiles(e.dataTransfer.files);
  } else {
    setMode('idle');
  }
});

loadTargets();
setInterval(loadTargets, 4000);
</script>
</body>
</html>`

const receivePreviewHTML = `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<title>QuickDrop Receive Preview</title>
<style>
  * { box-sizing: border-box; user-select: none; margin: 0; padding: 0; }
  html, body {
    width: 100%; height: 100%; overflow: hidden;
    background: #141416;
    color: #F5F5F7;
    font-family: -apple-system, BlinkMacSystemFont, "SF Pro Text", "Segoe UI Variable", "Segoe UI", system-ui, sans-serif;
    -webkit-font-smoothing: antialiased;
  }
  .card {
    width: 100%; height: 100%;
    padding: 13px;
    border-radius: 22px;
    border: 1.5px solid rgba(255,255,255,0.14);
    background: linear-gradient(180deg, #1C1C1E 0%, #111113 100%);
    display: flex; flex-direction: column; gap: 9px;
    transition: border-color 180ms ease, box-shadow 180ms ease;
    animation: popIn 220ms cubic-bezier(0.22, 1, 0.36, 1) forwards;
  }
  .card.live {
    border-color: #0A84FF;
    box-shadow: inset 0 0 0 1px rgba(10,132,255,0.35);
  }
  @keyframes popIn {
    from { opacity: 0; transform: scale(0.9); }
    to   { opacity: 1; transform: scale(1); }
  }
  .top { display: flex; align-items: center; justify-content: space-between; gap: 8px; }
  .badge { display: flex; align-items: center; gap: 7px; min-width: 0; }
  .badge img { width: 22px; height: 22px; border-radius: 6px; flex-shrink: 0; }
  .from { font-size: 11.5px; font-weight: 700; color: #30D158; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
  .card.live .from { color: #0A84FF; }
  .close-btn {
    width: 24px; height: 24px; border-radius: 50%; border: none;
    background: rgba(255,255,255,0.1); color: #F5F5F7; font-size: 13px; cursor: pointer;
    display: flex; align-items: center; justify-content: center; flex-shrink: 0;
  }
  .close-btn:hover { background: rgba(255,255,255,0.2); }
  .preview {
    flex: 1; min-height: 0;
    border-radius: 14px;
    background: #0A0A0C;
    border: 1px solid rgba(255,255,255,0.08);
    overflow: hidden;
    display: flex; align-items: center; justify-content: center;
    cursor: pointer;
    position: relative;
  }
  .preview img, .preview video { width: 100%; height: 100%; object-fit: cover; display: block; }
  .play-badge {
    position: absolute;
    width: 42px; height: 42px; border-radius: 50%;
    background: rgba(0,0,0,0.58);
    border: 1.5px solid rgba(255,255,255,0.85);
    display: flex; align-items: center; justify-content: center;
    pointer-events: none;
  }
  .live-pill {
    position: absolute;
    bottom: 8px; left: 50%; transform: translateX(-50%);
    padding: 4px 10px; border-radius: 99px;
    background: rgba(0,122,255,0.92); color: #FFFFFF;
    font-size: 10.5px; font-weight: 800; white-space: nowrap;
    box-shadow: 0 4px 12px rgba(0,0,0,0.35);
  }
  .file-box { text-align: center; padding: 12px; }
  .file-ico { font-size: 38px; margin-bottom: 6px; }
  .file-ext { font-size: 11px; font-weight: 800; color: #0A84FF; letter-spacing: 0.8px; text-transform: uppercase; }
  .meta { min-width: 0; }
  .fname { font-size: 12.5px; font-weight: 700; color: #FFFFFF; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
  .fsize { font-size: 11px; color: #98989D; margin-top: 1px; }
  .acts { display: flex; gap: 6px; }
  .btn {
    flex: 1; height: 31px; border-radius: 10px; border: 1px solid rgba(255,255,255,0.12);
    background: #2C2C2E; color: #F5F5F7; font-size: 11.5px; font-weight: 600; cursor: pointer;
  }
  .btn:hover { background: #3A3A3C; }
  .btn.pri { background: #0A84FF; border-color: #0A84FF; color: #FFFFFF; }
  .btn.pri:hover { background: #0071E3; }
</style>
</head>
<body>
  <div class="card" id="card">
    <div class="top">
      <div class="badge">
        <img src="/local/logo.png" alt="QD">
        <div class="from" id="fromLbl">QuickDrop LAN</div>
      </div>
      <button class="close-btn" onclick="closeCard()" title="Close">&times;</button>
    </div>
    <div class="preview" id="previewBox" onclick="openFile()" title="Click to open file">
      <div class="file-box">
        <div class="file-ico">&#128196;</div>
        <div class="file-ext" id="extLbl">FILE</div>
      </div>
    </div>
    <div class="meta">
      <div class="fname" id="fname">Ready</div>
      <div class="fsize" id="fsize"></div>
    </div>
    <div class="acts" id="actsRow">
      <button class="btn pri" onclick="openFile()">Open</button>
      <button class="btn" onclick="locateFile()">Folder</button>
      <button class="btn" id="copyBtn" style="display:none" onclick="copyImg()">Copy</button>
    </div>
  </div>
<script>
let item = null;
let lastItemId = '';
let lastHoverAt = 0;
let autoTimer = null;
const cardEl = document.getElementById('card');

function fmtSize(b) {
  if (!b) return '';
  if (b < 1024) return b + ' B';
  if (b < 1048576) return (b / 1024).toFixed(0) + ' KB';
  if (b < 1073741824) return (b / 1048576).toFixed(1) + ' MB';
  return (b / 1073741824).toFixed(2) + ' GB';
}

function closeCard() {
  if (autoTimer) { clearTimeout(autoTimer); autoTimer = null; }
  if (typeof window.qdClosePreview === 'function') window.qdClosePreview();
  else window.close();
}

function resetAutoClose(ms) {
  if (autoTimer) clearTimeout(autoTimer);
  autoTimer = setTimeout(closeCard, ms || 9500);
}

cardEl.addEventListener('mouseenter', () => { if (autoTimer) clearTimeout(autoTimer); });
cardEl.addEventListener('mouseleave', () => { if (!cardEl.classList.contains('live')) resetAutoClose(6500); });

function makePlayBadge() {
  const d = document.createElement('div');
  d.className = 'play-badge';
  d.innerHTML = '<svg width="18" height="18" viewBox="0 0 24 24" fill="#FFFFFF"><polygon points="6 4 20 12 6 20 6 4"></polygon></svg>';
  return d;
}

function makeFileFallback(fileName, isVideo) {
  const wrap = document.createElement('div');
  wrap.className = 'file-box';
  const ico = document.createElement('div');
  ico.className = 'file-ico';
  ico.textContent = isVideo ? String.fromCodePoint(0x1F3AC) : String.fromCodePoint(0x1F4C4);
  const extEl = document.createElement('div');
  extEl.className = 'file-ext';
  const parts = (fileName || '').split('.');
  extEl.textContent = parts.length > 1 ? parts.pop().slice(0, 8).toUpperCase() : 'FILE';
  wrap.appendChild(ico);
  wrap.appendChild(extEl);
  return wrap;
}

function isSafeB64(s) {
  return typeof s === 'string' && s.length > 0 && /^[A-Za-z0-9+/=]+$/.test(s);
}

function renderLiveHover(h) {
  cardEl.classList.add('live');
  if (autoTimer) { clearTimeout(autoTimer); autoTimer = null; }
  const isDrop = h.state === 'dropping';
  document.getElementById('fromLbl').textContent = (isDrop ? 'Receiving from ' : 'Live from ') + (h.device_name || 'Phone');
  document.getElementById('fname').textContent = h.file_name || 'Incoming Item';
  document.getElementById('fsize').textContent = isDrop ? 'Transferring over LAN...' : 'Release on phone edge to drop here';
  document.getElementById('actsRow').style.display = 'none';
  const box = document.getElementById('previewBox');
  box.textContent = '';
  if (isSafeB64(h.thumb_b64)) {
    const img = document.createElement('img');
    img.alt = 'Live';
    img.src = 'data:image/jpeg;base64,' + h.thumb_b64;
    box.appendChild(img);
    if (h.is_video) box.appendChild(makePlayBadge());
  } else {
    box.appendChild(makeFileFallback(h.file_name, h.is_video));
  }
  const pill = document.createElement('div');
  pill.className = 'live-pill';
  pill.textContent = isDrop ? 'Receiving...' : 'Release to Drop';
  box.appendChild(pill);
}

async function checkEdgeHover() {
  try {
    const r = await fetch('/local/api/edge-hover');
    if (!r.ok) return false;
    const h = await r.json();
    if (h && h.active) {
      if (h.updated_at !== lastHoverAt) {
        lastHoverAt = h.updated_at || Date.now();
        renderLiveHover(h);
      }
      return true;
    }
  } catch (e) {}
  return false;
}

async function loadItem() {
  if (await checkEdgeHover()) return;
  try {
    const r = await fetch('/local/api/last-received');
    if (!r.ok) return;
    const next = await r.json();
    if (next.id && next.id === lastItemId && !cardEl.classList.contains('live')) return;
    item = next;
    lastItemId = next.id || '';
    cardEl.classList.remove('live');
    document.getElementById('actsRow').style.display = 'flex';
    document.getElementById('fromLbl').textContent = 'From ' + (item.device_name || 'Device');
    document.getElementById('fname').textContent = item.file_name || 'Received File';
    document.getElementById('fsize').textContent = fmtSize(item.size) + (item.timestamp ? ' • ' + item.timestamp : '');
    const box = document.getElementById('previewBox');
    box.textContent = '';
    if (item.is_image) {
      const img = document.createElement('img');
      img.alt = 'Preview';
      img.src = '/local/api/preview-thumb?t=' + Date.now();
      box.appendChild(img);
      document.getElementById('copyBtn').style.display = 'inline-block';
      document.getElementById('copyBtn').textContent = 'Copy';
    } else if (item.is_video) {
      if (isSafeB64(item.thumb_b64)) {
        const img = document.createElement('img');
        img.alt = 'Video';
        img.src = 'data:image/jpeg;base64,' + item.thumb_b64;
        box.appendChild(img);
      } else {
        const vid = document.createElement('video');
        vid.src = '/local/api/preview-media?t=' + Date.now() + '#t=0.1';
        vid.muted = true;
        vid.preload = 'metadata';
        vid.playsInline = true;
        box.appendChild(vid);
      }
      box.appendChild(makePlayBadge());
      document.getElementById('copyBtn').style.display = 'none';
    } else {
      box.appendChild(makeFileFallback(item.file_name, false));
      document.getElementById('copyBtn').style.display = 'none';
    }
    resetAutoClose(9500);
  } catch (e) {}
}

async function openFile() {
  if (cardEl.classList.contains('live') || !item || !item.final_path) return;
  await fetch('/local/api/open-file', { method: 'POST', headers: {'Content-Type':'application/json'}, body: JSON.stringify({ path: item.final_path }) });
  closeCard();
}

async function locateFile() {
  if (cardEl.classList.contains('live') || !item || !item.final_path) return;
  await fetch('/local/api/locate-file', { method: 'POST', headers: {'Content-Type':'application/json'}, body: JSON.stringify({ path: item.final_path }) });
  closeCard();
}

async function copyImg() {
  if (!item || !item.final_path) return;
  const r = await fetch('/local/api/copy-image', { method: 'POST', headers: {'Content-Type':'application/json'}, body: JSON.stringify({ path: item.final_path }) });
  if (r.ok) {
    document.getElementById('copyBtn').textContent = 'Copied!';
    setTimeout(closeCard, 700);
  }
}

function connectLiveWS() {
  try {
    const ws = new WebSocket('ws://' + location.host + '/ws');
    ws.onmessage = (ev) => {
      try {
        const msg = JSON.parse(ev.data);
        if (msg && msg.type === 'edge_hover') {
          if (msg.status === 'cancel') {
            lastHoverAt = 0;
            closeCard();
          } else {
            checkEdgeHover();
          }
        } else if (msg && msg.status === 'completed') {
          loadItem();
        }
      } catch (e) {}
    };
    ws.onclose = () => setTimeout(connectLiveWS, 1500);
  } catch (e) {}
}
document.addEventListener('visibilitychange', () => { if (!document.hidden) loadItem(); });
window.addEventListener('focus', loadItem);
loadItem();
connectLiveWS();
setInterval(checkEdgeHover, 250);
setInterval(loadItem, 900);
</script>
</body>
</html>`
