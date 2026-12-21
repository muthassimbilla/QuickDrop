# QuickDrop LAN — Ultra-Fast Unified Monorepo (PC Tray + Mobile App)

Both the **Windows System Tray PC Software (`pc/`)** and **Android/iOS Flutter Mobile App (`mobile/`)** live in a single GitHub repository with ultra-fast cached CI/CD and zero artifact storage bloat.

## Ultra-Fast Build Optimizations
- **PC (`build-pc.yml`):** Cross-compiles the native Windows `.exe` on fast `ubuntu-latest` with Go module caching (~25–35 seconds per build!).
- **Android (`build-mobile.yml`):** Uses Flutter SDK + Pub + Gradle caching, parallel Gradle flags (`-Xmx4G`, `org.gradle.parallel=true`), and targets all real phones (`android-arm,android-arm64`) while skipping slow x86 emulator ABIs.
- **Zero Artifact Storage + Auto-Cleanup:** Sends `.exe` / `.apk` (or `-error.txt`) straight to Telegram, uses 0 MB artifact storage, and auto-deletes previous failed/cancelled runs upon every successful build.

## Required GitHub Secrets
- `TELEGRAM_BOT_TOKEN`
- `TELEGRAM_CHAT_ID`
- *(Optional Android Release Signing)* `KEYSTORE_BASE64`, `KEYSTORE_PASSWORD`, `KEY_ALIAS`, `KEY_PASSWORD`
