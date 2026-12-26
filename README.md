<div align="center">

# QuickDrop LAN

**Ultra-fast, zero-internet local network file, folder, clipboard, and cross-device transfer suite for Windows & Android.**

[![Go](https://img.shields.io/badge/PC%20Client-Go%201.22%20(CGO__ENABLED%3D0)-00ADD8?style=flat-square&logo=go&logoColor=white)](pc/)
[![Flutter](https://img.shields.io/badge/Mobile%20App-Flutter%20(Android%208.0%2B)-02569B?style=flat-square&logo=flutter&logoColor=white)](mobile/)
[![Platform](https://img.shields.io/badge/Platform-Windows%2010%2F11%20%E2%80%A2%20Android-4F46E5?style=flat-square)](#architecture)
[![Releases](https://img.shields.io/badge/Releases-Automated%20CI%2FCD-10B981?style=flat-square&logo=githubactions&logoColor=white)](#cicd--automated-releases)

</div>

---

## Overview

**QuickDrop LAN** is a lightweight, privacy-first monorepo pairing a native **Windows desktop utility** (`pc/`) with a **Flutter mobile client** (`mobile/`). Built for maximum local-network throughput over Wi-Fi, Ethernet LAN, Mobile Hotspot, or USB Tethering, it transfers gigabyte-scale files, nested folder trees, live clipboard text/images, and PC screenshots with zero cloud intermediaries and zero internet dependency.

---

## Key Features

### High-Speed Transfer Engine
- **Resumable Chunked Streaming:** Transfers large files in 512 KB chunks with real-time EMA speed telemetry, ETA calculation, and automatic resume from `.qdrop.part` checkpoints after disconnects.
- **Folder Structure Preservation:** Sends entire directory trees recursively while preserving exact relative paths.
- **SHA-256 Integrity Verification:** Automatically verifies file checksums in a background isolate/goroutine for fast, corruption-free delivery.
- **Transfer Queue Control:** Pause, resume, cancel active transfers immediately on either side, and clear completed history with one click.
- **Smart Auto-Organization:** Automatically categorizes incoming files into `Photos/`, `Videos/`, `Audio/`, `Documents/`, `Archives/`, `Programs/`, `Folders/`, and `Others/` (configurable in Settings).

### Windows Desktop Hub (`pc/`)
- **Ultra-Light Native Shell:** Pure Go (`CGO_ENABLED=0`) backend + pre-warmed Win32 WebView2 Hub (0 ms instant open from System Tray) with native Windows 11 DWM Dark/Light titlebar sync and Per-Monitor V2 DPI scaling.
- **IDM-Style Workspace:** Compact top action ribbon, clean two-section sidebar (`Transfers` & `Tools`), dense live transfer table, and Windows Explorer right-click **Send with QuickDrop** context menu integration.
- **Draggable Floating Drop Bubble:** Always-on-top mini drop zone for instant drag-and-drop sending from any window, with smart `Show / Hide Floating Drop` state sync.
- **PC-to-PC Direct LAN Pairing:** Auto-discovers nearby QuickDrop PCs over UDP broadcast (`:53318`) for two-way pairing via Pair Code or manual IP address.
- **Wireless Phone File Browser:** Browse and pull files directly from a paired Android phone (`DCIM/Camera`, `Download`, `Pictures`, `Documents`, `QuickDrop`) over Wi-Fi without a USB cable.
- **Web Share Mode (LAN + Optional Public Internet):** Spin up a temporary `/share/<token>` browser portal with a QR code so any device (iPhone, Mac, Linux, or guest PC) can download/upload without installing an app—plus an optional one-click ephemeral **Cloudflare Quick Tunnel** (`*.trycloudflare.com`) for sharing outside your local network.

### Android Mobile App (`mobile/`)
- **Unified Compact UI:** Mirrors the desktop Light/Dark design language (Electric Indigo & Emerald palette) with modal dialogs, live status strips, search, and category chips.
- **Smart Android Share Sheet:** Share photos, videos, documents, or URLs directly from Gallery, WhatsApp, Chrome, or File Manager to **QuickDrop LAN**—auto-sends immediately when a single paired PC is online.
- **Auto Two-Way Clipboard Sync:** Opt-in, loop-safe clipboard synchronization between paired PCs and phones, plus a persistent 30-item **Clipboard Vault** supporting both text and images.
- **PC Remote & Instant Screenshot:** Control paired PC media playback, system volume, screen lock, or capture and receive a full PC screenshot directly on your phone (controlled by per-device permissions).
- **Play Protect-Clean Manifest:** Zero invasive permissions—no `BIND_NOTIFICATION_LISTENER_SERVICE`, no SMS read, and no Accessibility service.

### Automated In-App Updates
- Both the Windows Hub and Android app query GitHub Releases directly for platform-specific tags (`pc-v*` and `mobile-v*`) and provide one-click direct downloads for the latest Windows Setup `.exe` or Android `.apk`.

---

## Architecture

```text
QuickDrop-LAN/
├── .github/workflows/
│   ├── build-pc.yml          # Cross-compiles Windows Setup + Portable EXE, publishes pc-v* Release
│   └── build-mobile.yml      # Builds slim arm64 Release APK, publishes mobile-v* Release
├── pc/
│   ├── main.go               # Single-instance launcher, tray bootstrap, version metadata
│   ├── installer.nsi         # MUI2 NSIS Windows Setup installer with Smart Upgrade
│   ├── internal/
│   │   ├── config/           # Thread-safe JSON settings & trusted device store
│   │   ├── network/          # HTTP/WebSocket server, UDP discovery, chunked client, Web Share, PC-to-PC
│   │   ├── platform/         # Win32 DWM chrome, WebView2 host, clipboard, startup, Explorer menu
│   │   ├── storage/          # Resumable transfer state manager & auto-categorizer
│   │   └── tray/             # System tray lifecycle & quick actions
└── mobile/
    ├── lib/
    │   ├── main.dart         # App root, theme engine, Share Sheet & clipboard watcher
    │   ├── models/           # Device, transfer queue, settings & clipboard vault models
    │   ├── screens/          # Devices, Transfers, Device Detail, QR Scanner, Vault, Settings
    │   ├── services/         # Local HTTP receiver, chunked transfer engine, native bridge
    │   └── widgets/          # Modal dialog system & shared UI components
    └── android_native/       # Kotlin MethodChannel bridge & foreground background service
```

### Network Ports & Protocols

| Port | Protocol | Purpose |
| :--- | :--- | :--- |
| `53317` | TCP (HTTP + WebSocket) | File chunk upload/download, pairing, clipboard sync, remote commands, Web Share portal |
| `53318` | UDP (Broadcast) | Zero-config LAN peer discovery for phones and PCs on the same subnet |

---

## Quick Start

### 1. Pair Phone ↔ PC
1. Launch **QuickDrop LAN** on Windows (runs quietly in the System Tray; click the icon to open the Hub).
2. Click **Pair QR** in the top ribbon.
3. Open **QuickDrop LAN** on Android, tap **Scan QR**, and scan the PC screen. Both devices are now paired two-way.

### 2. Pair PC ↔ PC
1. Open **QuickDrop LAN** on both PCs on the same Wi-Fi or LAN.
2. Go to **Paired Devices** — nearby QuickDrop PCs appear automatically under **PC-to-PC Direct Pairing**.
3. Click **Pair PC** (or enter the other PC's IP + Pair Code manually) to connect two-way.

### 3. Share Without Installing an App (Web Share)
1. Open the **Web Share** tab in the PC Hub and click **Start Web Share**.
2. Add files to share and scan the **Local Wi-Fi QR** from any phone or browser—or click **Enable Public Link** to generate a temporary HTTPS link that works over mobile data anywhere.

---

## Building from Source

### Windows PC Client
Requires **Go 1.22+** (cross-compiles cleanly from Linux or builds natively on Windows):
```bash
cd pc
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -ldflags="-H windowsgui -s -w" -o QuickDrop-PC.exe .
```

### Android Mobile App
Requires **Flutter (stable)** and **JDK 17**:
```bash
cd mobile
flutter pub get
flutter build apk --release --target-platform=android-arm64
```

---

## CI/CD & Automated Releases

Every push to `main` triggers targeted workflows (`pc/**` → `build-pc.yml`, `mobile/**` → `build-mobile.yml`) that:
1. Build production binaries (`QuickDrop-PC-Setup-v*.exe`, `QuickDrop-PC-Portable-v*.exe`, and slim `arm64` `QuickDrop-Mobile-v*-release.apk`).
2. Automatically publish platform-scoped **GitHub Releases** (`pc-v*` and `mobile-v*`) using the built-in `GITHUB_TOKEN` (powers in-app **Check Updates**).
3. Optionally deliver build outputs (or failure logs) to Telegram and clean up old failed runs.

### Optional Repository Secrets

| Secret | Platform | Purpose |
| :--- | :--- | :--- |
| `TELEGRAM_BOT_TOKEN`, `TELEGRAM_CHAT_ID` | PC & Mobile | Instant Telegram delivery of built binaries & error logs |
| `WIN_CERT_BASE64`, `WIN_CERT_PASSWORD` | PC | Authenticode signing via `osslsigncode` |
| `KEYSTORE_BASE64`, `KEYSTORE_PASSWORD`, `KEY_ALIAS`, `KEY_PASSWORD` | Mobile | Custom Android release keystore signing |

---

## Security & Privacy

- **Local-First by Design:** All paired transfers stay strictly inside your local network—no telemetry, no accounts, and no third-party relay servers.
- **Authenticated Endpoints:** Every device-to-device API call requires a paired `X-Device-ID` and `X-Auth-Token` header.
- **Granular Permissions:** Auto-Accept, Remote Control, and PC Screenshot access can be toggled per paired device.
- **Ephemeral Public Sharing:** Cloudflare Quick Tunnels are strictly opt-in, protected by a random session token, and terminated immediately when you stop Web Share or exit the app.
