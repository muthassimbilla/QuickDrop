package network

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"quickdrop-pc/internal/platform"
	"quickdrop-pc/internal/storage"
)

const outboundChunkSize = 512 * 1024 // 512 KB chunks for silky-smooth progress


// OnlineTrustedDeviceIDs returns all paired device IDs currently reachable on LAN.
func (s *Server) OnlineTrustedDeviceIDs() []string {
	c := s.cfg.Get()
	onlineMap := s.discovery.OnlinePeers()
	var ids []string
	for id := range c.TrustedDevices {
		if _, ok := onlineMap[id]; ok {
			ids = append(ids, id)
		}
	}
	return ids
}

// ResumeOutboundTransfer resumes a paused or failed outbound transfer from its last saved offset.
func (s *Server) ResumeOutboundTransfer(transferID string) error {
	rec, ok := s.resumer.Get(transferID)
	if !ok {
		return fmt.Errorf("transfer record not found")
	}
	if rec.Direction != "send" {
		return fmt.Errorf("only outbound transfers can be resumed from PC")
	}
	if rec.FinalPath == "" {
		return fmt.Errorf("source file path unavailable")
	}
	if err := s.EnsureDeviceOnline(rec.DeviceID); err != nil {
		return err
	}
	go func() {
		dmu := getDeviceSendMutex(rec.DeviceID)
		dmu.Lock()
		defer dmu.Unlock()
		if err := s.sendSingleFileWithBatch(rec.DeviceID, rec.FinalPath, rec.RelPath, rec.IsFolder, "", 1, rec.TotalSize); err != nil {
			platform.ShowNotification("QuickDrop Resume Failed", err.Error())
		}
	}()
	return nil
}

// EnsureDeviceOnline verifies that the target paired device is currently reachable on LAN
// before staging or starting any transfer.
func (s *Server) EnsureDeviceOnline(deviceID string) error {
	c := s.cfg.Get()
	dev, ok := c.TrustedDevices[deviceID]
	if !ok {
		return fmt.Errorf("selected device is not paired")
	}
	if _, isOn := s.discovery.OnlinePeers()[deviceID]; isOn {
		return nil
	}
	if dev.LastIP != "" && dev.LastPort > 0 {
		conn, err := net.DialTimeout("tcp", fmt.Sprintf("%s:%d", dev.LastIP, dev.LastPort), 600*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			return nil
		}
	}
	return fmt.Errorf("%s is currently offline. Open QuickDrop on your phone on the same Wi-Fi/Hotspot and try again.", dev.Name)
}

func (s *Server) SendTextToDevice(deviceID, text string) error {
	c := s.cfg.Get()
	dev, ok := c.TrustedDevices[deviceID]
	if !ok {
		return fmt.Errorf("device not found in saved devices")
	}
	baseURL, _ := s.discovery.ResolvePeerAddr(dev.ID, dev.LastIP, dev.LastPort)
	if baseURL == "" {
		return fmt.Errorf("target device %s is offline", dev.Name)
	}

	body, _ := json.Marshal(map[string]string{"text": text})
	req, err := http.NewRequest(http.MethodPost, baseURL+"/api/text", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Device-ID", c.DeviceID)
	req.Header.Set("X-Auth-Token", dev.Token)

	client := &http.Client{Timeout: 8 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("failed to reach %s: %w", dev.Name, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("receiver rejected text (%d): %s", resp.StatusCode, string(raw))
	}
	return nil
}

func (s *Server) SendBatchToDevice(deviceID string, paths []string) (int, error) {
	if len(paths) == 0 {
		return 0, nil
	}
	var totalSize int64
	for _, p := range paths {
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
			totalSize += fi.Size()
		}
	}
	batchID := fmt.Sprintf("pc-batch-%d-%d", time.Now().UnixNano(), len(paths))
	sent := 0
	var lastErr error
	for _, p := range paths {
		if err := s.sendSingleFileWithBatch(deviceID, p, "", false, batchID, len(paths), totalSize); err != nil {
			lastErr = err
		} else {
			sent++
		}
	}
	return sent, lastErr
}

func (s *Server) SendPathToDevice(deviceID, localPath string) error {
	info, err := os.Stat(localPath)
	if err != nil {
		return fmt.Errorf("cannot access path: %w", err)
	}

	if !info.IsDir() {
		return s.sendSingleFileWithBatch(deviceID, localPath, "", false, "", 1, info.Size())
	}

	rootName := filepath.Base(localPath)
	type walkItem struct {
		path string
		rel  string
		size int64
	}
	var items []walkItem
	var totalSize int64
	var skipped int
	_ = filepath.WalkDir(localPath, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(localPath, path)
		if err != nil {
			return nil
		}
		var sz int64
		if fi, err := d.Info(); err == nil {
			sz = fi.Size()
		}
		totalSize += sz
		items = append(items, walkItem{path: path, rel: filepath.ToSlash(filepath.Join(rootName, rel)), size: sz})
		return nil
	})
	batchID := fmt.Sprintf("pc-folder-%d-%d", time.Now().UnixNano(), len(items))
	for _, it := range items {
		if sendErr := s.sendSingleFileWithBatch(deviceID, it.path, it.rel, true, batchID, len(items), totalSize); sendErr != nil {
			skipped++
		}
	}
	if skipped > 0 {
		platform.ShowNotification("QuickDrop Transfer", fmt.Sprintf("Folder sent with %d file(s) skipped.", skipped))
	}
	return nil
}

func (s *Server) sendSingleFileWithBatch(deviceID, filePath, relPath string, isFolder bool, batchID string, batchCount int, batchTotalSize int64) error {
	c := s.cfg.Get()
	dev, ok := c.TrustedDevices[deviceID]
	if !ok {
		return fmt.Errorf("target device not found")
	}
	baseURL, _ := s.discovery.ResolvePeerAddr(dev.ID, dev.LastIP, dev.LastPort)
	if baseURL == "" {
		return fmt.Errorf("target device %s is offline", dev.Name)
	}

	f, err := os.Open(filePath)
	if err != nil {
		return fmt.Errorf("cannot open file: %w", err)
	}
	defer f.Close()

	stat, err := f.Stat()
	if err != nil {
		return err
	}
	totalSize := stat.Size()
	fileName := filepath.Base(filePath)
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s|%s|%s|%d|%d", c.DeviceID, dev.ID, filePath, totalSize, stat.ModTime().Unix())))
	transferID := fmt.Sprintf("%s-%s", c.DeviceID, hex.EncodeToString(sum[:8]))

	var expectedHash string
	if totalSize <= 50*1024*1024 {
		expectedHash, _ = storage.ComputeFileSHA256(filePath)
	}

	s.beginActiveTransfer()
	defer s.endActiveTransfer()

	transport := &http.Transport{
		MaxIdleConns:        4,
		MaxIdleConnsPerHost: 4,
		IdleConnTimeout:     60 * time.Second,
	}
	client := &http.Client{Timeout: 65 * time.Second, Transport: transport}

	// 1. Init / Resume handshake
	if batchCount <= 0 {
		batchCount = 1
	}
	if batchTotalSize <= 0 {
		batchTotalSize = totalSize
	}
	initPayload, _ := json.Marshal(map[string]any{
		"transfer_id":      transferID,
		"file_name":        fileName,
		"rel_path":         relPath,
		"is_folder":        isFolder,
		"total_size":       totalSize,
		"expected_hash":    expectedHash,
		"batch_id":         batchID,
		"batch_count":      batchCount,
		"batch_total_size": batchTotalSize,
	})
	initReq, _ := http.NewRequest(http.MethodPost, baseURL+"/api/upload/init", bytes.NewReader(initPayload))
	initReq.Header.Set("Content-Type", "application/json")
	initReq.Header.Set("X-Device-ID", c.DeviceID)
	initReq.Header.Set("X-Auth-Token", dev.Token)

	initResp, err := client.Do(initReq)
	if err != nil {
		return fmt.Errorf("connection failed to %s: %w", dev.Name, err)
	}
	defer initResp.Body.Close()

	if initResp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(initResp.Body)
		return fmt.Errorf("transfer rejected (%d): %s", initResp.StatusCode, strings.TrimSpace(string(raw)))
	}

	var initRes struct {
		ReceivedBytes int64 `json:"received_bytes"`
	}
	_ = json.NewDecoder(initResp.Body).Decode(&initRes)
	offset := initRes.ReceivedBytes

	s.resumer.UpsertOutbound(storage.TransferState{
		ID:            transferID,
		DeviceID:      dev.ID,
		DeviceName:    dev.Name,
		FileName:      fileName,
		RelPath:       relPath,
		IsFolder:      isFolder,
		TotalSize:     totalSize,
		ReceivedBytes: offset,
		FinalPath:     filePath,
		Status:        "in_progress",
	})

	// 2. Stream 512 KB chunks over keep-alive connection with smooth EMA speed
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return err
	}
	buf := make([]byte, outboundChunkSize)
	startTime := time.Now()
	lastBroadcast := time.Time{}
	var sessionSent int64

	for offset < totalSize {
		if s.resumer.IsCancelled(transferID) {
			return fmt.Errorf("transfer cancelled by user")
		}
		n, readErr := f.Read(buf)
		if n > 0 {
			var lastErr error
			for attempt := 0; attempt < 3; attempt++ {
				if attempt > 0 {
					if freshURL, _ := s.discovery.ResolvePeerAddr(dev.ID, dev.LastIP, dev.LastPort); freshURL != "" {
						baseURL = freshURL
					}
				}
				chunkURL := fmt.Sprintf("%s/api/upload/chunk?id=%s&offset=%d", baseURL, url.QueryEscape(transferID), offset)
				creq, _ := http.NewRequest(http.MethodPost, chunkURL, bytes.NewReader(buf[:n]))
				creq.Header.Set("Content-Type", "application/octet-stream")
				creq.Header.Set("X-Device-ID", c.DeviceID)
				creq.Header.Set("X-Auth-Token", dev.Token)
				cresp, cerr := client.Do(creq)
				if cerr == nil && cresp.StatusCode == http.StatusOK {
					_, _ = io.Copy(io.Discard, cresp.Body)
					_ = cresp.Body.Close()
					lastErr = nil
					break
				}
				if cerr != nil {
					lastErr = cerr
				} else if cresp != nil {
					lastErr = fmt.Errorf("receiver returned HTTP %d", cresp.StatusCode)
				}
				if cresp != nil {
					_, _ = io.Copy(io.Discard, cresp.Body)
					_ = cresp.Body.Close()
				}
				time.Sleep(900 * time.Millisecond)
			}
			if lastErr != nil {
				if offset > 0 {
					s.resumer.MarkPaused(transferID, "Connection lost mid-transfer. Click Resume.")
				} else {
					s.resumer.MarkFailed(transferID, "Connection lost mid-transfer.")
				}
				return fmt.Errorf("upload interrupted: %w", lastErr)
			}
			offset += int64(n)
			sessionSent += int64(n)
			pct := 0.0
			if totalSize > 0 {
				pct = (float64(offset) / float64(totalSize)) * 100.0
			}
			elapsed := time.Since(startTime).Seconds()
			speedBPS := 0.0
			if elapsed > 0.05 {
				speedBPS = float64(sessionSent) / elapsed
			}

			s.resumer.UpsertOutboundProgress(storage.TransferState{
				ID:            transferID,
				DeviceID:      dev.ID,
				DeviceName:    dev.Name,
				FileName:      fileName,
				RelPath:       relPath,
				IsFolder:      isFolder,
				TotalSize:     totalSize,
				ReceivedBytes: offset,
				FinalPath:     filePath,
				Status:        "in_progress",
			})

			if time.Since(lastBroadcast) >= 120*time.Millisecond || offset >= totalSize {
				lastBroadcast = time.Now()
				s.broadcast(ProgressEvent{
					Type:          "progress",
					TransferID:    transferID,
					FileName:      fileName,
					ReceivedBytes: offset,
					TotalSize:     totalSize,
					Percent:       pct,
					SpeedBPS:      speedBPS,
					Status:        "in_progress",
				})
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return readErr
		}
	}

	// 3. Finalize
	finReq, _ := http.NewRequest(http.MethodPost, fmt.Sprintf("%s/api/upload/finish?id=%s", baseURL, url.QueryEscape(transferID)), nil)
	finReq.Header.Set("X-Device-ID", c.DeviceID)
	finReq.Header.Set("X-Auth-Token", dev.Token)
	finResp, err := client.Do(finReq)
	if err != nil {
		return err
	}
	defer finResp.Body.Close()
	if finResp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(finResp.Body)
		return fmt.Errorf("finalize failed: %s", string(raw))
	}

	s.resumer.UpsertOutbound(storage.TransferState{
		ID:            transferID,
		DeviceID:      dev.ID,
		DeviceName:    dev.Name,
		FileName:      fileName,
		RelPath:       relPath,
		IsFolder:      isFolder,
		TotalSize:     totalSize,
		ReceivedBytes: totalSize,
		FinalPath:     filePath,
		Status:        "completed",
	})
	s.broadcast(ProgressEvent{
		Type:          "progress",
		TransferID:    transferID,
		FileName:      fileName,
		ReceivedBytes: totalSize,
		TotalSize:     totalSize,
		Percent:       100,
		Status:        "completed",
	})
	if !isFolder {
		platform.ShowNotification("QuickDrop Sent", fmt.Sprintf("Sent %s to %s", fileName, dev.Name))
	}
	return nil
}

func (s *Server) SendClipboardImageToDevice(deviceID string, imgBytes []byte) error {
	c := s.cfg.Get()
	dev, ok := c.TrustedDevices[deviceID]
	if !ok {
		return fmt.Errorf("device not found in saved devices")
	}
	baseURL, _ := s.discovery.ResolvePeerAddr(dev.ID, dev.LastIP, dev.LastPort)
	if baseURL == "" {
		return fmt.Errorf("target device %s is offline", dev.Name)
	}

	req, err := http.NewRequest(http.MethodPost, baseURL+"/api/clipboard-image", bytes.NewReader(imgBytes))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "image/png")
	req.Header.Set("X-Device-ID", c.DeviceID)
	req.Header.Set("X-Auth-Token", dev.Token)

	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("failed to reach %s: %w", dev.Name, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("receiver rejected clipboard image (%d): %s", resp.StatusCode, string(raw))
	}
	return nil
}
