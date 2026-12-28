package storage

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

type TransferState struct {
	ID            string `json:"id"`
	Direction     string `json:"direction"` // "receive" or "send"
	DeviceID      string `json:"device_id"`
	DeviceName    string `json:"device_name"`
	FileName      string `json:"file_name"`
	RelPath       string `json:"rel_path"`
	IsFolder      bool   `json:"is_folder"`
	TotalSize     int64  `json:"total_size"`
	ReceivedBytes int64  `json:"received_bytes"`
	ExpectedHash  string `json:"expected_hash"`
	PartPath      string `json:"part_path"`
	FinalPath     string `json:"final_path"`
	Status        string `json:"status"` // "in_progress", "paused", "completed", "failed"
	ErrorMessage  string `json:"error_message,omitempty"`
	UpdatedAt     string `json:"updated_at"`
}

type ResumeManager struct {
	mu          sync.RWMutex
	filePath    string
	records     map[string]*TransferState
	lastPersist time.Time
}

func NewResumeManager(configDir string) (*ResumeManager, error) {
	rm := &ResumeManager{
		filePath: filepath.Join(configDir, "transfers.json"),
		records:  make(map[string]*TransferState),
	}

	raw, err := os.ReadFile(rm.filePath)
	if err == nil {
		_ = json.Unmarshal(raw, &rm.records)
	}

	dirty := false
	for _, rec := range rm.records {
		if rec.Status == "in_progress" {
			rec.Status = "paused"
			if rec.Direction != "send" {
				if info, statErr := os.Stat(rec.PartPath); statErr == nil {
					rec.ReceivedBytes = info.Size()
				} else {
					rec.ReceivedBytes = 0
				}
			}
			rec.ErrorMessage = "Interrupted by shutdown or disconnect. Ready to resume."
			dirty = true
		}
	}
	if dirty {
		_ = rm.persistLocked()
	}

	return rm, nil
}

func (rm *ResumeManager) persistLocked() error {
	rm.lastPersist = time.Now()
	raw, err := json.MarshalIndent(rm.records, "", "  ")
	if err != nil {
		return err
	}
	tmp := rm.filePath + ".tmp"
	if err := os.WriteFile(tmp, raw, 0600); err != nil {
		return err
	}
	return os.Rename(tmp, rm.filePath)
}

func (rm *ResumeManager) persistThrottledLocked() {
	if time.Since(rm.lastPersist) >= time.Second {
		_ = rm.persistLocked()
	}
}

func (rm *ResumeManager) Get(id string) (*TransferState, bool) {
	rm.mu.RLock()
	defer rm.mu.RUnlock()
	rec, ok := rm.records[id]
	if !ok {
		return nil, false
	}
	cp := *rec
	return &cp, true
}

func (rm *ResumeManager) List() []TransferState {
	rm.mu.RLock()
	defer rm.mu.RUnlock()
	out := make([]TransferState, 0, len(rm.records))
	for _, r := range rm.records {
		out = append(out, *r)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].UpdatedAt > out[j].UpdatedAt
	})
	return out
}

func (rm *ResumeManager) UpsertOutbound(rec TransferState) {
	rm.mu.Lock()
	defer rm.mu.Unlock()
	rec.Direction = "send"
	rec.UpdatedAt = time.Now().Format(time.RFC3339)
	rm.records[rec.ID] = &rec
	_ = rm.persistLocked()
}

func (rm *ResumeManager) UpsertOutboundProgress(rec TransferState) {
	rm.mu.Lock()
	defer rm.mu.Unlock()
	rec.Direction = "send"
	rec.UpdatedAt = time.Now().Format(time.RFC3339)
	rm.records[rec.ID] = &rec
	rm.persistThrottledLocked()
}

func (rm *ResumeManager) InitOrResume(rec TransferState) (*TransferState, error) {
	rm.mu.Lock()
	defer rm.mu.Unlock()

	if existing, ok := rm.records[rec.ID]; ok && existing.Status != "completed" {
		if info, err := os.Stat(existing.PartPath); err == nil {
			existing.ReceivedBytes = info.Size()
		} else {
			existing.ReceivedBytes = 0
		}
		existing.Status = "in_progress"
		existing.ErrorMessage = ""
		existing.UpdatedAt = time.Now().Format(time.RFC3339)
		_ = rm.persistLocked()
		cp := *existing
		return &cp, nil
	}

	rec.Direction = "receive"
	rec.PartPath = rec.FinalPath + ".qdrop.part"
	rec.Status = "in_progress"
	rec.UpdatedAt = time.Now().Format(time.RFC3339)
	rm.records[rec.ID] = &rec
	if err := rm.persistLocked(); err != nil {
		return nil, err
	}
	cp := rec
	return &cp, nil
}

func (rm *ResumeManager) WriteChunk(id string, offset int64, body io.Reader) (int64, error) {
	rm.mu.RLock()
	rec, ok := rm.records[id]
	partPath := ""
	if ok {
		partPath = rec.PartPath
	}
	rm.mu.RUnlock()
	if !ok {
		return 0, fmt.Errorf("transfer session not found")
	}

	if err := os.MkdirAll(filepath.Dir(partPath), 0755); err != nil {
		return 0, err
	}

	f, err := os.OpenFile(partPath, os.O_CREATE|os.O_WRONLY, 0644)
	if err != nil {
		return 0, fmt.Errorf("unable to open part file: %w", err)
	}
	defer f.Close()

	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return 0, fmt.Errorf("unable to seek to offset %d: %w", offset, err)
	}

	written, err := io.Copy(f, body)
	if err != nil {
		return written, fmt.Errorf("write error: %w", err)
	}

	newOffset := offset + written
	rm.mu.Lock()
	if r, exists := rm.records[id]; exists {
		if newOffset > r.ReceivedBytes {
			r.ReceivedBytes = newOffset
		}
		r.UpdatedAt = time.Now().Format(time.RFC3339)
		rm.persistThrottledLocked()
	}
	rm.mu.Unlock()

	return newOffset, nil
}

func (rm *ResumeManager) Finalize(id string) (*TransferState, error) {
	rm.mu.Lock()
	rec, ok := rm.records[id]
	if !ok {
		rm.mu.Unlock()
		return nil, fmt.Errorf("transfer session not found")
	}
	partPath := rec.PartPath
	finalPath := rec.FinalPath
	expectedHash := rec.ExpectedHash
	rm.mu.Unlock()

	if expectedHash != "" {
		actualHash, err := ComputeFileSHA256(partPath)
		if err != nil {
			return nil, fmt.Errorf("hash verification read failed: %w", err)
		}
		if actualHash != expectedHash {
			rm.MarkFailed(id, "Verification failed (checksum mismatch). Retry transfer.")
			return nil, fmt.Errorf("checksum mismatch")
		}
	}

	if err := os.Rename(partPath, finalPath); err != nil {
		return nil, fmt.Errorf("failed to finalize file: %w", err)
	}

	rm.mu.Lock()
	defer rm.mu.Unlock()
	rec, ok = rm.records[id]
	if !ok {
		return nil, fmt.Errorf("transfer was cancelled or removed")
	}
	rec.Status = "completed"
	rec.ReceivedBytes = rec.TotalSize
	rec.ErrorMessage = ""
	rec.UpdatedAt = time.Now().Format(time.RFC3339)
	_ = rm.persistLocked()
	cp := *rec
	return &cp, nil
}

func (rm *ResumeManager) MarkPaused(id, msg string) {
	rm.mu.Lock()
	defer rm.mu.Unlock()
	if rec, ok := rm.records[id]; ok {
		rec.Status = "paused"
		rec.ErrorMessage = msg
		rec.UpdatedAt = time.Now().Format(time.RFC3339)
		_ = rm.persistLocked()
	}
}

func (rm *ResumeManager) MarkFailed(id, msg string) {
	rm.mu.Lock()
	defer rm.mu.Unlock()
	if rec, ok := rm.records[id]; ok {
		rec.Status = "failed"
		rec.ErrorMessage = msg
		rec.UpdatedAt = time.Now().Format(time.RFC3339)
		_ = rm.persistLocked()
	}
}

func (rm *ResumeManager) Discard(id string) error {
	rm.mu.Lock()
	defer rm.mu.Unlock()
	if rec, ok := rm.records[id]; ok {
		if rec.PartPath != "" {
			_ = os.Remove(rec.PartPath)
		}
		delete(rm.records, id)
		return rm.persistLocked()
	}
	return nil
}

func ComputeFileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// ClearHistory removes completed, failed, and cancelled transfer records while keeping active transfers intact.
func (rm *ResumeManager) ClearHistory() int {
	rm.mu.Lock()
	defer rm.mu.Unlock()
	removed := 0
	for id, rec := range rm.records {
		if rec.Status != "in_progress" {
			delete(rm.records, id)
			removed++
		}
	}
	if removed > 0 {
		_ = rm.persistLocked()
	}
	return removed
}

// IsCancelled reports whether a transfer has been cancelled by the user.
func (rm *ResumeManager) IsCancelled(id string) bool {
	rm.mu.RLock()
	defer rm.mu.RUnlock()
	rec, ok := rm.records[id]
	return ok && rec.Status == "cancelled"
}

// Cancel marks a transfer as cancelled and removes any incomplete .qdrop.part file.
func (rm *ResumeManager) Cancel(id string) bool {
	rm.mu.Lock()
	defer rm.mu.Unlock()
	rec, ok := rm.records[id]
	if !ok {
		return false
	}
	rec.Status = "cancelled"
	rec.ErrorMessage = "Cancelled by user."
	rec.UpdatedAt = time.Now().Format(time.RFC3339)
	if rec.PartPath != "" {
		_ = os.Remove(rec.PartPath)
	}
	_ = rm.persistLocked()
	return true
}

// RecordCompletedReceive records a directly saved file (e.g. Web Share upload or Phone File pull) as completed.
func (rm *ResumeManager) RecordCompletedReceive(rec TransferState) {
	rm.mu.Lock()
	defer rm.mu.Unlock()
	rec.Direction = "receive"
	rec.Status = "completed"
	rec.UpdatedAt = time.Now().Format(time.RFC3339)
	rm.records[rec.ID] = &rec
	_ = rm.persistLocked()
}

func (rm *ResumeManager) RemoveByDevice(deviceID string) {
	if deviceID == "" {
		return
	}
	rm.mu.Lock()
	defer rm.mu.Unlock()
	changed := false
	for id, rec := range rm.records {
		if rec.DeviceID == deviceID {
			if rec.PartPath != "" {
				_ = os.Remove(rec.PartPath)
			}
			delete(rm.records, id)
			changed = true
		}
	}
	if changed {
		_ = rm.persistLocked()
	}
}
