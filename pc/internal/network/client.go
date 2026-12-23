package network

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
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

func (s *Server) SendPathToDevice(deviceID, localPath string) error {
	info, err := os.Stat(localPath)
	if err != nil {
		return fmt.Errorf("cannot access path: %w", err)
	}

	if !info.IsDir() {
		return s.sendSingleFile(deviceID, localPath, "", false)
	}

	rootName := filepath.Base(localPath)
	var skipped int
	err = filepath.WalkDir(localPath, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			skipped++
			return nil
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(localPath, path)
		if err != nil {
			skipped++
			return nil
		}
		relSlash := filepath.ToSlash(filepath.Join(rootName, rel))
		if sendErr := s.sendSingleFile(deviceID, path, relSlash, true); sendErr != nil {
			skipped++
		}
		return nil
	})
	if skipped > 0 {
		platform.ShowNotification("QuickDrop Transfer", fmt.Sprintf("Folder sent with %d file(s) skipped.", skipped))
	}
	return err
}

func (s *Server) sendSingleFile(deviceID, filePath, relPath string, isFolder bool) error {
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
	transferID := fmt.Sprintf("%s-%d-%d", c.DeviceID, time.Now().UnixNano(), totalSize)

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
	initPayload, _ := json.Marshal(map[string]any{
		"transfer_id":   transferID,
		"file_name":     fileName,
		"rel_path":      relPath,
		"is_folder":     isFolder,
		"total_size":    totalSize,
		"expected_hash": expectedHash,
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
		n, readErr := f.Read(buf)
		if n > 0 {
			chunkURL := fmt.Sprintf("%s/api/upload/chunk?id=%s&offset=%d", baseURL, url.QueryEscape(transferID), offset)
			var lastErr error
			for attempt := 0; attempt < 3; attempt++ {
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
				if cresp != nil {
					_ = cresp.Body.Close()
				}
				lastErr = cerr
				time.Sleep(800 * time.Millisecond)
			}
			if lastErr != nil {
				s.resumer.MarkFailed(transferID, "Connection lost mid-transfer.")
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
