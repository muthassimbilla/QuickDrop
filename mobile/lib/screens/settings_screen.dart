import 'package:flutter/material.dart';
import 'package:permission_handler/permission_handler.dart';
import '../services/device_store.dart';
import '../widgets/app_dialog.dart';

class SettingsScreen extends StatelessWidget {
  final DeviceStore store;
  const SettingsScreen({super.key, required this.store});

  Future<void> _requestBatteryExemption(BuildContext context) async {
    final status = await Permission.ignoreBatteryOptimizations.request();
    if (!context.mounted) return;
    if (status.isGranted) {
      await AppDialog.success(
        context,
        title: 'Battery Optimization Disabled',
        message: 'Unrestricted background mode is enabled for uninterrupted multi-hour transfers.',
      );
    } else {
      await AppDialog.warning(
        context,
        title: 'Battery Exemption Needed',
        message: 'Open Android Settings -> Battery to allow unrestricted background usage for long transfers.',
      );
    }
  }

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    return AnimatedBuilder(
      animation: store,
      builder: (context, _) {
        final s = store.settings;
        return ListView(
          padding: const EdgeInsets.fromLTRB(16, 12, 16, 24),
          children: [
            Text('APPEARANCE', style: TextStyle(fontSize: 11.5, fontWeight: FontWeight.w700, letterSpacing: 1.1, color: cs.onSurfaceVariant)),
            const SizedBox(height: 8),
            Container(
              decoration: BoxDecoration(
                color: cs.surfaceContainerLow,
                borderRadius: BorderRadius.circular(16),
                border: Border.all(color: cs.outlineVariant.withValues(alpha: 0.6)),
              ),
              padding: const EdgeInsets.all(14),
              child: Column(
                crossAxisAlignment: CrossAxisAlignment.start,
                children: [
                  const Text('App Theme', style: TextStyle(fontWeight: FontWeight.w600, fontSize: 14)),
                  const SizedBox(height: 4),
                  Text(
                    'Follows your phone Light/Dark mode automatically when set to System.',
                    style: TextStyle(fontSize: 12, color: cs.onSurfaceVariant),
                  ),
                  const SizedBox(height: 12),
                  SizedBox(
                    width: double.infinity,
                    child: SegmentedButton<String>(
                      segments: const [
                        ButtonSegment(value: 'system', label: Text('System'), icon: Icon(Icons.brightness_auto, size: 16)),
                        ButtonSegment(value: 'light', label: Text('Light'), icon: Icon(Icons.light_mode, size: 16)),
                        ButtonSegment(value: 'dark', label: Text('Dark'), icon: Icon(Icons.dark_mode, size: 16)),
                      ],
                      selected: {s.themeMode},
                      onSelectionChanged: (val) {
                        s.themeMode = val.first;
                        store.saveSettings();
                      },
                    ),
                  ),
                ],
              ),
            ),
            const SizedBox(height: 20),

            Text('TRANSFER PREFERENCES', style: TextStyle(fontSize: 11.5, fontWeight: FontWeight.w700, letterSpacing: 1.1, color: cs.onSurfaceVariant)),
            const SizedBox(height: 8),
            Container(
              decoration: BoxDecoration(
                color: cs.surfaceContainerLow,
                borderRadius: BorderRadius.circular(16),
                border: Border.all(color: cs.outlineVariant.withValues(alpha: 0.6)),
              ),
              child: Column(
                children: [
                  SwitchListTile(
                    title: const Text('Global Auto-Accept', style: TextStyle(fontWeight: FontWeight.w500)),
                    subtitle: const Text('Accept files from trusted devices automatically'),
                    value: s.globalAutoAccept,
                    onChanged: (v) {
                      s.globalAutoAccept = v;
                      store.saveSettings();
                    },
                  ),
                  const Divider(height: 1, indent: 16, endIndent: 16),
                  SwitchListTile(
                    title: const Text('Auto-Copy Received Text', style: TextStyle(fontWeight: FontWeight.w500)),
                    subtitle: const Text('Copy incoming text directly to clipboard'),
                    value: s.autoCopyText,
                    onChanged: (v) {
                      s.autoCopyText = v;
                      store.saveSettings();
                    },
                  ),
                  const Divider(height: 1, indent: 16, endIndent: 16),
                  SwitchListTile(
                    title: const Text('Auto-Organize Files', style: TextStyle(fontWeight: FontWeight.w500)),
                    subtitle: const Text('Sort Photos, Videos, PDFs (Folders stay intact)'),
                    value: s.autoOrganize,
                    onChanged: (v) {
                      s.autoOrganize = v;
                      store.saveSettings();
                    },
                  ),
                  const Divider(height: 1, indent: 16, endIndent: 16),
                  SwitchListTile(
                    title: const Text('Keep Awake During Transfers', style: TextStyle(fontWeight: FontWeight.w500)),
                    subtitle: const Text('Prevent sleep during multi-hour transfers'),
                    value: s.keepAwake,
                    onChanged: (v) {
                      s.keepAwake = v;
                      store.saveSettings();
                    },
                  ),
                  const Divider(height: 1, indent: 16, endIndent: 16),
                  ListTile(
                    leading: const Icon(Icons.battery_saver_rounded),
                    title: const Text('Battery Optimization'),
                    subtitle: const Text('Allow unrestricted background transfers'),
                    trailing: FilledButton.tonal(
                      onPressed: () => _requestBatteryExemption(context),
                      child: const Text('Allow'),
                    ),
                  ),
                ],
              ),
            ),
          ],
        );
      },
    );
  }
}
