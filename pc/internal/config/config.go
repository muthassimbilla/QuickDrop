package config

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const (
	DuplicateAutoRename = "auto_rename"
	DuplicateOverwrite  = "overwrite"
	DuplicateSkip       = "skip"
)

type TrustedDevice struct {
	ID                string `json:"id"`
	Name              string `json:"name"`
	DeviceType        string `json:"device_type"` // "phone" or "pc"
	Token             string `json:"token"`
	Trusted           bool   `json:"trusted"`            // Per-device Auto-Accept toggle
	RemoteAllowed     bool   `json:"remote_allowed"`     // Per-device PC Remote Media/Volume/Lock permission
	ScreenshotAllowed bool   `json:"screenshot_allowed"` // Per-device PC Screenshot request permission
	LastIP            string `json:"last_ip"`
	LastPort          int    `json:"last_port"`
	PairedAt          string `json:"paired_at"`
}

type Settings struct {
	DeviceID             string                   `json:"device_id"`
	DeviceName           string                   `json:"device_name"`
	Port                 int                      `json:"port"`
	DiscoveryPort        int                      `json:"discovery_port"`
	SaveDir              string                   `json:"save_dir"`
	StartWithWindows     bool                     `json:"start_with_windows"`
	ContextMenu          bool                     `json:"context_menu"`
	GlobalAutoAccept     bool                     `json:"global_auto_accept"`
	AutoCopyText         bool                     `json:"auto_copy_text"`
	AutoOpenLinks        bool                     `json:"auto_open_links"`
	SaveClipboardHistory bool                     `json:"save_clipboard_history"`
	AutoSyncClipboard    bool                     `json:"auto_sync_clipboard"`
	OtpMirrorPopup       bool                     `json:"otp_mirror_popup"`
	AllowRemoteControl   bool                     `json:"allow_remote_control"`
	AllowScreenshot      bool                     `json:"allow_screenshot"`
	FloatingBubble       bool                     `json:"floating_bubble"`
	EdgePortal           bool                     `json:"edge_portal"`
	EdgePortalSide       string                   `json:"edge_portal_side"`
	ReceivePopupCard     bool                     `json:"receive_popup_card"`
	AutoOrganize         bool                     `json:"auto_organize"`
	KeepAwake            bool                     `json:"keep_awake"`
	SoundEnabled         bool                     `json:"sound_enabled"`
	DuplicatePolicy      string                   `json:"duplicate_policy"`
	PairToken            string                   `json:"pair_token"`
	TrustedDevices       map[string]TrustedDevice `json:"trusted_devices"`
}

type Store struct {
	mu       sync.RWMutex
	filePath string
	data     Settings
}

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}

func defaultSaveDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(".", "QuickDrop")
	}
	return filepath.Join(home, "Downloads", "QuickDrop")
}

func defaultConfigDir() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		return filepath.Join(".", ".quickdrop")
	}
	return filepath.Join(dir, "QuickDrop")
}

func Load() (*Store, error) {
	cfgDir := defaultConfigDir()
	if err := os.MkdirAll(cfgDir, 0755); err != nil {
		return nil, fmt.Errorf("failed to create config directory: %w", err)
	}

	host, _ := os.Hostname()
	if host == "" {
		host = "QuickDrop-PC"
	}

	defaults := Settings{
		DeviceID:             "pc-" + randomHex(6),
		DeviceName:           host,
		Port:                 53317,
		DiscoveryPort:        53318,
		SaveDir:              defaultSaveDir(),
		StartWithWindows:     true,
		ContextMenu:          true,
		GlobalAutoAccept:     true,
		AutoCopyText:         true,
		AutoOpenLinks:        true,
		SaveClipboardHistory: true,
		AutoSyncClipboard:    false,
		OtpMirrorPopup:       true,
		AllowRemoteControl:   false,
		AllowScreenshot:      true,
		FloatingBubble:       false,
		EdgePortal:           true,
		EdgePortalSide:       "right",
		ReceivePopupCard:     true,
		AutoOrganize:         true,
		KeepAwake:            true,
		SoundEnabled:         true,
		DuplicatePolicy:      DuplicateAutoRename,
		PairToken:            randomHex(16),
		TrustedDevices:       make(map[string]TrustedDevice),
	}

	s := &Store{
		filePath: filepath.Join(cfgDir, "config.json"),
		data:     defaults,
	}

	raw, err := os.ReadFile(s.filePath)
	if err == nil {
		if jsonErr := json.Unmarshal(raw, &s.data); jsonErr == nil {
			if s.data.TrustedDevices == nil {
				s.data.TrustedDevices = make(map[string]TrustedDevice)
			}
			if s.data.Port == 0 {
				s.data.Port = 53317
			}
			if s.data.DiscoveryPort == 0 {
				s.data.DiscoveryPort = 53318
			}
			if s.data.SaveDir == "" {
				s.data.SaveDir = defaultSaveDir()
			}
			if s.data.PairToken == "" {
				s.data.PairToken = randomHex(16)
			}
			if s.data.DuplicatePolicy == "" {
				s.data.DuplicatePolicy = DuplicateAutoRename
			}
			if s.data.EdgePortalSide == "" {
				s.data.EdgePortalSide = "right"
				s.data.EdgePortal = true
				s.data.ReceivePopupCard = true
				_ = s.Save()
			}
			return s, nil
		}
	}

	if err := s.Save(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Store) Get() Settings {
	s.mu.RLock()
	defer s.mu.RUnlock()
	cp := s.data
	cp.TrustedDevices = make(map[string]TrustedDevice, len(s.data.TrustedDevices))
	for k, v := range s.data.TrustedDevices {
		cp.TrustedDevices[k] = v
	}
	return cp
}

func (s *Store) Update(fn func(*Settings)) error {
	s.mu.Lock()
	fn(&s.data)
	s.mu.Unlock()
	return s.Save()
}

func (s *Store) Save() error {
	s.mu.RLock()
	raw, err := json.MarshalIndent(s.data, "", "  ")
	s.mu.RUnlock()
	if err != nil {
		return err
	}
	tmp := s.filePath + ".tmp"
	if err := os.WriteFile(tmp, raw, 0600); err != nil {
		return err
	}
	return os.Rename(tmp, s.filePath)
}

func (s *Store) UpsertDevice(dev TrustedDevice) error {
	return s.Update(func(cfg *Settings) {
		if existing, ok := cfg.TrustedDevices[dev.ID]; ok {
			if dev.Token == "" {
				dev.Token = existing.Token
			}
			if dev.PairedAt == "" {
				dev.PairedAt = existing.PairedAt
			}
			// Preserve explicit remote/screenshot permissions on reconnect
			dev.RemoteAllowed = existing.RemoteAllowed
			dev.ScreenshotAllowed = existing.ScreenshotAllowed
		} else if dev.PairedAt == "" {
			dev.PairedAt = time.Now().Format(time.RFC3339)
		}
		cfg.TrustedDevices[dev.ID] = dev
	})
}

func (s *Store) UpdateDeviceEndpoint(id, ip string, port int) {
	if id == "" || ip == "" {
		return
	}
	s.mu.Lock()
	dev, ok := s.data.TrustedDevices[id]
	if !ok || (dev.LastIP == ip && (port <= 0 || dev.LastPort == port)) {
		s.mu.Unlock()
		return
	}
	dev.LastIP = ip
	if port > 0 {
		dev.LastPort = port
	}
	s.data.TrustedDevices[id] = dev
	s.mu.Unlock()
	_ = s.Save()
}

func (s *Store) SetDeviceTrusted(id string, trusted bool) error {
	return s.Update(func(cfg *Settings) {
		if dev, ok := cfg.TrustedDevices[id]; ok {
			dev.Trusted = trusted
			cfg.TrustedDevices[id] = dev
		}
	})
}

func (s *Store) SetDevicePermissions(id string, trusted, remoteAllowed, screenshotAllowed bool) error {
	return s.Update(func(cfg *Settings) {
		if dev, ok := cfg.TrustedDevices[id]; ok {
			dev.Trusted = trusted
			dev.RemoteAllowed = remoteAllowed
			dev.ScreenshotAllowed = screenshotAllowed
			cfg.TrustedDevices[id] = dev
		}
	})
}

func (s *Store) RemoveDevice(id string) error {
	return s.Update(func(cfg *Settings) {
		delete(cfg.TrustedDevices, id)
	})
}

func (s *Store) IsAuthorized(deviceID, token string) (bool, bool) {
	s.mu.RLock()
	dev, ok := s.data.TrustedDevices[deviceID]
	pairTok := s.data.PairToken
	globalAuto := s.data.GlobalAutoAccept
	s.mu.RUnlock()

	if ok && dev.Token == token {
		return true, globalAuto && dev.Trusted
	}
	if deviceID != "" && pairTok != "" && token == pairTok {
		_ = s.UpsertDevice(TrustedDevice{
			ID:         deviceID,
			Name:       "Paired Mobile",
			DeviceType: "phone",
			Token:      token,
			Trusted:    true,
		})
		return true, globalAuto
	}
	return false, false
}

func (s *Store) ConfigDir() string {
	return filepath.Dir(s.filePath)
}
