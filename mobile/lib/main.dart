import 'dart:async';
import 'dart:io';
import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'models/models.dart';
import 'screens/clipboard_vault_screen.dart';
import 'screens/devices_screen.dart';
import 'screens/permission_gate_screen.dart';
import 'screens/settings_screen.dart';
import 'screens/transfers_screen.dart';
import 'services/device_store.dart';
import 'services/local_receiver.dart';
import 'services/native_bridge.dart';
import 'services/notification_service.dart';
import 'services/transfer_service.dart';
import 'widgets/app_dialog.dart';

void main() {
  WidgetsFlutterBinding.ensureInitialized();
  runApp(const QuickDropRoot());
}

class QuickDropRoot extends StatefulWidget {
  const QuickDropRoot({super.key});

  @override
  State<QuickDropRoot> createState() => _QuickDropRootState();
}

class _QuickDropRootState extends State<QuickDropRoot> {
  final DeviceStore _store = DeviceStore();
  late final TransferService _transferService;
  late final LocalReceiver _receiver;

  @override
  void initState() {
    super.initState();
    _transferService = TransferService(_store);
    _receiver = LocalReceiver(_store, _transferService);
    unawaited(_bootstrapAsync());
  }

  Future<void> _bootstrapAsync() async {
    await _store.init();
    await NotificationService.init(onApprovalAction: _store.resolvePendingApproval);
    await _receiver.start();
    if (_store.settings.backgroundReceiverService) {
      unawaited(NativeBridge.startBackgroundService());
    }
    unawaited(_transferService.refreshOnlineStatuses());
    _startClipboardSyncWatcher();
  }

  Timer? _clipSyncTimer;
  String _lastClipSeen = '';

  @override
  void dispose() {
    _clipSyncTimer?.cancel();
    super.dispose();
  }

  void _startClipboardSyncWatcher() {
    _clipSyncTimer?.cancel();
    _clipSyncTimer = Timer.periodic(const Duration(milliseconds: 2500), (_) async {
      if (!_store.settings.autoSyncClipboard) return;
      try {
        final data = await Clipboard.getData(Clipboard.kTextPlain);
        final txt = data?.text?.trim() ?? '';
        if (txt.isEmpty || txt == _lastClipSeen || txt.length > 65536) return;
        _lastClipSeen = txt;
        if (LocalReceiver.isRecentSyncEcho(txt)) return;
        for (final dev in _store.devices) {
          if (dev.isOnline) {
            unawaited(_transferService.sendText(dev, txt).catchError((_) => false));
          }
        }
      } catch (_) {}
    });
  }

  ThemeMode _resolveThemeMode(String mode) {
    switch (mode) {
      case 'light':
        return ThemeMode.light;
      case 'dark':
        return ThemeMode.dark;
      default:
        return ThemeMode.system;
    }
  }

  ThemeData _buildLightTheme() {
    const primary = Color(0xFF007AFF);
    const secondary = Color(0xFF34C759);
    const bg = Color(0xFFF2F2F7);
    const surface = Color(0xFFFFFFFF);
    const surfaceLow = Color(0xFFFFFFFF);
    const surfaceHigh = Color(0xFFE5E5EA);

    final cs = ColorScheme.fromSeed(
      seedColor: primary,
      brightness: Brightness.light,
      primary: primary,
      secondary: secondary,
      surface: bg,
    ).copyWith(
      surfaceContainerLow: surfaceLow,
      surfaceContainer: surface,
      surfaceContainerHigh: surfaceHigh,
      primaryContainer: const Color(0xFFDCEBFF),
      onPrimaryContainer: const Color(0xFF0051B3),
      outlineVariant: const Color(0xFFE5E5EA),
      onSurface: const Color(0xFF1C1C1E),
      onSurfaceVariant: const Color(0xFF6E6E73),
    );

    return ThemeData(
      useMaterial3: true,
      colorScheme: cs,
      scaffoldBackgroundColor: bg,
      appBarTheme: const AppBarTheme(
        backgroundColor: bg,
        surfaceTintColor: Colors.transparent,
        elevation: 0,
      ),
    );
  }

  ThemeData _buildDarkTheme() {
    const primary = Color(0xFF0A84FF);
    const secondary = Color(0xFF30D158);
    const bg = Color(0xFF000000);
    const surface = Color(0xFF1C1C1E);
    const surfaceHigh = Color(0xFF2C2C2E);

    final cs = ColorScheme.fromSeed(
      seedColor: primary,
      brightness: Brightness.dark,
      primary: primary,
      secondary: secondary,
      surface: bg,
    ).copyWith(
      surfaceContainerLow: surface,
      surfaceContainer: surface,
      surfaceContainerHigh: surfaceHigh,
      onPrimary: Colors.white,
      primaryContainer: const Color(0xFF1A3150),
      onPrimaryContainer: const Color(0xFF64B5FF),
      outlineVariant: const Color(0xFF38383A),
      onSurface: const Color(0xFFF5F5F7),
      onSurfaceVariant: const Color(0xFF98989D),
    );

    return ThemeData(
      useMaterial3: true,
      colorScheme: cs,
      scaffoldBackgroundColor: bg,
      appBarTheme: const AppBarTheme(
        backgroundColor: bg,
        surfaceTintColor: Colors.transparent,
        elevation: 0,
      ),
    );
  }

  @override
  Widget build(BuildContext context) {
    return AnimatedBuilder(
      animation: _store,
      builder: (context, _) {
        return MaterialApp(
          title: 'QuickDrop LAN',
          debugShowCheckedModeBanner: false,
          themeMode: _resolveThemeMode(_store.settings.themeMode),
          theme: _buildLightTheme(),
          darkTheme: _buildDarkTheme(),
          home: PermissionGateScreen(
            child: MainShell(store: _store, transferService: _transferService),
          ),
        );
      },
    );
  }
}

class MainShell extends StatefulWidget {
  final DeviceStore store;
  final TransferService transferService;
  const MainShell({super.key, required this.store, required this.transferService});

  @override
  State<MainShell> createState() => _MainShellState();
}

class _MainShellState extends State<MainShell> {
  int _tab = 0;

  @override
  void initState() {
    super.initState();
    NativeBridge.initShareListener(_handleSharedPayload);
    WidgetsBinding.instance.addPostFrameCallback((_) async {
      final initial = await NativeBridge.consumeInitialShare();
      if (initial != null && mounted) {
        _handleSharedPayload(initial);
      }
    });
  }

  void _selectTab(int idx) {
    if (_tab == idx) return;
    HapticFeedback.selectionClick();
    setState(() => _tab = idx);
  }

  Future<void> _handleSharedPayload(SharedPayload payload) async {
    if (!mounted || payload.isEmpty) return;
    await widget.transferService.refreshOnlineStatuses();
    if (!mounted) return;
    final devices = widget.store.devices;
    if (devices.isEmpty) {
      await AppDialog.warning(
        context,
        title: 'No Paired Device',
        message: 'Pair your PC first via Scan QR before sharing files or links.',
      );
      return;
    }
    final onlineDevs = devices.where((d) => d.isOnline).toList();
    if (onlineDevs.isEmpty) {
      await AppDialog.warning(
        context,
        title: 'No PC Online',
        message: 'Open QuickDrop on your PC on the same Wi-Fi/Hotspot and share again.',
      );
      return;
    }

    // Smart instant send when exactly 1 PC is online (zero extra tap!)
    SavedDevice? chosen;
    if (onlineDevs.length == 1) {
      chosen = onlineDevs.first;
    } else {
      chosen = await showDialog<SavedDevice>(
        context: context,
        barrierDismissible: false,
        builder: (ctx) => AlertDialog(
          shape: RoundedRectangleBorder(borderRadius: BorderRadius.circular(20)),
          icon: Icon(Icons.share_rounded, size: 32, color: Theme.of(ctx).colorScheme.primary),
          title: Text(
            payload.files.isNotEmpty
                ? 'Send ${payload.files.length} Shared File(s)'
                : 'Send Shared Text / Link',
            textAlign: TextAlign.center,
            style: const TextStyle(fontWeight: FontWeight.w700),
          ),
          content: SizedBox(
            width: double.maxFinite,
            child: Column(
              mainAxisSize: MainAxisSize.min,
              children: [
                const Text('Select an online PC to send immediately:', style: TextStyle(fontSize: 13)),
                const SizedBox(height: 10),
                ...onlineDevs.map((d) => ListTile(
                      shape: RoundedRectangleBorder(borderRadius: BorderRadius.circular(12)),
                      leading: const Icon(Icons.computer_rounded),
                      title: Text(d.name, style: const TextStyle(fontWeight: FontWeight.w600)),
                      subtitle: Text('${d.ip} • Online'),
                      trailing: const Icon(Icons.send_rounded),
                      onTap: () => Navigator.pop(ctx, d),
                    )),
              ],
            ),
          ),
          actions: [
            OutlinedButton(onPressed: () => Navigator.pop(ctx), child: const Text('Cancel')),
          ],
        ),
      );
    }

    if (chosen == null || !mounted) return;
    if (payload.files.isNotEmpty) {
      final files = payload.files.map((p) => File(p)).where((f) => f.existsSync()).toList();
      if (files.isEmpty) return;
      await widget.transferService.enqueueFiles(chosen, files);
      if (!mounted) return;
      _selectTab(1);
      await AppDialog.success(
        context,
        title: 'Shared Files Queued',
        message: 'Sending ${files.length} file(s) to ${chosen.name}.',
      );
    } else if (payload.text.trim().isNotEmpty) {
      try {
        final copied = await widget.transferService.sendText(chosen, payload.text.trim());
        if (!mounted) return;
        await AppDialog.success(
          context,
          title: 'Shared Text Sent',
          message: copied ? 'Sent & auto-copied to ${chosen.name} clipboard!' : 'Delivered to ${chosen.name}.',
        );
      } catch (e) {
        if (!mounted) return;
        await AppDialog.error(context, title: 'Send Failed', message: e.toString().replaceFirst('Exception: ', ''));
      }
    }
  }

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    final isDark = Theme.of(context).brightness == Brightness.dark;
    final pages = [
      KeyedSubtree(
        key: const ValueKey(0),
        child: DevicesScreen(
          store: widget.store,
          transferService: widget.transferService,
          onOpenTransfers: () => _selectTab(1),
        ),
      ),
      KeyedSubtree(
        key: const ValueKey(1),
        child: TransfersScreen(transferService: widget.transferService),
      ),
      KeyedSubtree(
        key: const ValueKey(2),
        child: SettingsScreen(store: widget.store, transferService: widget.transferService),
      ),
    ];

    return Scaffold(
      extendBody: true,
      appBar: AppBar(
        title: Row(
          children: [
            ClipRRect(
              borderRadius: BorderRadius.circular(10),
              child: Image.asset(
                'assets/logo.png',
                width: 34,
                height: 34,
                fit: BoxFit.cover,
              ),
            ),
            const SizedBox(width: 10),
            const Text('QuickDrop LAN', style: TextStyle(fontWeight: FontWeight.w800, fontSize: 19)),
          ],
        ),
        actions: [
          Padding(
            padding: const EdgeInsets.only(right: 8),
            child: IconButton.filledTonal(
              tooltip: 'Clipboard History Vault',
              icon: const Icon(Icons.content_paste_rounded, size: 20),
              onPressed: () => Navigator.of(context).push(
                MaterialPageRoute(builder: (_) => ClipboardVaultScreen(store: widget.store, transferService: widget.transferService)),
              ),
            ),
          ),
        ],
      ),
      body: Column(
        children: [
          _DynamicPortPill(
            store: widget.store,
            transferService: widget.transferService,
            onTapTransfers: () => _selectTab(1),
          ),
          Expanded(
            child: AnimatedSwitcher(
              duration: const Duration(milliseconds: 220),
              switchInCurve: Curves.easeOutCubic,
              switchOutCurve: Curves.easeInCubic,
              transitionBuilder: (child, anim) {
                final slide = Tween<Offset>(begin: const Offset(0, 0.02), end: Offset.zero).animate(anim);
                return FadeTransition(
                  opacity: anim,
                  child: SlideTransition(position: slide, child: child),
                );
              },
              child: pages[_tab],
            ),
          ),
        ],
      ),
      bottomNavigationBar: SafeArea(
        child: Padding(
          padding: const EdgeInsets.fromLTRB(18, 0, 18, 12),
          child: Container(
            height: 62,
            padding: const EdgeInsets.all(6),
            decoration: BoxDecoration(
              color: cs.surfaceContainer,
              borderRadius: BorderRadius.circular(30),
              border: Border.all(color: cs.outlineVariant.withValues(alpha: 0.7)),
              boxShadow: [
                BoxShadow(
                  color: Colors.black.withValues(alpha: isDark ? 0.42 : 0.09),
                  blurRadius: 22,
                  offset: const Offset(0, 8),
                ),
              ],
            ),
            child: LayoutBuilder(
              builder: (context, constraints) {
                final itemWidth = constraints.maxWidth / 3;
                return Stack(
                  children: [
                    // Silky-smooth sliding active pill capsule
                    AnimatedPositioned(
                      duration: const Duration(milliseconds: 280),
                      curve: Curves.easeOutCubic,
                      left: _tab * itemWidth,
                      top: 0,
                      bottom: 0,
                      width: itemWidth,
                      child: Container(
                        decoration: BoxDecoration(
                          color: cs.primaryContainer,
                          borderRadius: BorderRadius.circular(24),
                        ),
                      ),
                    ),
                    Row(
                      children: [
                        _SmoothNavItem(
                          icon: Icons.devices_rounded,
                          label: 'Devices',
                          selected: _tab == 0,
                          onTap: () => _selectTab(0),
                        ),
                        _SmoothNavItem(
                          icon: Icons.swap_vert_rounded,
                          label: 'Transfers',
                          selected: _tab == 1,
                          onTap: () => _selectTab(1),
                        ),
                        _SmoothNavItem(
                          icon: Icons.settings_rounded,
                          label: 'Settings',
                          selected: _tab == 2,
                          onTap: () => _selectTab(2),
                        ),
                      ],
                    ),
                  ],
                );
              },
            ),
          ),
        ),
      ),
    );
  }
}

class _SmoothNavItem extends StatelessWidget {
  final IconData icon;
  final String label;
  final bool selected;
  final VoidCallback onTap;

  const _SmoothNavItem({
    required this.icon,
    required this.label,
    required this.selected,
    required this.onTap,
  });

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    final fg = selected ? cs.onPrimaryContainer : cs.onSurfaceVariant;
    return Expanded(
      child: GestureDetector(
        onTap: onTap,
        behavior: HitTestBehavior.opaque,
        child: Center(
          child: AnimatedScale(
            duration: const Duration(milliseconds: 220),
            curve: Curves.easeOutCubic,
            scale: selected ? 1.03 : 0.96,
            child: Row(
              mainAxisAlignment: MainAxisAlignment.center,
              mainAxisSize: MainAxisSize.min,
              children: [
                Icon(icon, size: 20, color: fg),
                const SizedBox(width: 6),
                Text(
                  label,
                  style: TextStyle(
                    fontSize: 12.5,
                    fontWeight: selected ? FontWeight.w800 : FontWeight.w600,
                    color: fg,
                  ),
                ),
              ],
            ),
          ),
        ),
      ),
    );
  }
}

class _DynamicPortPill extends StatelessWidget {
  final DeviceStore store;
  final TransferService transferService;
  final VoidCallback onTapTransfers;

  const _DynamicPortPill({
    required this.store,
    required this.transferService,
    required this.onTapTransfers,
  });

  String _fmtSpeed(double bps) {
    if (bps <= 0) return '';
    final mb = bps / (1024 * 1024);
    if (mb >= 1) return '${mb.toStringAsFixed(1)} MB/s';
    final kb = bps / 1024;
    return '${kb.toStringAsFixed(0)} KB/s';
  }

  @override
  Widget build(BuildContext context) {
    return AnimatedBuilder(
      animation: Listenable.merge([store, transferService]),
      builder: (context, _) {
        TransferItem? active;
        for (final t in transferService.queue) {
          if (t.status == TransferStatus.inProgress || t.status == TransferStatus.queued) {
            active = t;
            break;
          }
        }
        final onlineCount = store.devices.where((d) => d.isOnline).length;
        final isActive = active != null;
        final pct = isActive ? (active.progress * 100).round().clamp(0, 100) : 0;
        final speed = isActive ? _fmtSpeed(active.speedBytesPerSec) : '';

        return Padding(
          padding: const EdgeInsets.fromLTRB(16, 2, 16, 6),
          child: Center(
            child: GestureDetector(
              onTap: onTapTransfers,
              child: AnimatedContainer(
                duration: const Duration(milliseconds: 260),
                curve: Curves.easeOutCubic,
                width: isActive ? 316 : 186,
                padding: EdgeInsets.symmetric(
                  horizontal: isActive ? 14 : 12,
                  vertical: isActive ? 8 : 5,
                ),
                decoration: BoxDecoration(
                  color: const Color(0xFF0A0A0C),
                  borderRadius: BorderRadius.circular(999),
                  border: Border.all(
                    color: isActive
                        ? const Color(0xFF0A84FF).withValues(alpha: 0.7)
                        : Colors.white.withValues(alpha: 0.14),
                    width: 0.8,
                  ),
                  boxShadow: [
                    BoxShadow(
                      color: Colors.black.withValues(alpha: 0.25),
                      blurRadius: 12,
                      offset: const Offset(0, 4),
                    ),
                  ],
                ),
                child: isActive
                    ? Column(
                        mainAxisSize: MainAxisSize.min,
                        children: [
                          Row(
                            children: [
                              Icon(
                                active.direction == 'receive'
                                    ? Icons.arrow_downward_rounded
                                    : Icons.arrow_upward_rounded,
                                size: 14,
                                color: active.direction == 'receive'
                                    ? const Color(0xFF30D158)
                                    : const Color(0xFF0A84FF),
                              ),
                              const SizedBox(width: 6),
                              Expanded(
                                child: Text(
                                  active.fileName,
                                  maxLines: 1,
                                  overflow: TextOverflow.ellipsis,
                                  style: const TextStyle(
                                    color: Colors.white,
                                    fontSize: 11.5,
                                    fontWeight: FontWeight.w600,
                                  ),
                                ),
                              ),
                              const SizedBox(width: 6),
                              Text(
                                speed.isNotEmpty ? '$pct% • $speed' : '$pct%',
                                style: const TextStyle(
                                  color: Color(0xFF64B5FF),
                                  fontSize: 11,
                                  fontWeight: FontWeight.w700,
                                ),
                              ),
                            ],
                          ),
                          const SizedBox(height: 5),
                          ClipRRect(
                            borderRadius: BorderRadius.circular(99),
                            child: LinearProgressIndicator(
                              value: active.progress,
                              minHeight: 3,
                              backgroundColor: Colors.white.withValues(alpha: 0.14),
                              valueColor: AlwaysStoppedAnimation<Color>(
                                active.direction == 'receive'
                                    ? const Color(0xFF30D158)
                                    : const Color(0xFF0A84FF),
                              ),
                            ),
                          ),
                        ],
                      )
                    : Row(
                        mainAxisAlignment: MainAxisAlignment.center,
                        mainAxisSize: MainAxisSize.min,
                        children: [
                          Container(
                            width: 7,
                            height: 7,
                            decoration: BoxDecoration(
                              shape: BoxShape.circle,
                              color: onlineCount > 0
                                  ? const Color(0xFF30D158)
                                  : const Color(0xFF636366),
                            ),
                          ),
                          const SizedBox(width: 7),
                          Flexible(
                            child: Text(
                              onlineCount > 0
                                  ? '$onlineCount PC Online'
                                  : 'QuickDrop Ready',
                              maxLines: 1,
                              overflow: TextOverflow.ellipsis,
                              style: const TextStyle(
                                color: Color(0xFFF5F5F7),
                                fontSize: 11.5,
                                fontWeight: FontWeight.w600,
                              ),
                            ),
                          ),
                        ],
                      ),
              ),
            ),
          ),
        );
      },
    );
  }
}
