import 'dart:io';
import 'package:flutter/material.dart';
import 'package:permission_handler/permission_handler.dart';
import '../widgets/app_dialog.dart';

class PermissionGateScreen extends StatefulWidget {
  final Widget child;
  const PermissionGateScreen({super.key, required this.child});

  @override
  State<PermissionGateScreen> createState() => _PermissionGateScreenState();
}

class _PermissionGateScreenState extends State<PermissionGateScreen> with WidgetsBindingObserver {
  bool _checking = true;
  bool _cameraOk = false;
  bool _storageOk = false;
  bool _notificationOk = false;
  bool _autoRequested = false;

  bool get _allGranted => _cameraOk && _storageOk && _notificationOk;

  @override
  void initState() {
    super.initState();
    WidgetsBinding.instance.addObserver(this);
    _checkAndAutoRequest();
  }

  @override
  void dispose() {
    WidgetsBinding.instance.removeObserver(this);
    super.dispose();
  }

  @override
  void didChangeAppLifecycleState(AppLifecycleState state) {
    if (state == AppLifecycleState.resumed) {
      _checkStatusOnly();
    }
  }

  Future<bool> _isStorageGranted() async {
    if (!Platform.isAndroid) return true;
    final manage = await Permission.manageExternalStorage.status;
    if (manage.isGranted) return true;
    final legacy = await Permission.storage.status;
    return legacy.isGranted;
  }

  Future<void> _checkStatusOnly() async {
    if (!Platform.isAndroid) {
      if (mounted) {
        setState(() {
          _cameraOk = true;
          _storageOk = true;
          _notificationOk = true;
          _checking = false;
        });
      }
      return;
    }

    final cam = await Permission.camera.isGranted;
    final stor = await _isStorageGranted();
    final notif = await Permission.notification.isGranted;

    if (!mounted) return;
    setState(() {
      _cameraOk = cam;
      _storageOk = stor;
      _notificationOk = notif;
      _checking = false;
    });
  }

  Future<void> _checkAndAutoRequest() async {
    await _checkStatusOnly();
    if (!_allGranted && !_autoRequested && Platform.isAndroid && mounted) {
      _autoRequested = true;
      await _requestAllMissing(showPopupIfDenied: false);
    }
  }

  Future<void> _requestCamera() async {
    final res = await Permission.camera.request();
    await _checkStatusOnly();
    if (res.isPermanentlyDenied && mounted) {
      final open = await AppDialog.confirm(
        context,
        title: 'Camera Permission Blocked',
        message: 'Camera permission was permanently denied. Open Android permission settings to allow it.',
        confirmLabel: 'Open Settings',
      );
      if (open) await openAppSettings();
    }
  }

  Future<void> _requestNotification() async {
    final res = await Permission.notification.request();
    await _checkStatusOnly();
    if (res.isPermanentlyDenied && mounted) {
      final open = await AppDialog.confirm(
        context,
        title: 'Notification Permission Blocked',
        message: 'Notification permission was permanently denied. Open Android permission settings to allow it.',
        confirmLabel: 'Open Settings',
      );
      if (open) await openAppSettings();
    }
  }

  Future<void> _requestStorage() async {
    var res = await Permission.manageExternalStorage.request();
    if (!res.isGranted) {
      final legacy = await Permission.storage.request();
      if (legacy.isGranted) res = legacy;
    }
    await _checkStatusOnly();
    if (!res.isGranted && res.isPermanentlyDenied && mounted) {
      final open = await AppDialog.confirm(
        context,
        title: 'Storage Access Required',
        message: 'Allow "All files access" so QuickDrop can save received files into /QuickDrop/ folders.',
        confirmLabel: 'Open Settings',
      );
      if (open) await openAppSettings();
    }
  }

  Future<void> _requestAllMissing({bool showPopupIfDenied = true}) async {
    if (!_cameraOk) {
      await Permission.camera.request();
      await _checkStatusOnly();
    }
    if (!_notificationOk) {
      await Permission.notification.request();
      await _checkStatusOnly();
    }
    if (!_storageOk) {
      var res = await Permission.manageExternalStorage.request();
      if (!res.isGranted) {
        await Permission.storage.request();
      }
      await _checkStatusOnly();
    }

    if (showPopupIfDenied && !_allGranted && mounted) {
      await AppDialog.warning(
        context,
        title: 'Permissions Required',
        message: 'Please allow all required permissions (Camera, Storage, Notifications) to use QuickDrop LAN.',
      );
    }
  }

  @override
  Widget build(BuildContext context) {
    if (_allGranted) {
      return widget.child;
    }

    final cs = Theme.of(context).colorScheme;
    return Scaffold(
      body: SafeArea(
        child: _checking
            ? const Center(child: CircularProgressIndicator())
            : Padding(
                padding: const EdgeInsets.fromLTRB(20, 28, 20, 24),
                child: Column(
                  crossAxisAlignment: CrossAxisAlignment.stretch,
                  children: [
                    Center(
                      child: Container(
                        padding: const EdgeInsets.all(18),
                        decoration: BoxDecoration(
                          color: cs.primaryContainer,
                          shape: BoxShape.circle,
                        ),
                        child: Icon(Icons.verified_user_rounded, size: 42, color: cs.onPrimaryContainer),
                      ),
                    ),
                    const SizedBox(height: 18),
                    const Text(
                      'Permissions Required',
                      textAlign: TextAlign.center,
                      style: TextStyle(fontSize: 22, fontWeight: FontWeight.w800),
                    ),
                    const SizedBox(height: 8),
                    Text(
                      'Grant these essential permissions once to start transferring files and scanning PC QR codes.',
                      textAlign: TextAlign.center,
                      style: TextStyle(color: cs.onSurfaceVariant, fontSize: 13.5, height: 1.4),
                    ),
                    const SizedBox(height: 24),

                    _PermTile(
                      icon: Icons.camera_alt_rounded,
                      title: 'Camera Access',
                      subtitle: 'Scan pairing QR codes shown on your PC',
                      granted: _cameraOk,
                      onAllow: _requestCamera,
                    ),
                    const SizedBox(height: 12),
                    _PermTile(
                      icon: Icons.folder_rounded,
                      title: 'Storage & All Files Access',
                      subtitle: 'Save and send files in /QuickDrop/ folders',
                      granted: _storageOk,
                      onAllow: _requestStorage,
                    ),
                    const SizedBox(height: 12),
                    _PermTile(
                      icon: Icons.notifications_active_rounded,
                      title: 'Notifications',
                      subtitle: 'Show live transfer progress and incoming alerts',
                      granted: _notificationOk,
                      onAllow: _requestNotification,
                    ),

                    const Spacer(),
                    FilledButton.icon(
                      onPressed: () => _requestAllMissing(showPopupIfDenied: true),
                      icon: const Icon(Icons.lock_open_rounded),
                      label: const Text('Grant All Permissions', style: TextStyle(fontWeight: FontWeight.w700)),
                      style: FilledButton.styleFrom(
                        padding: const EdgeInsets.symmetric(vertical: 16),
                        shape: RoundedRectangleBorder(borderRadius: BorderRadius.circular(14)),
                      ),
                    ),
                  ],
                ),
              ),
      ),
    );
  }
}

class _PermTile extends StatelessWidget {
  final IconData icon;
  final String title;
  final String subtitle;
  final bool granted;
  final VoidCallback onAllow;

  const _PermTile({
    required this.icon,
    required this.title,
    required this.subtitle,
    required this.granted,
    required this.onAllow,
  });

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    return Container(
      padding: const EdgeInsets.all(14),
      decoration: BoxDecoration(
        color: cs.surfaceContainerLow,
        borderRadius: BorderRadius.circular(16),
        border: Border.all(
          color: granted ? Colors.green.withValues(alpha: 0.5) : cs.outlineVariant.withValues(alpha: 0.6),
        ),
      ),
      child: Row(
        children: [
          Container(
            padding: const EdgeInsets.all(10),
            decoration: BoxDecoration(
              color: (granted ? Colors.green : cs.primary).withValues(alpha: 0.14),
              borderRadius: BorderRadius.circular(12),
            ),
            child: Icon(icon, color: granted ? Colors.green : cs.primary, size: 22),
          ),
          const SizedBox(width: 14),
          Expanded(
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                Text(title, style: const TextStyle(fontWeight: FontWeight.w600, fontSize: 14.5)),
                const SizedBox(height: 2),
                Text(subtitle, style: TextStyle(color: cs.onSurfaceVariant, fontSize: 12)),
              ],
            ),
          ),
          const SizedBox(width: 8),
          if (granted)
            const Icon(Icons.check_circle_rounded, color: Colors.green, size: 26)
          else
            FilledButton.tonal(
              onPressed: onAllow,
              style: FilledButton.styleFrom(padding: const EdgeInsets.symmetric(horizontal: 14)),
              child: const Text('Allow'),
            ),
        ],
      ),
    );
  }
}
