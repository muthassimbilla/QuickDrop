import 'dart:async';
import 'dart:io';
import 'package:flutter/material.dart';
import 'models/models.dart';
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
    await NotificationService.init();
    await _receiver.start();
    unawaited(_transferService.refreshOnlineStatuses());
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

  @override
  Widget build(BuildContext context) {
    return AnimatedBuilder(
      animation: _store,
      builder: (context, _) {
        return MaterialApp(
          title: 'QuickDrop LAN',
          debugShowCheckedModeBanner: false,
          themeMode: _resolveThemeMode(_store.settings.themeMode),
          theme: ThemeData(
            useMaterial3: true,
            colorScheme: ColorScheme.fromSeed(
              seedColor: const Color(0xFF0284C7),
              brightness: Brightness.light,
              surface: const Color(0xFFF6F8FC),
            ),
            scaffoldBackgroundColor: const Color(0xFFF6F8FC),
            appBarTheme: const AppBarTheme(
              backgroundColor: Color(0xFFF6F8FC),
              surfaceTintColor: Colors.transparent,
              elevation: 0,
            ),
          ),
          darkTheme: ThemeData(
            useMaterial3: true,
            colorScheme: ColorScheme.fromSeed(
              seedColor: const Color(0xFF38BDF8),
              brightness: Brightness.dark,
              surface: const Color(0xFF0B1120),
            ),
            scaffoldBackgroundColor: const Color(0xFF0B1120),
            appBarTheme: const AppBarTheme(
              backgroundColor: Color(0xFF0B1120),
              surfaceTintColor: Colors.transparent,
              elevation: 0,
            ),
          ),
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

  Future<void> _handleSharedPayload(SharedPayload payload) async {
    if (!mounted || payload.isEmpty) return;
    final devices = widget.store.devices;
    if (devices.isEmpty) {
      await AppDialog.warning(
        context,
        title: 'No Paired Device',
        message: 'Pair your PC first via Scan QR before sharing files from File Manager.',
      );
      return;
    }

    final chosen = await showDialog<SavedDevice>(
      context: context,
      barrierDismissible: false,
      builder: (ctx) => AlertDialog(
        shape: RoundedRectangleBorder(borderRadius: BorderRadius.circular(24)),
        icon: Icon(Icons.share_rounded, size: 34, color: Theme.of(ctx).colorScheme.primary),
        title: Text(
          payload.files.isNotEmpty
              ? 'Send ${payload.files.length} Shared File(s)'
              : 'Send Shared Text',
          textAlign: TextAlign.center,
          style: const TextStyle(fontWeight: FontWeight.w700),
        ),
        content: SizedBox(
          width: double.maxFinite,
          child: Column(
            mainAxisSize: MainAxisSize.min,
            children: [
              const Text('Select a paired PC to send immediately:', style: TextStyle(fontSize: 13)),
              const SizedBox(height: 12),
              ...devices.map((d) => ListTile(
                    shape: RoundedRectangleBorder(borderRadius: BorderRadius.circular(14)),
                    leading: const Icon(Icons.computer_rounded),
                    title: Text(d.name, style: const TextStyle(fontWeight: FontWeight.w600)),
                    subtitle: Text(d.ip),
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

    if (chosen == null || !mounted) return;
    if (payload.files.isNotEmpty) {
      final files = payload.files.map((p) => File(p)).where((f) => f.existsSync()).toList();
      if (files.isEmpty) return;
      await widget.transferService.enqueueFiles(chosen, files);
      if (!mounted) return;
      setState(() => _tab = 1);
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
    final pages = [
      DevicesScreen(
        store: widget.store,
        transferService: widget.transferService,
        onOpenTransfers: () => setState(() => _tab = 1),
      ),
      TransfersScreen(transferService: widget.transferService),
      SettingsScreen(store: widget.store),
    ];

    return Scaffold(
      extendBody: true,
      appBar: AppBar(
        title: Row(
          children: [
            Container(
              width: 30,
              height: 30,
              decoration: BoxDecoration(
                borderRadius: BorderRadius.circular(9),
                gradient: const LinearGradient(colors: [Color(0xFF0284C7), Color(0xFF06B6D4)]),
              ),
              child: const Icon(Icons.bolt_rounded, color: Colors.white, size: 19),
            ),
            const SizedBox(width: 10),
            const Text('QuickDrop LAN', style: TextStyle(fontWeight: FontWeight.w800, fontSize: 19)),
          ],
        ),
      ),
      body: pages[_tab],
      bottomNavigationBar: SafeArea(
        child: Padding(
          padding: const EdgeInsets.fromLTRB(18, 0, 18, 12),
          child: Container(
            padding: const EdgeInsets.symmetric(horizontal: 8, vertical: 8),
            decoration: BoxDecoration(
              color: cs.surfaceContainerHigh,
              borderRadius: BorderRadius.circular(28),
              border: Border.all(color: cs.outlineVariant.withValues(alpha: 0.45)),
              boxShadow: [
                BoxShadow(
                  color: Colors.black.withValues(alpha: Theme.of(context).brightness == Brightness.dark ? 0.35 : 0.08),
                  blurRadius: 18,
                  offset: const Offset(0, 6),
                ),
              ],
            ),
            child: Row(
              mainAxisAlignment: MainAxisAlignment.spaceAround,
              children: [
                _NavPillItem(
                  icon: Icons.devices_rounded,
                  label: 'Devices',
                  selected: _tab == 0,
                  onTap: () => setState(() => _tab = 0),
                ),
                _NavPillItem(
                  icon: Icons.swap_vert_rounded,
                  label: 'Transfers',
                  selected: _tab == 1,
                  onTap: () => setState(() => _tab = 1),
                ),
                _NavPillItem(
                  icon: Icons.settings_rounded,
                  label: 'Settings',
                  selected: _tab == 2,
                  onTap: () => setState(() => _tab = 2),
                ),
              ],
            ),
          ),
        ),
      ),
    );
  }
}

class _NavPillItem extends StatelessWidget {
  final IconData icon;
  final String label;
  final bool selected;
  final VoidCallback onTap;

  const _NavPillItem({
    required this.icon,
    required this.label,
    required this.selected,
    required this.onTap,
  });

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    return Expanded(
      child: GestureDetector(
        onTap: onTap,
        behavior: HitTestBehavior.opaque,
        child: AnimatedContainer(
          duration: const Duration(milliseconds: 220),
          curve: Curves.easeOutCubic,
          padding: const EdgeInsets.symmetric(vertical: 10, horizontal: 12),
          decoration: BoxDecoration(
            color: selected ? cs.primaryContainer : Colors.transparent,
            borderRadius: BorderRadius.circular(22),
          ),
          child: Row(
            mainAxisAlignment: MainAxisAlignment.center,
            children: [
              Icon(
                icon,
                size: 21,
                color: selected ? cs.onPrimaryContainer : cs.onSurfaceVariant,
              ),
              if (selected) ...[
                const SizedBox(width: 7),
                Flexible(
                  child: Text(
                    label,
                    style: TextStyle(
                      fontSize: 13,
                      fontWeight: FontWeight.w800,
                      color: cs.onPrimaryContainer,
                    ),
                    overflow: TextOverflow.ellipsis,
                  ),
                ),
              ],
            ],
          ),
        ),
      ),
    );
  }
}
