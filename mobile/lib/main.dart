import 'dart:async';
import 'dart:io';
import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'models/models.dart';
import 'screens/clipboard_vault_screen.dart';
import 'screens/devices_screen.dart';
import 'screens/permission_gate_screen.dart';
import 'screens/settings_screen.dart';
import 'screens/shelf_screen.dart';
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
  late final ThemeData _lightTheme;
  late final ThemeData _darkTheme;
  late final Widget _homeWidget;
  String _themeMode = 'system';

  @override
  void initState() {
    super.initState();
    _transferService = TransferService(_store);
    _receiver = LocalReceiver(_store, _transferService);
    _lightTheme = _buildLightTheme();
    _darkTheme = _buildDarkTheme();
    _homeWidget = PermissionGateScreen(
      child: MainShell(store: _store, transferService: _transferService),
    );
    _store.addListener(_onThemeChanged);
    unawaited(_bootstrapAsync());
  }

  void _onThemeChanged() {
    final next = _store.settings.themeMode;
    if (next != _themeMode && mounted) {
      setState(() => _themeMode = next);
    }
  }

  Future<void> _bootstrapAsync() async {
    await _store.init();
    await NotificationService.init(onApprovalAction: _store.resolvePendingApproval);
    await _receiver.start();
    if (_store.settings.backgroundReceiverService) {
      unawaited(NativeBridge.startBackgroundService());
    } else {
      unawaited(NativeBridge.stopBackgroundService());
    }
    unawaited(_transferService.refreshOnlineStatuses());
    _startClipboardSyncWatcher();
  }

  Timer? _clipSyncTimer;
  String _lastClipSeen = '';

  @override
  void dispose() {
    _store.removeListener(_onThemeChanged);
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
      pageTransitionsTheme: const PageTransitionsTheme(
        builders: {
          TargetPlatform.android: FadeUpwardsPageTransitionsBuilder(),
          TargetPlatform.iOS: FadeUpwardsPageTransitionsBuilder(),
        },
      ),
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
      pageTransitionsTheme: const PageTransitionsTheme(
        builders: {
          TargetPlatform.android: FadeUpwardsPageTransitionsBuilder(),
          TargetPlatform.iOS: FadeUpwardsPageTransitionsBuilder(),
        },
      ),
      appBarTheme: const AppBarTheme(
        backgroundColor: bg,
        surfaceTintColor: Colors.transparent,
        elevation: 0,
      ),
    );
  }

  @override
  Widget build(BuildContext context) {
    return MaterialApp(
      title: 'QuickDrop LAN',
      debugShowCheckedModeBanner: false,
      themeMode: _resolveThemeMode(_themeMode),
      theme: _lightTheme,
      darkTheme: _darkTheme,
      builder: (context, child) {
        final mq = MediaQuery.of(context);
        final clamped = mq.textScaler.clamp(minScaleFactor: 0.85, maxScaleFactor: 1.12);
        return MediaQuery(
          data: mq.copyWith(textScaler: clamped),
          child: child ?? const SizedBox.shrink(),
        );
      },
      home: _homeWidget,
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
  late final List<Widget> _pages;

  @override
  void initState() {
    super.initState();
    _pages = [
      DevicesScreen(
        store: widget.store,
        transferService: widget.transferService,
        onOpenTransfers: () => _selectTab(2),
      ),
      ShelfScreen(
        store: widget.store,
        transferService: widget.transferService,
        onOpenTransfers: () => _selectTab(2),
      ),
      TransfersScreen(transferService: widget.transferService),
      SettingsScreen(store: widget.store, transferService: widget.transferService),
    ];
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
      _selectTab(2);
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
      body: IndexedStack(
        index: _tab,
        children: _pages,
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
                final itemWidth = constraints.maxWidth / 4;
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
                          icon: Icons.photo_library_rounded,
                          label: 'Shelf',
                          selected: _tab == 1,
                          onTap: () => _selectTab(1),
                        ),
                        _SmoothNavItem(
                          icon: Icons.swap_vert_rounded,
                          label: 'Queue',
                          selected: _tab == 2,
                          onTap: () => _selectTab(2),
                        ),
                        _SmoothNavItem(
                          icon: Icons.settings_rounded,
                          label: 'Settings',
                          selected: _tab == 3,
                          onTap: () => _selectTab(3),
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
            child: Padding(
              padding: const EdgeInsets.symmetric(horizontal: 4),
              child: FittedBox(
                fit: BoxFit.scaleDown,
                child: Column(
                  mainAxisAlignment: MainAxisAlignment.center,
                  mainAxisSize: MainAxisSize.min,
                  children: [
                    Icon(icon, size: 19, color: fg),
                    const SizedBox(height: 2),
                    Text(
                      label,
                      maxLines: 1,
                      softWrap: false,
                      style: TextStyle(
                        fontSize: 11,
                        fontWeight: selected ? FontWeight.w800 : FontWeight.w600,
                        color: fg,
                      ),
                    ),
                  ],
                ),
              ),
            ),
          ),
        ),
      ),
    );
  }
}
