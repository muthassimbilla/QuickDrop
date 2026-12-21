# QuickDrop LAN — PC System Tray Agent (Phase 2 Complete)

Minimal, Bluetooth-style Windows System Tray software written in **Go** (zero CGO, single tiny `.exe`, 100% English UI).

## Phase 2 Complete Features
- **Two-Way Transfers (Phone ↔ PC & PC ↔ PC):** Send files, whole folders (preserving folder tree), and clipboard/custom text directly from the System Tray or Windows Explorer right-click menu.
- **Windows Explorer Right-Click Menu:** Toggle `"Send via QuickDrop"` in the tray menu (uses `HKCU`, no Admin needed).
- **Manual Accept / Decline Prompt:** When Auto-Accept is disabled for a device, PC shows a Toast notification and Accept/Decline prompt before saving.
- **Native Windows Toast Notifications & One-Click Firewall Fix:** Real-time alerts for copied text, received files, and a one-click `"Fix Windows Firewall"` button in Settings.
- **Auto-Versioned GitHub Actions + Telegram Delivery:** Builds `QuickDrop-PC-v1.1.<run>.exe` and sends the file (or `-error.txt` on build error) directly to your Telegram chat.

## Required GitHub Secrets
- `TELEGRAM_BOT_TOKEN`
- `TELEGRAM_CHAT_ID`
