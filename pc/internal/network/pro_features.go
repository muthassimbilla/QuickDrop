package network

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	qrcode "github.com/skip2/go-qrcode"

	"quickdrop-pc/internal/config"
	"quickdrop-pc/internal/platform"
	"quickdrop-pc/internal/storage"
)

var (
	buildVersion = "v1.5.4"
	buildRepo    = ""
)

func SetBuildMeta(ver, repo string) {
	if ver != "" {
		buildVersion = ver
	}
	if repo != "" {
		buildRepo = repo
	}
}

type WebShareFile struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Path string `json:"path"`
	Size int64  `json:"size"`
}

type OtpEntry struct {
	Code       string `json:"code"`
	Sender     string `json:"sender"`
	Preview    string `json:"preview"`
	DeviceName string `json:"device_name"`
	ReceivedAt string `json:"received_at"`
}

type proState struct {
	mu            sync.RWMutex
	wsActive      bool
	wsToken       string
	wsFiles       []WebShareFile
	wsPublicURL   string
	wsTunnelBusy  bool
	wsTunnelErr   string
	wsTunnelCmd   *exec.Cmd
	wsPin         string
	wsExpiresAt   time.Time
	wsExpireTimer *time.Timer
	lastSyncClip  string
	lastSyncAt    time.Time
	latestOtp     *OtpEntry
}

var pro = &proState{}

func randHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%x", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}

func (s *Server) registerProRoutes(mux *http.ServeMux) {
	// Transfer Queue Control
	mux.HandleFunc("/local/api/transfers/clear", s.handleLocalClearTransfers)
	mux.HandleFunc("/local/api/transfers/cancel", s.handleLocalCancelTransfer)
	mux.HandleFunc("/local/api/transfers/resume", s.handleLocalResumeTransfer)

	// Web Share Mode (LAN + Optional Public Internet Tunnel)
	mux.HandleFunc("/local/api/webshare/status", s.handleLocalWebShareStatus)
	mux.HandleFunc("/local/api/webshare/start", s.handleLocalWebShareStart)
	mux.HandleFunc("/local/api/webshare/stop", s.handleLocalWebShareStop)
	mux.HandleFunc("/local/api/webshare/add-files", s.handleLocalWebShareAddFiles)
	mux.HandleFunc("/local/api/webshare/tunnel", s.handleLocalWebShareTunnel)
	mux.HandleFunc("/local/api/webshare/security", s.handleLocalWebShareSecurity)
	mux.HandleFunc("/local/api/webshare/qr.png", s.handleLocalWebShareQR)
	mux.HandleFunc("/share/", s.handlePublicWebShare)

	// Wireless Phone File Browser
	mux.HandleFunc("/local/api/phone/list", s.handleLocalPhoneList)
	mux.HandleFunc("/local/api/phone/pull", s.handleLocalPhonePull)


	// PC-to-PC Direct Pairing
	mux.HandleFunc("/local/api/nearby-pcs", s.handleLocalNearbyPCs)
	mux.HandleFunc("/local/api/pair-pc", s.handleLocalPairPC)

	// GitHub Auto-Update Checker
	mux.HandleFunc("/local/api/check-update", s.handleLocalCheckUpdate)
	mux.HandleFunc("/local/api/open-url", s.handleLocalOpenURL)
	mux.HandleFunc("/local/api/open-hub", s.handleLocalOpenHub)
	mux.HandleFunc("/local/api/quick-send/pending", s.handleLocalQuickSendPending)
	mux.HandleFunc("/local/api/quick-send/commit", s.handleLocalQuickSendCommit)
}

// ---------------------------------------------------------------------------
// 1. Transfer Queue Control (Cancel & Clear History)
// ---------------------------------------------------------------------------
func (s *Server) handleLocalClearTransfers(w http.ResponseWriter, r *http.Request) {
	removed := s.resumer.ClearHistory()
	writeJSON(w, http.StatusOK, map[string]any{"status": "cleared", "removed": removed})
}

func (s *Server) handleLocalResumeTransfer(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.ID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Transfer ID is required."})
		return
	}
	if err := s.ResumeOutboundTransfer(req.ID); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "resuming"})
}

func (s *Server) handleLocalCancelTransfer(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.ID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Transfer ID is required."})
		return
	}
	ok := s.resumer.Cancel(req.ID)
	writeJSON(w, http.StatusOK, map[string]any{"status": "cancelled", "ok": ok})
}

// ---------------------------------------------------------------------------
// 2. Auto Two-Way Clipboard Sync (Loop-Safe)
// ---------------------------------------------------------------------------
func MarkSyncedClipboard(text string) {
	pro.mu.Lock()
	pro.lastSyncClip = strings.TrimSpace(text)
	pro.lastSyncAt = time.Now()
	pro.mu.Unlock()
}

func (s *Server) StartClipboardWatcher() {
	go func() {
		lastSeen := ""
		if cur, err := platform.ReadClipboard(); err == nil {
			lastSeen = strings.TrimSpace(cur)
		}
		ticker := time.NewTicker(1500 * time.Millisecond)
		defer ticker.Stop()
		for range ticker.C {
			c := s.cfg.Get()
			if !c.AutoSyncClipboard {
				continue
			}
			cur, err := platform.ReadClipboard()
			if err != nil {
				continue
			}
			cur = strings.TrimSpace(cur)
			if cur == "" || cur == lastSeen || len(cur) > 65536 {
				continue
			}
			lastSeen = cur

			pro.mu.RLock()
			isEcho := (cur == pro.lastSyncClip && time.Since(pro.lastSyncAt) < 12*time.Second)
			pro.mu.RUnlock()
			if isEcho {
				continue
			}

			online := s.discovery.OnlinePeers()
			for devID := range online {
				if _, paired := c.TrustedDevices[devID]; paired {
					go func(id, txt string) {
						_ = s.SendTextToDevice(id, txt)
					}(devID, cur)
				}
			}
		}
	}()
}

// ---------------------------------------------------------------------------
// 3. Web Share Mode (Local Wi-Fi + Optional Free Public Internet Tunnel)
// ---------------------------------------------------------------------------
func (s *Server) webShareLocalURL() string {
	pro.mu.RLock()
	tok := pro.wsToken
	active := pro.wsActive
	pro.mu.RUnlock()
	if !active || tok == "" {
		return ""
	}
	ips := GetLocalIPs()
	ip := "127.0.0.1"
	if len(ips) > 0 {
		ip = ips[0]
	}
	return fmt.Sprintf("http://%s:%d/share/%s", ip, s.cfg.Get().Port, tok)
}

func (s *Server) StopWebShare() {
	pro.mu.Lock()
	pro.wsActive = false
	pro.wsToken = ""
	pro.wsFiles = nil
	pro.wsPublicURL = ""
	pro.wsTunnelBusy = false
	pro.wsTunnelErr = ""
	pro.wsPin = ""
	pro.wsExpiresAt = time.Time{}
	if pro.wsExpireTimer != nil {
		pro.wsExpireTimer.Stop()
		pro.wsExpireTimer = nil
	}
	if pro.wsTunnelCmd != nil && pro.wsTunnelCmd.Process != nil {
		_ = pro.wsTunnelCmd.Process.Kill()
		pro.wsTunnelCmd = nil
	}
	pro.mu.Unlock()
}

func (s *Server) applyWebShareSecurityLocked(pin string, expireMinutes int) {
	pro.wsPin = strings.TrimSpace(pin)
	if pro.wsExpireTimer != nil {
		pro.wsExpireTimer.Stop()
		pro.wsExpireTimer = nil
	}
	if expireMinutes > 0 {
		dur := time.Duration(expireMinutes) * time.Minute
		pro.wsExpiresAt = time.Now().Add(dur)
		tok := pro.wsToken
		pro.wsExpireTimer = time.AfterFunc(dur, func() {
			pro.mu.RLock()
			same := pro.wsActive && pro.wsToken == tok
			pro.mu.RUnlock()
			if same {
				s.StopWebShare()
				platform.ShowNotification("Web Share Expired", "Your temporary Web Share link has expired and stopped automatically.")
				s.broadcast(map[string]any{"type": "paired"})
			}
		})
	} else {
		pro.wsExpiresAt = time.Time{}
	}
}

func (s *Server) handleLocalWebShareStatus(w http.ResponseWriter, r *http.Request) {
	pro.mu.RLock()
	active := pro.wsActive
	tok := pro.wsToken
	files := append([]WebShareFile(nil), pro.wsFiles...)
	pub := pro.wsPublicURL
	busy := pro.wsTunnelBusy
	terr := pro.wsTunnelErr
	pin := pro.wsPin
	expAt := pro.wsExpiresAt
	pro.mu.RUnlock()

	if active && !expAt.IsZero() && time.Now().After(expAt) {
		s.StopWebShare()
		active = false
		tok = ""
		files = nil
		pub = ""
		pin = ""
		expAt = time.Time{}
	}

	localURL := ""
	publicShareURL := ""
	if active && tok != "" {
		localURL = s.webShareLocalURL()
		if pub != "" {
			publicShareURL = strings.TrimRight(pub, "/") + "/share/" + tok
		}
	}
	remSec := 0
	expStr := ""
	if active && !expAt.IsZero() {
		expStr = expAt.Format(time.RFC3339)
		remSec = int(time.Until(expAt).Seconds())
		if remSec < 0 {
			remSec = 0
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"active":        active,
		"local_url":     localURL,
		"public_url":    publicShareURL,
		"tunnel_busy":   busy,
		"tunnel_err":    terr,
		"pin":           pin,
		"expires_at":    expStr,
		"remaining_sec": remSec,
		"files":         files,
	})
}

func (s *Server) handleLocalWebShareStart(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Pin           string `json:"pin"`
		ExpireMinutes int    `json:"expire_minutes"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)

	pro.mu.Lock()
	if !pro.wsActive {
		pro.wsActive = true
		pro.wsToken = randHex(6)
		pro.wsTunnelErr = ""
	}
	s.applyWebShareSecurityLocked(req.Pin, req.ExpireMinutes)
	pro.mu.Unlock()
	s.handleLocalWebShareStatus(w, r)
}

func (s *Server) handleLocalWebShareSecurity(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "Method not allowed."})
		return
	}
	var req struct {
		Pin           string `json:"pin"`
		ExpireMinutes int    `json:"expire_minutes"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid security settings."})
		return
	}
	pro.mu.Lock()
	if pro.wsActive {
		s.applyWebShareSecurityLocked(req.Pin, req.ExpireMinutes)
	}
	pro.mu.Unlock()
	s.handleLocalWebShareStatus(w, r)
}

func (s *Server) handleLocalWebShareStop(w http.ResponseWriter, r *http.Request) {
	s.StopWebShare()
	s.handleLocalWebShareStatus(w, r)
}

func (s *Server) handleLocalWebShareAddFiles(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseMultipartForm(128 << 20); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Failed to read shared files."})
		return
	}
	fhs := r.MultipartForm.File["files"]
	if len(fhs) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "No files selected."})
		return
	}
	shareDir := filepath.Join(os.TempDir(), "quickdrop_webshare")
	_ = os.MkdirAll(shareDir, 0o755)

	pro.mu.Lock()
	if !pro.wsActive {
		pro.wsActive = true
		pro.wsToken = randHex(6)
	}
	for _, fh := range fhs {
		src, err := fh.Open()
		if err != nil {
			continue
		}
		id := randHex(4)
		safeName := filepath.Base(fh.Filename)
		dstPath := filepath.Join(shareDir, id+"_"+safeName)
		dst, err := os.Create(dstPath)
		if err != nil {
			_ = src.Close()
			continue
		}
		n, _ := io.Copy(dst, src)
		_ = dst.Close()
		_ = src.Close()
		pro.wsFiles = append(pro.wsFiles, WebShareFile{ID: id, Name: safeName, Path: dstPath, Size: n})
	}
	pro.mu.Unlock()
	s.handleLocalWebShareStatus(w, r)
}

func (s *Server) handleLocalWebShareQR(w http.ResponseWriter, r *http.Request) {
	pro.mu.RLock()
	active := pro.wsActive
	tok := pro.wsToken
	pub := pro.wsPublicURL
	pro.mu.RUnlock()

	if !active || tok == "" {
		http.Error(w, "Web Share is not active", http.StatusNotFound)
		return
	}
	target := s.webShareLocalURL()
	if r.URL.Query().Get("mode") == "public" && pub != "" {
		target = strings.TrimRight(pub, "/") + "/share/" + tok
	}
	png, err := qrcode.Encode(target, qrcode.Medium, 220)
	if err != nil {
		http.Error(w, "QR error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	_, _ = w.Write(png)
}

func ensureCloudflaredBinary() (string, error) {
	if p, err := exec.LookPath("cloudflared"); err == nil {
		return p, nil
	}
	base := os.Getenv("LOCALAPPDATA")
	if base == "" {
		base = os.TempDir()
	}
	dir := filepath.Join(base, "QuickDropLAN")
	_ = os.MkdirAll(dir, 0o755)
	exeName := "cloudflared"
	dlURL := "https://github.com/cloudflare/cloudflared/releases/latest/download/cloudflared-linux-amd64"
	if runtime.GOOS == "windows" {
		exeName = "cloudflared.exe"
		dlURL = "https://github.com/cloudflare/cloudflared/releases/latest/download/cloudflared-windows-amd64.exe"
	}
	target := filepath.Join(dir, exeName)
	if fi, err := os.Stat(target); err == nil && fi.Size() > 1024*1024 {
		return target, nil
	}
	client := &http.Client{Timeout: 90 * time.Second}
	resp, err := client.Get(dlURL)
	if err != nil {
		return "", fmt.Errorf("failed to download cloudflared tunnel helper: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download returned HTTP %d", resp.StatusCode)
	}
	tmp := target + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return "", err
	}
	_, err = io.Copy(f, resp.Body)
	_ = f.Close()
	if err != nil {
		_ = os.Remove(tmp)
		return "", err
	}
	_ = os.Chmod(tmp, 0o755)
	if err := os.Rename(tmp, target); err != nil {
		return "", err
	}
	return target, nil
}

func (s *Server) handleLocalWebShareTunnel(w http.ResponseWriter, r *http.Request) {
	pro.mu.Lock()
	if !pro.wsActive {
		pro.wsActive = true
		pro.wsToken = randHex(6)
	}
	if pro.wsPublicURL != "" || pro.wsTunnelBusy {
		pro.mu.Unlock()
		s.handleLocalWebShareStatus(w, r)
		return
	}
	pro.wsTunnelBusy = true
	pro.wsTunnelErr = ""
	pro.mu.Unlock()

	port := s.cfg.Get().Port
	go func() {
		bin, err := ensureCloudflaredBinary()
		if err != nil {
			pro.mu.Lock()
			pro.wsTunnelBusy = false
			pro.wsTunnelErr = err.Error()
			pro.mu.Unlock()
			return
		}
		cmd := exec.Command(bin, "tunnel", "--url", fmt.Sprintf("http://127.0.0.1:%d", port), "--no-autoupdate")
		platform.HideCmdWindow(cmd)
		stderr, err := cmd.StderrPipe()
		if err != nil {
			pro.mu.Lock()
			pro.wsTunnelBusy = false
			pro.wsTunnelErr = err.Error()
			pro.mu.Unlock()
			return
		}
		if err := cmd.Start(); err != nil {
			pro.mu.Lock()
			pro.wsTunnelBusy = false
			pro.wsTunnelErr = err.Error()
			pro.mu.Unlock()
			return
		}
		pro.mu.Lock()
		pro.wsTunnelCmd = cmd
		pro.mu.Unlock()

		reURL := regexp.MustCompile(`https://[a-zA-Z0-9\-]+\.trycloudflare\.com`)
		sc := bufio.NewScanner(stderr)
		found := false
		for sc.Scan() {
			line := sc.Text()
			if m := reURL.FindString(line); m != "" && !found {
				found = true
				pro.mu.Lock()
				pro.wsPublicURL = m
				pro.wsTunnelBusy = false
				pro.mu.Unlock()
			}
		}
		if !found {
			pro.mu.Lock()
			pro.wsTunnelBusy = false
			if pro.wsActive && pro.wsPublicURL == "" {
				pro.wsTunnelErr = "Could not establish public tunnel. Check your internet connection."
			}
			pro.mu.Unlock()
		}
	}()

	s.handleLocalWebShareStatus(w, r)
}

func (s *Server) handlePublicWebShare(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/share/"), "/")
	if len(parts) == 0 || parts[0] == "" {
		http.Error(w, "Invalid share link", http.StatusNotFound)
		return
	}
	tok := parts[0]

	pro.mu.RLock()
	active := pro.wsActive && pro.wsToken == tok
	files := append([]WebShareFile(nil), pro.wsFiles...)
	pin := pro.wsPin
	expAt := pro.wsExpiresAt
	pro.mu.RUnlock()
	if active && !expAt.IsZero() && time.Now().After(expAt) {
		s.StopWebShare()
		active = false
	}
	if !active {
		http.Error(w, "This QuickDrop Web Share link has expired or been stopped.", http.StatusGone)
		return
	}

	// POST /share/<tok>/unlock — verify PIN and issue session cookie
	if len(parts) >= 2 && parts[1] == "unlock" && r.Method == http.MethodPost {
		var ureq struct {
			Pin string `json:"pin"`
		}
		_ = json.NewDecoder(r.Body).Decode(&ureq)
		if pin != "" && strings.TrimSpace(ureq.Pin) != pin {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Incorrect PIN or password."})
			return
		}
		http.SetCookie(w, &http.Cookie{
			Name:     "qd_ws_" + tok,
			Value:    pin,
			Path:     "/share/" + tok,
			HttpOnly: true,
			SameSite: http.SameSiteLaxMode,
			MaxAge:   86400,
		})
		writeJSON(w, http.StatusOK, map[string]string{"status": "unlocked"})
		return
	}

	// Enforce PIN lock on page, downloads, and uploads
	if pin != "" {
		authorized := false
		if ck, err := r.Cookie("qd_ws_" + tok); err == nil && ck.Value == pin {
			authorized = true
		} else if r.URL.Query().Get("pin") == pin || r.Header.Get("X-Share-Pin") == pin {
			authorized = true
		}
		if !authorized {
			if len(parts) >= 2 && (parts[1] == "download" || parts[1] == "upload") {
				writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "PIN required to access this share."})
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(fmt.Sprintf(webSharePinHTML, html.EscapeString(s.cfg.Get().DeviceName), tok)))
			return
		}
	}

	// GET /share/<tok>/download/<id>
	if len(parts) >= 3 && parts[1] == "download" {
		fid := parts[2]
		for _, f := range files {
			if f.ID == fid {
				w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, f.Name))
				http.ServeFile(w, r, f.Path)
				return
			}
		}
		http.Error(w, "File not found", http.StatusNotFound)
		return
	}

	// POST /share/<tok>/upload
	if len(parts) >= 2 && parts[1] == "upload" && r.Method == http.MethodPost {
		if err := r.ParseMultipartForm(128 << 20); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Upload failed"})
			return
		}
		c := s.cfg.Get()
		uploaded := 0
		for _, fh := range r.MultipartForm.File["files"] {
			src, err := fh.Open()
			if err != nil {
				continue
			}
			finalPath, err := storage.ResolveDestination(c.SaveDir, filepath.Base(fh.Filename), "", false, c.AutoOrganize, c.DuplicatePolicy)
			if err != nil {
				_ = src.Close()
				continue
			}
			_ = os.MkdirAll(filepath.Dir(finalPath), 0o755)
			dst, err := os.Create(finalPath)
			if err != nil {
				_ = src.Close()
				continue
			}
			n, _ := io.Copy(dst, src)
			_ = dst.Close()
			_ = src.Close()
			uploaded++
			s.resumer.RecordCompletedReceive(storage.TransferState{
				ID:            "web-" + randHex(5),
				DeviceID:      "web-guest",
				DeviceName:    "Web Browser",
				FileName:      filepath.Base(finalPath),
				TotalSize:     n,
				ReceivedBytes: n,
				FinalPath:     finalPath,
			})
		}
		if uploaded > 0 {
			platform.ShowNotification("Web Share Upload", fmt.Sprintf("Received %d file(s) from Web Browser.", uploaded))
			s.broadcast(map[string]any{"type": "paired"})
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "count": uploaded})
		return
	}

	// Render clean, standalone browser page for downloading shared files & uploading to PC
	var listHTML strings.Builder
	if len(files) == 0 {
		listHTML.WriteString(`<div class="empty">No PC files shared yet — you can upload files to this PC below.</div>`)
	} else {
		for _, f := range files {
			listHTML.WriteString(fmt.Sprintf(
				`<div class="frow"><div class="fname">%s <small>(%s)</small></div><a class="btn" href="/share/%s/download/%s">Download</a></div>`,
				html.EscapeString(f.Name), formatBytes(f.Size), tok, f.ID,
			))
		}
	}
	expBanner := ""
	if !expAt.IsZero() {
		rem := int(time.Until(expAt).Seconds())
		if rem < 0 {
			rem = 0
		}
		expBanner = fmt.Sprintf(`<div class="exp-badge" id="expBadge" data-sec="%d">Link expires soon</div>`, rem)
	}
	page := fmt.Sprintf(webShareGuestHTML, html.EscapeString(s.cfg.Get().DeviceName), expBanner, listHTML.String(), tok)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte(page))
}

const webShareGuestHTML = `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>QuickDrop Web Share</title>
<style>
body{margin:0;padding:18px;font-family:system-ui,-apple-system,sans-serif;background:#0B0F1A;color:#F1F5F9;}
.wrap{max-width:520px;margin:0 auto;}
.card{background:#131A2B;border:1px solid #25314B;border-radius:14px;padding:16px;margin-bottom:14px;}
h2{margin:0 0 4px;font-size:18px;} p{margin:0 0 12px;color:#94A3B8;font-size:13px;}
.frow{display:flex;align-items:center;justify-content:space-between;gap:10px;padding:10px 0;border-bottom:1px solid #1E2940;}
.frow:last-child{border-bottom:none;}
.fname{font-size:13.5px;font-weight:600;word-break:break-all;} .fname small{color:#94A3B8;font-weight:400;}
.btn{display:inline-block;padding:7px 13px;border-radius:8px;background:#6366F1;color:#fff;text-decoration:none;font-size:12.5px;font-weight:700;border:none;cursor:pointer;}
.empty{color:#94A3B8;font-size:13px;padding:8px 0;}
#upMsg{margin-top:8px;font-size:12.5px;color:#34D399;font-weight:600;}
.exp-badge{display:inline-block;margin-bottom:10px;padding:4px 10px;border-radius:99px;background:rgba(245,158,11,0.16);color:#FBBF24;font-size:12px;font-weight:700;}
</style>
</head>
<body><div class="wrap">
  <div class="card">
    <h2>QuickDrop Web Share</h2>
    <p>Connected to <strong>%s</strong> — no app needed.</p>
    %s
    %s
  </div>
  <div class="card">
    <h2>Send Files to PC</h2>
    <p>Choose any photos, videos, or files from your device to upload directly.</p>
    <input type="file" id="fi" multiple style="margin-bottom:10px;width:100%%;color:#CBD5E1;">
    <button class="btn" onclick="doUp()">Upload to PC</button>
    <div id="upMsg"></div>
  </div>
</div>
<script>
async function doUp(){
  const inp = document.getElementById('fi');
  if(!inp.files.length){ document.getElementById('upMsg').textContent='Select at least one file.'; return; }
  const fd = new FormData();
  for(const f of inp.files) fd.append('files', f);
  document.getElementById('upMsg').textContent='Uploading...';
  const r = await fetch('/share/%s/upload', {method:'POST', body:fd});
  if(r.ok){ const d = await r.json(); document.getElementById('upMsg').textContent='Uploaded ' + d.count + ' file(s) to PC!'; inp.value=''; }
  else { document.getElementById('upMsg').textContent='Upload failed.'; }
}
(function(){
  const b = document.getElementById('expBadge');
  if(!b) return;
  let sec = parseInt(b.getAttribute('data-sec') || '0', 10);
  function tick(){
    if(sec <= 0){ b.textContent = 'Link expired'; return; }
    const h = Math.floor(sec / 3600), m = Math.floor((sec %% 3600) / 60), s = sec %% 60;
    b.textContent = 'Expires in ' + (h > 0 ? h + 'h ' : '') + String(m).padStart(2,'0') + ':' + String(s).padStart(2,'0');
    sec--; setTimeout(tick, 1000);
  }
  tick();
})();
</script></body></html>`

const webSharePinHTML = `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>QuickDrop Web Share — Locked</title>
<style>
body{margin:0;padding:20px;min-height:100vh;display:flex;align-items:center;justify-content:center;font-family:system-ui,-apple-system,sans-serif;background:#0B0F1A;color:#F1F5F9;box-sizing:border-box;}
.card{width:100%%;max-width:360px;background:#131A2B;border:1px solid #25314B;border-radius:16px;padding:22px;text-align:center;}
h2{margin:0 0 6px;font-size:18px;} p{margin:0 0 16px;color:#94A3B8;font-size:13px;}
input{width:100%%;box-sizing:border-box;height:42px;padding:0 12px;border-radius:10px;border:1px solid #334155;background:#0B0F1A;color:#F8FAFC;font-size:16px;text-align:center;letter-spacing:3px;outline:none;margin-bottom:12px;}
input:focus{border-color:#6366F1;}
.btn{width:100%%;height:40px;border-radius:10px;border:none;background:#6366F1;color:#fff;font-size:14px;font-weight:700;cursor:pointer;}
#err{margin-top:10px;font-size:12.5px;color:#F87171;min-height:18px;}
</style>
</head>
<body>
<div class="card">
  <h2>PIN Protected Share</h2>
  <p>Enter the PIN or password for <strong>%s</strong> to unlock files.</p>
  <input id="pinInp" type="password" inputmode="text" placeholder="Enter PIN" autofocus onkeydown="if(event.key==='Enter')unlock()">
  <button class="btn" onclick="unlock()">Unlock Share</button>
  <div id="err"></div>
</div>
<script>
async function unlock(){
  const pin = document.getElementById('pinInp').value.trim();
  if(!pin){ document.getElementById('err').textContent='Please enter the PIN.'; return; }
  const r = await fetch('/share/%s/unlock', {method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify({pin})});
  if(r.ok){ location.reload(); }
  else { document.getElementById('err').textContent='Incorrect PIN. Try again.'; }
}
</script>
</body></html>`

// ---------------------------------------------------------------------------
// 4. Wireless Phone File Browser (Browse & Pull Phone Files from PC)
// ---------------------------------------------------------------------------
func (s *Server) handleLocalPhoneList(w http.ResponseWriter, r *http.Request) {
	devID := r.URL.Query().Get("device_id")
	subPath := r.URL.Query().Get("path")
	if err := s.EnsureDeviceOnline(devID); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
		return
	}
	c := s.cfg.Get()
	dev := c.TrustedDevices[devID]
	baseURL, _ := s.discovery.ResolvePeerAddr(dev.ID, dev.LastIP, dev.LastPort)
	if baseURL == "" {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "Phone is offline."})
		return
	}
	req, _ := http.NewRequest(http.MethodGet, baseURL+"/api/files/list?path="+url.QueryEscape(subPath), nil)
	req.Header.Set("X-Device-ID", c.DeviceID)
	req.Header.Set("X-Auth-Token", dev.Token)
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "Could not browse phone: " + err.Error()})
		return
	}
	defer resp.Body.Close()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

func (s *Server) handleLocalPhonePull(w http.ResponseWriter, r *http.Request) {
	var reqBody struct {
		DeviceID string `json:"device_id"`
		Path     string `json:"path"`
		Name     string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&reqBody); err != nil || reqBody.DeviceID == "" || reqBody.Path == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Device and phone file path are required."})
		return
	}
	if err := s.EnsureDeviceOnline(reqBody.DeviceID); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
		return
	}
	c := s.cfg.Get()
	dev := c.TrustedDevices[reqBody.DeviceID]
	baseURL, _ := s.discovery.ResolvePeerAddr(dev.ID, dev.LastIP, dev.LastPort)
	if baseURL == "" {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "Phone is offline."})
		return
	}
	req, _ := http.NewRequest(http.MethodGet, baseURL+"/api/files/download?path="+url.QueryEscape(reqBody.Path), nil)
	req.Header.Set("X-Device-ID", c.DeviceID)
	req.Header.Set("X-Auth-Token", dev.Token)
	client := &http.Client{Timeout: 5 * time.Minute}
	resp, err := client.Do(req)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "Download failed: " + err.Error()})
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		writeJSON(w, resp.StatusCode, map[string]string{"error": "Phone refused file download."})
		return
	}
	fname := reqBody.Name
	if fname == "" {
		fname = filepath.Base(reqBody.Path)
	}
	finalPath, err := storage.ResolveDestination(c.SaveDir, fname, "", false, c.AutoOrganize, c.DuplicatePolicy)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	_ = os.MkdirAll(filepath.Dir(finalPath), 0o755)
	dst, err := os.Create(finalPath)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	n, err := io.Copy(dst, resp.Body)
	_ = dst.Close()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	s.resumer.RecordCompletedReceive(storage.TransferState{
		ID:            "pull-" + randHex(5),
		DeviceID:      dev.ID,
		DeviceName:    dev.Name,
		FileName:      filepath.Base(finalPath),
		TotalSize:     n,
		ReceivedBytes: n,
		FinalPath:     finalPath,
	})
	platform.ShowNotification("Downloaded from Phone", fmt.Sprintf("Saved %s from %s.", filepath.Base(finalPath), dev.Name))
	s.broadcast(map[string]any{"type": "paired"})
	writeJSON(w, http.StatusOK, map[string]any{"status": "saved", "path": finalPath, "size": n})
}

// ---------------------------------------------------------------------------
// 5. Phone OTP-Only Mirror (Instant Compact Popup + 1-Click Copy)
// ---------------------------------------------------------------------------
func (s *Server) handleReceiveOTP(w http.ResponseWriter, r *http.Request) {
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
		Code    string `json:"code"`
		Sender  string `json:"sender"`
		Preview string `json:"preview"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.Code) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "OTP code is required."})
		return
	}
	c := s.cfg.Get()
	devName := devID
	if d, exists := c.TrustedDevices[devID]; exists {
		devName = d.Name
	}
	entry := &OtpEntry{
		Code:       strings.TrimSpace(req.Code),
		Sender:     strings.TrimSpace(req.Sender),
		Preview:    strings.TrimSpace(req.Preview),
		DeviceName: devName,
		ReceivedAt: time.Now().Format("15:04:05"),
	}
	pro.mu.Lock()
	pro.latestOtp = entry
	pro.mu.Unlock()

	if c.AutoCopyText {
		MarkSyncedClipboard(entry.Code)
		_ = platform.WriteClipboard(entry.Code)
	}
	s.broadcast(map[string]any{"type": "otp", "otp": entry})
	if c.OtpMirrorPopup {
		_ = platform.OpenCompactPopup(fmt.Sprintf("http://127.0.0.1:%d/local/otp", c.Port), 320, 195)
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "received"})
}

func (s *Server) handleLocalOTPLatest(w http.ResponseWriter, r *http.Request) {
	pro.mu.RLock()
	entry := pro.latestOtp
	pro.mu.RUnlock()
	if entry == nil {
		writeJSON(w, http.StatusOK, map[string]any{"empty": true})
		return
	}
	writeJSON(w, http.StatusOK, entry)
}

func (s *Server) handleLocalOTPPage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(renderThemedHTML(otpPopupHTML))
}

const otpPopupHTML = `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8"><title>QuickDrop OTP</title>
<style>
:root{color-scheme:light;--bg:#F5F7FB;--card:#FFFFFF;--border:#DCE2EE;--text:#0F172A;--muted:#64748B;--accent:#4F46E5;--ok:#10B981;}
html.dark{color-scheme:dark;--bg:#0B0F1A;--card:#131A2B;--border:#25314B;--text:#F1F5F9;--muted:#94A3B8;--accent:#6366F1;--ok:#34D399;}
*{box-sizing:border-box;margin:0;padding:0;user-select:none;}
body{height:100vh;display:flex;align-items:center;justify-content:center;background:var(--bg);color:var(--text);font-family:"Segoe UI Variable","Segoe UI",system-ui,sans-serif;padding:12px;}
.box{width:100%;background:var(--card);border:1px solid var(--border);border-radius:10px;padding:14px;text-align:center;}
.meta{font-size:11.5px;color:var(--muted);margin-bottom:6px;}
.code{font-size:28px;font-weight:800;letter-spacing:4px;color:var(--accent);margin:6px 0 8px;user-select:text;}
.prev{font-size:11px;color:var(--muted);margin-bottom:10px;overflow:hidden;text-overflow:ellipsis;white-space:nowrap;}
.row{display:flex;gap:8px;justify-content:center;}
.btn{height:30px;padding:0 14px;border-radius:6px;border:none;background:var(--accent);color:#fff;font-size:12px;font-weight:700;cursor:pointer;}
.btn.sec{background:transparent;border:1px solid var(--border);color:var(--text);}
</style>
</head>
<body>
<div class="box">
  <div class="meta" id="meta">Phone OTP</div>
  <div class="code" id="code">------</div>
  <div class="prev" id="prev"></div>
  <div class="row">
    <button class="btn" id="cpBtn" onclick="copyOtp()">Copy OTP</button>
    <button class="btn sec" onclick="window.close()">Close</button>
  </div>
</div>
<script>
let curCode = '';
async function loadOtp(){
  try{
    const r = await fetch('/local/api/otp/latest'); const d = await r.json();
    if(d.code){
      curCode = d.code;
      document.getElementById('code').textContent = d.code;
      document.getElementById('meta').textContent = (d.sender || 'OTP') + ' • ' + (d.device_name || 'Phone');
      document.getElementById('prev').textContent = d.preview || '';
    }
  }catch{}
}
async function copyOtp(){
  if(!curCode) return;
  await fetch('/local/api/copy-text',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({text:curCode})});
  document.getElementById('cpBtn').textContent = 'Copied!';
  setTimeout(()=>window.close(), 700);
}
loadOtp();
setTimeout(()=>window.close(), 22000);
</script>
</body></html>`

// ---------------------------------------------------------------------------
// 6. GitHub In-App Auto-Update Checker
// ---------------------------------------------------------------------------
func parseSemverParts(v string) []int {
	v = strings.TrimSpace(strings.ToLower(v))
	v = strings.TrimPrefix(v, "pc-")
	v = strings.TrimPrefix(v, "mobile-")
	v = strings.TrimPrefix(v, "v")
	if idx := strings.IndexAny(v, "-+"); idx >= 0 {
		v = v[:idx]
	}
	raw := strings.Split(v, ".")
	out := make([]int, 0, len(raw))
	for _, p := range raw {
		n, err := strconv.Atoi(strings.TrimSpace(p))
		if err != nil {
			n = 0
		}
		out = append(out, n)
	}
	return out
}

func isNewerVersion(latest, current string) bool {
	a := parseSemverParts(latest)
	b := parseSemverParts(current)
	maxLen := len(a)
	if len(b) > maxLen {
		maxLen = len(b)
	}
	for i := 0; i < maxLen; i++ {
		av, bv := 0, 0
		if i < len(a) {
			av = a[i]
		}
		if i < len(b) {
			bv = b[i]
		}
		if av > bv {
			return true
		}
		if av < bv {
			return false
		}
	}
	return false
}

func fetchLatestPCReleaseFromAtom(client *http.Client, repo string) (latest, dlURL string, found bool, err error) {
	req, _ := http.NewRequest(http.MethodGet, "https://github.com/"+repo+"/releases.atom", nil)
	req.Header.Set("User-Agent", "QuickDrop-LAN-Updater")
	req.Header.Set("Accept", "application/atom+xml, application/xml, text/xml")
	resp, err := client.Do(req)
	if err != nil {
		return "", "", false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", "", false, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	type atomLink struct {
		Href string `xml:"href,attr"`
	}
	type atomEntry struct {
		Title string     `xml:"title"`
		Links []atomLink `xml:"link"`
	}
	type atomFeed struct {
		Entries []atomEntry `xml:"entry"`
	}
	var feed atomFeed
	if err := xml.NewDecoder(resp.Body).Decode(&feed); err != nil {
		return "", "", false, err
	}
	for _, entry := range feed.Entries {
		for _, lk := range entry.Links {
			const marker = "/releases/tag/"
			idx := strings.Index(lk.Href, marker)
			if idx < 0 {
				continue
			}
			tag := strings.TrimSpace(lk.Href[idx+len(marker):])
			if strings.HasPrefix(strings.ToLower(tag), "pc-") {
				ver := strings.TrimPrefix(tag, "pc-")
				ver = strings.TrimPrefix(ver, "PC-")
				direct := "https://github.com/" + repo + "/releases/download/" + tag + "/QuickDrop-PC-Setup-" + ver + ".exe"
				return ver, direct, true, nil
			}
		}
	}
	return "", "", false, nil
}

func (s *Server) handleLocalCheckUpdate(w http.ResponseWriter, r *http.Request) {
	repo := strings.TrimSpace(r.URL.Query().Get("repo"))
	if repo == "" {
		repo = buildRepo
	}
	if repo == "" {
		writeJSON(w, http.StatusOK, map[string]any{
			"current_version":  buildVersion,
			"update_available": false,
			"message":          "GitHub repository metadata is injected automatically on GitHub Actions builds.",
		})
		return
	}
	client := &http.Client{Timeout: 10 * time.Second}

	// Primary: GitHub Releases Atom feed (zero API rate limit, works on shared/CGNAT IPs)
	if latest, dlURL, found, atomErr := fetchLatestPCReleaseFromAtom(client, repo); atomErr == nil {
		if !found {
			writeJSON(w, http.StatusOK, map[string]any{
				"current_version":  buildVersion,
				"latest_version":   buildVersion,
				"update_available": false,
				"repo":             repo,
				"release_url":      "https://github.com/" + repo + "/releases",
				"message":          fmt.Sprintf("No PC GitHub Release found in %s yet (current: %s). Ensure .github/workflows/build-pc.yml is pushed to GitHub.", repo, buildVersion),
			})
			return
		}
		avail := latest != "" && isNewerVersion(latest, buildVersion)
		writeJSON(w, http.StatusOK, map[string]any{
			"current_version":  buildVersion,
			"latest_version":   latest,
			"update_available": avail,
			"repo":             repo,
			"release_url":      dlURL,
			"message":          fmt.Sprintf("Current: %s • Latest PC: %s", buildVersion, latest),
		})
		return
	}

	// Fallback: GitHub REST API
	req, _ := http.NewRequest(http.MethodGet, "https://api.github.com/repos/"+repo+"/releases?per_page=30", nil)
	req.Header.Set("User-Agent", "QuickDrop-LAN-Updater")
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := client.Do(req)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "Could not reach GitHub: " + err.Error()})
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusForbidden {
		writeJSON(w, http.StatusBadGateway, map[string]string{
			"error": fmt.Sprintf("GitHub API rate limit reached (HTTP 403) while checking %s. Please try again in a few minutes.", repo),
		})
		return
	}
	if resp.StatusCode == http.StatusNotFound {
		writeJSON(w, http.StatusBadGateway, map[string]string{
			"error": fmt.Sprintf("GitHub repository %s not found (HTTP 404). Make sure the repository is Public.", repo),
		})
		return
	}
	if resp.StatusCode != http.StatusOK {
		writeJSON(w, http.StatusBadGateway, map[string]string{
			"error": fmt.Sprintf("GitHub API returned HTTP %d for %s.", resp.StatusCode, repo),
		})
		return
	}
	type ghAsset struct {
		Name               string `json:"name"`
		BrowserDownloadURL string `json:"browser_download_url"`
	}
	type ghRelease struct {
		TagName string    `json:"tag_name"`
		HTMLURL string    `json:"html_url"`
		Draft   bool      `json:"draft"`
		Assets  []ghAsset `json:"assets"`
	}
	var rels []ghRelease
	if err := json.NewDecoder(resp.Body).Decode(&rels); err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "Invalid GitHub API response."})
		return
	}
	var matched *ghRelease
	for i := range rels {
		rel := &rels[i]
		if rel.Draft {
			continue
		}
		if strings.HasPrefix(strings.ToLower(rel.TagName), "pc-") {
			matched = rel
			break
		}
		for _, a := range rel.Assets {
			if strings.HasSuffix(strings.ToLower(a.Name), ".exe") {
				matched = rel
				break
			}
		}
		if matched != nil {
			break
		}
	}
	if matched == nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"current_version":  buildVersion,
			"latest_version":   buildVersion,
			"update_available": false,
			"repo":             repo,
			"release_url":      "https://github.com/" + repo + "/releases",
			"message":          fmt.Sprintf("No PC GitHub Release found in %s yet (current: %s). Ensure .github/workflows/build-pc.yml is pushed to GitHub.", repo, buildVersion),
		})
		return
	}
	latest := strings.TrimPrefix(strings.TrimSpace(matched.TagName), "pc-")
	dlURL := matched.HTMLURL
	for _, a := range matched.Assets {
		low := strings.ToLower(a.Name)
		if strings.Contains(low, "setup") && strings.HasSuffix(low, ".exe") && a.BrowserDownloadURL != "" {
			dlURL = a.BrowserDownloadURL
			break
		}
		if strings.HasSuffix(low, ".exe") && a.BrowserDownloadURL != "" && dlURL == matched.HTMLURL {
			dlURL = a.BrowserDownloadURL
		}
	}
	avail := latest != "" && isNewerVersion(latest, buildVersion)
	writeJSON(w, http.StatusOK, map[string]any{
		"current_version":  buildVersion,
		"latest_version":   latest,
		"update_available": avail,
		"repo":             repo,
		"release_url":      dlURL,
		"message":          fmt.Sprintf("Current: %s • Latest PC: %s", buildVersion, latest),
	})
}

func (s *Server) handleLocalOpenURL(w http.ResponseWriter, r *http.Request) {
	var req struct {
		URL string `json:"url"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.URL == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "URL is required."})
		return
	}
	if err := platform.OpenURL(req.URL); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "opened"})
}

// ---------------------------------------------------------------------------
// 7. PC-to-PC Direct Pairing (Auto-Discovered Nearby PCs + Manual IP & Code)
// ---------------------------------------------------------------------------
func (s *Server) handleLocalNearbyPCs(w http.ResponseWriter, r *http.Request) {
	c := s.cfg.Get()
	ips := GetLocalIPs()
	myIP := "127.0.0.1"
	if len(ips) > 0 {
		myIP = ips[0]
	}
	peers := s.discovery.OnlinePeers()
	type nearbyPC struct {
		DeviceID   string `json:"device_id"`
		DeviceName string `json:"device_name"`
		IP         string `json:"ip"`
		Port       int    `json:"port"`
	}
	nearby := make([]nearbyPC, 0)
	for id, p := range peers {
		if id == c.DeviceID {
			continue
		}
		if _, already := c.TrustedDevices[id]; already {
			continue
		}
		if p.DeviceType == "pc" {
			nearby = append(nearby, nearbyPC{
				DeviceID:   p.DeviceID,
				DeviceName: p.DeviceName,
				IP:         p.IP,
				Port:       p.Port,
			})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"my_name":       c.DeviceName,
		"my_ip":         myIP,
		"my_port":       c.Port,
		"my_pair_token": c.PairToken,
		"nearby_pcs":    nearby,
	})
}

func (s *Server) handleLocalPairPC(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "Method not allowed."})
		return
	}
	var req struct {
		IP        string `json:"ip"`
		Port      int    `json:"port"`
		PairToken string `json:"pair_token"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid pairing request."})
		return
	}
	req.IP = strings.TrimSpace(req.IP)
	req.PairToken = strings.TrimSpace(req.PairToken)
	if req.Port <= 0 {
		req.Port = 53317
	}
	if req.IP == "" || req.PairToken == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Target PC IP address and Pair Code are required."})
		return
	}

	c := s.cfg.Get()
	payload, _ := json.Marshal(map[string]any{
		"pair_token":  req.PairToken,
		"device_id":   c.DeviceID,
		"device_name": c.DeviceName,
		"device_type": "pc",
		"port":        c.Port,
	})
	client := &http.Client{Timeout: 6 * time.Second}
	resp, err := client.Post(fmt.Sprintf("http://%s:%d/api/pair", req.IP, req.Port), "application/json", bytes.NewReader(payload))
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "Cannot reach target PC. Check IP, Wi-Fi/LAN, and Windows Firewall."})
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		var errBody struct {
			Error string `json:"error"`
		}
		_ = json.NewDecoder(resp.Body).Decode(&errBody)
		msg := errBody.Error
		if msg == "" {
			msg = fmt.Sprintf("Pairing rejected (HTTP %d). Check Pair Code.", resp.StatusCode)
		}
		writeJSON(w, resp.StatusCode, map[string]string{"error": msg})
		return
	}

	var res struct {
		DeviceID   string `json:"device_id"`
		DeviceName string `json:"device_name"`
		AuthToken  string `json:"auth_token"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&res); err != nil || res.DeviceID == "" || res.AuthToken == "" {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "Invalid pairing response from target PC."})
		return
	}
	if res.DeviceID == c.DeviceID {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Cannot pair this PC with itself."})
		return
	}
	if res.DeviceName == "" {
		res.DeviceName = "QuickDrop PC"
	}

	dev := config.TrustedDevice{
		ID:                res.DeviceID,
		Name:              res.DeviceName,
		DeviceType:        "pc",
		Token:             res.AuthToken,
		Trusted:           true,
		RemoteAllowed:     false,
		ScreenshotAllowed: true,
		LastIP:            req.IP,
		LastPort:          req.Port,
	}
	if err := s.cfg.UpsertDevice(dev); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to save paired PC."})
		return
	}
	platform.ShowNotification("PC Paired Successfully", fmt.Sprintf("Connected two-way with %s (%s).", res.DeviceName, req.IP))
	s.broadcast(map[string]any{"type": "paired", "device": dev})
	writeJSON(w, http.StatusOK, map[string]any{"status": "paired", "device": dev})
}

func (s *Server) handleLocalOpenHub(w http.ResponseWriter, r *http.Request) {
	port := s.cfg.Get().Port
	_ = platform.OpenCompactPopup(fmt.Sprintf("http://127.0.0.1:%d/local/send#send", port), 1020, 640)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// ---------------------------------------------------------------------------
// 7. Windows Explorer Multi-File Right-Click Batch Debounce & Sequential Send
// ---------------------------------------------------------------------------
var (
	qsMu      sync.Mutex
	qsCollect []string
	qsTimer   *time.Timer
	qsPending   []string
	qsDevMuLock sync.Mutex
	qsDevMus    = map[string]*sync.Mutex{}
)

func getDeviceSendMutex(deviceID string) *sync.Mutex {
	qsDevMuLock.Lock()
	defer qsDevMuLock.Unlock()
	m, ok := qsDevMus[deviceID]
	if !ok {
		m = &sync.Mutex{}
		qsDevMus[deviceID] = m
	}
	return m
}

// EnqueueQuickSend collects 1..N paths from Windows Explorer right-click (which spawns
// one process per selected file) into a single clean batch using a 450ms debounce window.
func (s *Server) EnqueueQuickSend(paths []string) {
	qsMu.Lock()
	existing := make(map[string]struct{}, len(qsCollect))
	for _, p := range qsCollect {
		existing[p] = struct{}{}
	}
	for _, raw := range paths {
		p := strings.TrimSpace(raw)
		if p == "" {
			continue
		}
		if _, ok := existing[p]; !ok {
			qsCollect = append(qsCollect, p)
			existing[p] = struct{}{}
		}
	}
	if qsTimer != nil {
		qsTimer.Stop()
	}
	qsTimer = time.AfterFunc(450*time.Millisecond, func() {
		qsMu.Lock()
		batch := append([]string(nil), qsCollect...)
		qsCollect = nil
		qsMu.Unlock()
		if len(batch) == 0 {
			return
		}
		s.dispatchQuickSendBatch(batch)
	})
	qsMu.Unlock()
}

func (s *Server) dispatchQuickSendBatch(batch []string) {
	c := s.cfg.Get()
	onlineMap := s.discovery.OnlinePeers()
	var onlineDevs []config.TrustedDevice
	for _, d := range c.TrustedDevices {
		if _, ok := onlineMap[d.ID]; ok {
			onlineDevs = append(onlineDevs, d)
		}
	}

	port := c.Port
	_ = platform.OpenCompactPopup(fmt.Sprintf("http://127.0.0.1:%d/local/send#send", port), 1020, 640)

	if len(onlineDevs) == 1 {
		dev := onlineDevs[0]
		s.SwitchHubTab("all")
		platform.ShowNotification("QuickDrop LAN", fmt.Sprintf("Sending %d item(s) to %s...", len(batch), dev.Name))
		go s.sendBatchSequential(dev.ID, dev.Name, batch)
		return
	}

	// 0 or 2+ devices online: store batch and show target picker modal inside Hub
	qsMu.Lock()
	qsPending = append([]string(nil), batch...)
	qsMu.Unlock()
	s.broadcast(map[string]any{
		"type":  "quick_send_batch",
		"paths": batch,
	})
}

func (s *Server) sendBatchSequential(deviceID, deviceName string, paths []string) {
	dmu := getDeviceSendMutex(deviceID)
	dmu.Lock()
	defer dmu.Unlock()
	if err := s.EnsureDeviceOnline(deviceID); err != nil {
		platform.ShowNotification("QuickDrop Send Failed", err.Error())
		return
	}
	failed := 0
	for _, p := range paths {
		if err := s.SendPathToDevice(deviceID, p); err != nil {
			failed++
		}
	}
	if failed > 0 {
		platform.ShowNotification("QuickDrop LAN", fmt.Sprintf("Finished sending to %s (%d failed).", deviceName, failed))
	} else {
		platform.ShowNotification("QuickDrop LAN", fmt.Sprintf("Sent %d item(s) to %s.", len(paths), deviceName))
	}
}

func (s *Server) handleLocalQuickSendPending(w http.ResponseWriter, r *http.Request) {
	qsMu.Lock()
	batch := append([]string(nil), qsPending...)
	qsMu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"paths": batch})
}

func (s *Server) handleLocalQuickSendCommit(w http.ResponseWriter, r *http.Request) {
	var req struct {
		DeviceID string   `json:"device_id"`
		Paths    []string `json:"paths"`
		Cancel   bool     `json:"cancel"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	qsMu.Lock()
	if len(req.Paths) == 0 {
		req.Paths = append([]string(nil), qsPending...)
	}
	qsPending = nil
	qsMu.Unlock()
	if req.Cancel || len(req.Paths) == 0 {
		writeJSON(w, http.StatusOK, map[string]string{"status": "cleared"})
		return
	}
	if req.DeviceID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Please select an online device."})
		return
	}
	if req.DeviceID == "__ALL__" {
		onlineIDs := s.OnlineTrustedDeviceIDs()
		if len(onlineIDs) == 0 {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "No paired devices are online."})
			return
		}
		devs := s.cfg.Get().TrustedDevices
		for _, id := range onlineIDs {
			name := "Device"
			if d, ok := devs[id]; ok {
				name = d.Name
			}
			go s.sendBatchSequential(id, name, req.Paths)
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": "started", "count": len(req.Paths), "targets": len(onlineIDs)})
		return
	}
	if err := s.EnsureDeviceOnline(req.DeviceID); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
		return
	}
	devName := "Device"
	for _, d := range s.cfg.Get().TrustedDevices {
		if d.ID == req.DeviceID {
			devName = d.Name
			break
		}
	}
	go s.sendBatchSequential(req.DeviceID, devName, req.Paths)
	writeJSON(w, http.StatusOK, map[string]any{"status": "started", "count": len(req.Paths)})
}
