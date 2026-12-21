# QuickDrop LAN — Flutter Mobile App (Phase 2 Complete)

Lightweight, 100% English-UI Android & iOS app built to work seamlessly with **QuickDrop PC**.

## Phase 2 Complete Features
- **Two-Way Resumable Chunked Transfers:** Both Phone → PC and PC → Phone support 2 MB streaming chunks, `.qdrop.part` crash-proof resume, and SHA-256 verification.
- **Live Progress Notifications & Anti-Sleep:** Ongoing Android status-bar progress notifications + `WakelockPlus` + 1-tap Battery Optimization Exemption in Settings for uninterrupted multi-hour transfers.
- **Per-Device Trusted Auto-Accept & Manual Approval:** Toggle Auto-Accept per device; untrusted transfers display an Accept / Decline card + notification before saving.
- **Auto-Organized Storage + Intact Folders:** Auto-creates `/Internal Storage/QuickDrop/` with `Photos`, `Videos`, `Audio`, `Archives`, `Documents/{PDF,Word,Excel,PowerPoint,Text,Other}`, `Apps`, `Others`, and `Folders/` (preserving transferred folder trees).
- **Auto-Versioned Release APK + Telegram Delivery:** GitHub Actions builds `QuickDrop-Mobile-v1.1.<run>-release.apk` and sends it (or `-error.txt` on failure) directly to Telegram.

## Required GitHub Secrets
- `TELEGRAM_BOT_TOKEN`
- `TELEGRAM_CHAT_ID`
- Optional Release Signing Secrets: `KEYSTORE_BASE64`, `KEYSTORE_PASSWORD`, `KEY_ALIAS`, `KEY_PASSWORD`
