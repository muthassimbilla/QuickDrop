import 'dart:io';
import 'package:flutter/material.dart';
import 'package:permission_handler/permission_handler.dart';
import '../services/device_store.dart';
import '../widgets/app_dialog.dart';

class SettingsScreen extends StatefulWidget {
  final DeviceStore store;
  const SettingsScreen({super.key, required this.store});

  @override
  State<SettingsScreen> createState() => _SettingsScreenState();
}

class _SettingsScreenState extends State<SettingsScreen> with WidgetsBindingObserver {
  bool _batteryExempt = true;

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
    if (mounted) {
      setState(() => _batteryExempt = granted);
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
            Text('APPEARANCE', style: TextStyle(fontSize: 11.5, fontWeight: FontWeight.w800, letterSpacing: 1.1, color: cs.onSurfaceVariant)),
            const SizedBox(height: 8),
            Container(
              decoration: BoxDecoration(
                color: cs.surfaceContainerLow,
                borderRadius: BorderRadius.circular(22),
                border: Border.all(color: cs.outlineVariant.withValues(alpha: 0.55)),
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
                border: Border.all(color: cs.outlineVariant.withValues(alpha: 0.55)),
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
                    title: const Text('Auto-Organize Files', style: TextStyle(fontWeight: FontWeight.w600)),
                    subtitle: const Text('Sort Photos, Videos, PDFs (Folders stay intact)'),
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
