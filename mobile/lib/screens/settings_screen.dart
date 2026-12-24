import 'dart:io';
import 'package:flutter/material.dart';
import 'package:permission_handler/permission_handler.dart';
import '../services/device_store.dart';
import '../services/native_bridge.dart';
import '../services/transfer_service.dart';
import '../widgets/app_dialog.dart';

class SettingsScreen extends StatefulWidget {
  final DeviceStore store;
  final TransferService transferService;
  const SettingsScreen({super.key, required this.store, required this.transferService});

  @override
  State<SettingsScreen> createState() => _SettingsScreenState();
}

class _SettingsScreenState extends State<SettingsScreen> with WidgetsBindingObserver {
  bool _batteryExempt = true;
  bool _otpAccessGranted = false;

  @override
  void initState() {
    super.initState();
    WidgetsBinding.instance.addObserver(this);
    _checkBatteryStatus();
  }

  @override
  void dispose() {
    WidgetsBinding.instance.removeObserver(this);
    super.dispose();
  }

  @override
  void didChangeAppLifecycleState(AppLifecycleState state) {
    if (state == AppLifecycleState.resumed) {
      _checkBatteryStatus();
    }
  }

  Future<void> _checkBatteryStatus() async {
    if (!Platform.isAndroid) return;
    final granted = await Permission.ignoreBatteryOptimizations.isGranted;
    final otpOk = await NativeBridge.isOtpAccessGranted();
    if (mounted) {
      setState(() { _batteryExempt = granted; _otpAccessGranted = otpOk; });
    }
  }

  Future<void> _editDeviceName() async {
    final ctrl = TextEditingController(text: widget.store.settings.deviceName);
    final saved = await showDialog<bool>(
      context: context,
      barrierDismissible: false,
      builder: (ctx) => AlertDialog(
        shape: RoundedRectangleBorder(borderRadius: BorderRadius.circular(24)),
        icon: Icon(Icons.badge_rounded, size: 32, color: Theme.of(ctx).colorScheme.primary),
        title: const Text('Device Display Name', textAlign: TextAlign.center, style: TextStyle(fontWeight: FontWeight.w700)),
        content: TextField(
          controller: ctrl,
          autofocus: true,
          decoration: const InputDecoration(
            labelText: 'Phone Name',
            hintText: 'e.g. My Android Phone',
            border: OutlineInputBorder(),
          ),
        ),
        actionsAlignment: MainAxisAlignment.center,
        actions: [
          OutlinedButton(onPressed: () => Navigator.pop(ctx, false), child: const Text('Cancel')),
          const SizedBox(width: 8),
          FilledButton(onPressed: () => Navigator.pop(ctx, true), child: const Text('Save')),
        ],
      ),
    );
    if (saved == true && ctrl.text.trim().isNotEmpty) {
      widget.store.settings.deviceName = ctrl.text.trim();
      await widget.store.saveSettings();
      if (mounted) {
        await AppDialog.success(
          context,
          title: 'Device Name Updated',
          message: 'Your phone will now appear as "${widget.store.settings.deviceName}".',
        );
      }
    }
  }

  Future<void> _requestBatteryExemption() async {
    final status = await Permission.ignoreBatteryOptimizations.request();
    await _checkBatteryStatus();
    if (!mounted) return;
    if (status.isGranted || _batteryExempt) {
      await AppDialog.success(
        context,
        title: 'Battery Optimization Disabled',
        message: 'Unrestricted background mode is enabled for uninterrupted multi-hour transfers.',
      );
    } else {
      await AppDialog.warning(
        context,
        title: 'Battery Exemption Needed',
        message: 'Allow unrestricted battery usage in Android Settings for long background transfers.',
      );
    }
  }

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    return AnimatedBuilder(
      animation: widget.store,
      builder: (context, _) {
        final s = widget.store.settings;
        return ListView(
          padding: const EdgeInsets.fromLTRB(16, 12, 16, 100),
          children: [
            Text('DEVICE IDENTITY', style: TextStyle(fontSize: 11.5, fontWeight: FontWeight.w800, letterSpacing: 1.1, color: cs.onSurfaceVariant)),
            const SizedBox(height: 8),
            Container(
              decoration: BoxDecoration(
                color: cs.surfaceContainerLow,
                borderRadius: BorderRadius.circular(22),
                border: Border.all(color: cs.outlineVariant.withValues(alpha: 0.7)),
              ),
              child: ListTile(
                contentPadding: const EdgeInsets.symmetric(horizontal: 16, vertical: 6),
                leading: Container(
                  padding: const EdgeInsets.all(10),
                  decoration: BoxDecoration(
                    color: cs.primaryContainer,
                    borderRadius: BorderRadius.circular(14),
                  ),
                  child: Icon(Icons.smartphone_rounded, color: cs.onPrimaryContainer),
                ),
                title: const Text('Device Display Name', style: TextStyle(fontWeight: FontWeight.w700, fontSize: 14.5)),
                subtitle: Text(s.deviceName, style: TextStyle(color: cs.primary, fontWeight: FontWeight.w600)),
                trailing: FilledButton.tonal(
                  onPressed: _editDeviceName,
                  child: const Text('Edit'),
                ),
              ),
            ),
            const SizedBox(height: 20),

            Text('APPEARANCE', style: TextStyle(fontSize: 11.5, fontWeight: FontWeight.w800, letterSpacing: 1.1, color: cs.onSurfaceVariant)),
            const SizedBox(height: 8),
            Container(
              decoration: BoxDecoration(
                color: cs.surfaceContainerLow,
                borderRadius: BorderRadius.circular(22),
                border: Border.all(color: cs.outlineVariant.withValues(alpha: 0.7)),
              ),
              padding: const EdgeInsets.all(15),
              child: Column(
                crossAxisAlignment: CrossAxisAlignment.start,
                children: [
                  const Text('App Theme', style: TextStyle(fontWeight: FontWeight.w700, fontSize: 14.5)),
                  const SizedBox(height: 4),
                  Text(
                    'Follows your phone Light/Dark theme automatically when set to System.',
                    style: TextStyle(fontSize: 12, color: cs.onSurfaceVariant),
                  ),
                  const SizedBox(height: 12),
                  SizedBox(
                    width: double.infinity,
                    child: SegmentedButton<String>(
                      segments: const [
                        ButtonSegment(value: 'system', label: Text('System'), icon: Icon(Icons.brightness_auto_rounded, size: 16)),
                        ButtonSegment(value: 'light', label: Text('Light'), icon: Icon(Icons.light_mode_rounded, size: 16)),
                        ButtonSegment(value: 'dark', label: Text('Dark'), icon: Icon(Icons.dark_mode_rounded, size: 16)),
                      ],
                      selected: {s.themeMode},
                      onSelectionChanged: (val) {
                        s.themeMode = val.first;
                        widget.store.saveSettings();
                      },
                    ),
                  ),
                ],
              ),
            ),
            const SizedBox(height: 20),

            Text('TRANSFER & CLIPBOARD', style: TextStyle(fontSize: 11.5, fontWeight: FontWeight.w800, letterSpacing: 1.1, color: cs.onSurfaceVariant)),
            const SizedBox(height: 8),
            Container(
              decoration: BoxDecoration(
                color: cs.surfaceContainerLow,
                borderRadius: BorderRadius.circular(22),
                border: Border.all(color: cs.outlineVariant.withValues(alpha: 0.7)),
              ),
              child: Column(
                children: [
                  SwitchListTile(
                    title: const Text('Global Auto-Accept', style: TextStyle(fontWeight: FontWeight.w600)),
                    subtitle: const Text('Accept files from trusted devices automatically'),
                    value: s.globalAutoAccept,
                    onChanged: (v) {
                      s.globalAutoAccept = v;
                      widget.store.saveSettings();
                    },
                  ),
                  const Divider(height: 1),
                  SwitchListTile(
                    title: const Text('Auto Two-Way Clipboard Sync', style: TextStyle(fontWeight: FontWeight.w600)),
                    subtitle: const Text('Automatically sync copied text with online PCs'),
                    value: s.autoSyncClipboard,
                    onChanged: (v) {
                      s.autoSyncClipboard = v;
                      widget.store.saveSettings();
                    },
                  ),
                  const Divider(height: 1),
                  SwitchListTile(
                    title: const Text('Mirror Phone OTPs to PC', style: TextStyle(fontWeight: FontWeight.w600)),
                    subtitle: Text(_otpAccessGranted
                        ? 'Sends ONLY verification OTP codes to your PC popup'
                        : 'Requires Notification Access permission for OTP detection'),
                    value: s.otpMirrorEnabled,
                    onChanged: (v) async {
                      if (v && !_otpAccessGranted) {
                        final open = await AppDialog.confirm(
                          context,
                          title: 'Enable OTP Access',
                          message: 'Allow QuickDrop OTP Mirror in Android Notification Access so ONLY verification OTP codes can be sent to your PC.',
                          confirmLabel: 'Open Settings',
                        );
                        if (open) {
                          await NativeBridge.openOtpAccessSettings();
                        }
                      }
                      s.otpMirrorEnabled = v;
                      widget.store.saveSettings();
                    },
                  ),
                  const Divider(height: 1),
                  ListTile(
                    leading: Icon(Icons.system_update_rounded, color: cs.primary),
                    title: const Text('Check for Updates (GitHub)', style: TextStyle(fontWeight: FontWeight.w600)),
                    subtitle: const Text('Check latest QuickDrop LAN release'),
                    trailing: FilledButton.tonal(
                      onPressed: () async {
                        try {
                          final info = await widget.transferService.checkGitHubUpdate();
                          if (!context.mounted) return;
                          final avail = info['update_available'] == true;
                          final url = (info['url'] ?? '').toString();
                          if (avail && url.isNotEmpty) {
                            final go = await AppDialog.confirm(
                              context,
                              title: 'Update Available (${info['latest']})',
                              message: '${info['message']}. Open GitHub to download?',
                              confirmLabel: 'Download',
                            );
                            if (go) await NativeBridge.openUrl(url);
                          } else {
                            await AppDialog.success(
                              context,
                              title: 'Up to Date',
                              message: (info['message'] ?? 'You are running the latest version.').toString(),
                            );
                          }
                        } catch (e) {
                          if (context.mounted) {
                            await AppDialog.error(context, title: 'Update Check Failed', message: e.toString());
                          }
                        }
                      },
                      child: const Text('Check'),
                    ),
                  ),
                  const Divider(height: 1, indent: 16, endIndent: 16),
                  SwitchListTile(
                    title: const Text('Confirm Before Sending Clipboard', style: TextStyle(fontWeight: FontWeight.w600)),
                    subtitle: const Text('Show preview popup before sending clipboard text or image'),
                    value: s.confirmBeforeClipboardSend,
                    onChanged: (v) {
                      s.confirmBeforeClipboardSend = v;
                      widget.store.saveSettings();
                    },
                  ),
                  const Divider(height: 1, indent: 16, endIndent: 16),
                  SwitchListTile(
                    title: const Text('Auto-Copy Received Clipboard', style: TextStyle(fontWeight: FontWeight.w600)),
                    subtitle: const Text('Copy incoming text & images directly to clipboard'),
                    value: s.autoCopyText,
                    onChanged: (v) {
                      s.autoCopyText = v;
                      widget.store.saveSettings();
                    },
                  ),
                  const Divider(height: 1, indent: 16, endIndent: 16),
                  SwitchListTile(
                    title: const Text('Background Receive & Popup Service', style: TextStyle(fontWeight: FontWeight.w600)),
                    subtitle: const Text('Keep listening for files & approval popups even when app is closed'),
                    value: s.backgroundReceiverService,
                    onChanged: (v) async {
                      s.backgroundReceiverService = v;
                      await widget.store.saveSettings();
                      if (v) {
                        await NativeBridge.startBackgroundService();
                      } else {
                        await NativeBridge.stopBackgroundService();
                      }
                    },
                  ),
                  const Divider(height: 1, indent: 16, endIndent: 16),
                  SwitchListTile(
                    title: const Text('Auto-Open Received Links', style: TextStyle(fontWeight: FontWeight.w600)),
                    subtitle: const Text('Open incoming http/https links directly in browser'),
                    value: s.autoOpenLinks,
                    onChanged: (v) {
                      s.autoOpenLinks = v;
                      widget.store.saveSettings();
                    },
                  ),
                  const Divider(height: 1, indent: 16, endIndent: 16),
                  SwitchListTile(
                    title: const Text('Save Clipboard History Vault', style: TextStyle(fontWeight: FontWeight.w600)),
                    subtitle: const Text('Keep last 30 sent & received clipboard items'),
                    value: s.saveClipboardHistory,
                    onChanged: (v) {
                      s.saveClipboardHistory = v;
                      widget.store.saveSettings();
                    },
                  ),
                  const Divider(height: 1, indent: 16, endIndent: 16),
                  SwitchListTile(
                    title: const Text('Auto-Organize Files', style: TextStyle(fontWeight: FontWeight.w600)),
                    subtitle: const Text('Sort Photos, Videos, Documents & Programs'),
                    value: s.autoOrganize,
                    onChanged: (v) {
                      s.autoOrganize = v;
                      widget.store.saveSettings();
                    },
                  ),
                  const Divider(height: 1, indent: 16, endIndent: 16),
                  SwitchListTile(
                    title: const Text('Keep Awake During Transfers', style: TextStyle(fontWeight: FontWeight.w600)),
                    subtitle: const Text('Prevent sleep during multi-hour transfers'),
                    value: s.keepAwake,
                    onChanged: (v) {
                      s.keepAwake = v;
                      widget.store.saveSettings();
                    },
                  ),
                  if (!_batteryExempt) ...[
                    const Divider(height: 1, indent: 16, endIndent: 16),
                    ListTile(
                      leading: const Icon(Icons.battery_saver_rounded),
                      title: const Text('Battery Optimization', style: TextStyle(fontWeight: FontWeight.w600)),
                      subtitle: const Text('Allow unrestricted background transfers'),
                      trailing: FilledButton.tonal(
                        onPressed: _requestBatteryExemption,
                        child: const Text('Allow'),
                      ),
                    ),
                  ],
                ],
              ),
            ),
          ],
        );
      },
    );
  }
}
