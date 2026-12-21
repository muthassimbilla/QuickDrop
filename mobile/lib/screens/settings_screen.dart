import 'package:flutter/material.dart';
import 'package:permission_handler/permission_handler.dart';
import '../services/device_store.dart';

class SettingsScreen extends StatelessWidget {
  final DeviceStore store;
  const SettingsScreen({super.key, required this.store});

  Future<void> _requestBatteryExemption(BuildContext context) async {
    final status = await Permission.ignoreBatteryOptimizations.request();
    if (!context.mounted) return;
    final msg = status.isGranted
        ? 'Battery optimization disabled — multi-hour transfers enabled!'
        : 'Open Android Settings -> Battery to allow unrestricted background usage.';
    ScaffoldMessenger.of(context).showSnackBar(SnackBar(content: Text(msg)));
  }

  Future<void> _requestAllPermissions(BuildContext context) async {
    await Permission.camera.request();
    await Permission.notification.request();
    await Permission.manageExternalStorage.request();
    if (!context.mounted) return;
    ScaffoldMessenger.of(context).showSnackBar(
      const SnackBar(content: Text('Camera, Storage & Notification permissions checked.')),
    );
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
                  const SizedBox(height: 10),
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

            Text('GENERAL', style: TextStyle(fontSize: 11.5, fontWeight: FontWeight.w700, letterSpacing: 1.1, color: cs.onSurfaceVariant)),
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
                    subtitle: const Text('Unrestricted background transfers'),
                    trailing: FilledButton.tonal(
                      onPressed: () => _requestBatteryExemption(context),
                      child: const Text('Allow'),
                    ),
                  ),
                  const Divider(height: 1, indent: 16, endIndent: 16),
                  ListTile(
                    leading: const Icon(Icons.verified_user_outlined),
                    title: const Text('App Permissions'),
                    subtitle: const Text('Camera, Storage & Notifications'),
                    trailing: FilledButton.tonal(
                      onPressed: () => _requestAllPermissions(context),
                      child: const Text('Grant'),
                    ),
                  ),
                ],
              ),
            ),
            const SizedBox(height: 20),

            Text('TRUSTED DEVICES', style: TextStyle(fontSize: 11.5, fontWeight: FontWeight.w700, letterSpacing: 1.1, color: cs.onSurfaceVariant)),
            const SizedBox(height: 8),
            if (store.devices.isEmpty)
              Container(
                padding: const EdgeInsets.all(16),
                decoration: BoxDecoration(
                  color: cs.surfaceContainerLow,
                  borderRadius: BorderRadius.circular(16),
                  border: Border.all(color: cs.outlineVariant.withValues(alpha: 0.6)),
                ),
                child: Text('No paired devices saved.', style: TextStyle(color: cs.onSurfaceVariant)),
              )
            else
              Container(
                decoration: BoxDecoration(
                  color: cs.surfaceContainerLow,
                  borderRadius: BorderRadius.circular(16),
                  border: Border.all(color: cs.outlineVariant.withValues(alpha: 0.6)),
                ),
                child: Column(
                  children: store.devices.map((d) {
                    return ListTile(
                      title: Text(d.name, style: const TextStyle(fontWeight: FontWeight.w600)),
                      subtitle: Text('${d.ip}:${d.port} • ${d.trusted ? "Auto-Accept ON" : "Ask First"}'),
                      trailing: Row(
                        mainAxisSize: MainAxisSize.min,
                        children: [
                          Switch(
                            value: d.trusted,
                            onChanged: (v) => store.setDeviceTrusted(d.id, v),
                          ),
                          IconButton(
                            icon: const Icon(Icons.delete_outline, color: Colors.redAccent),
                            onPressed: () => store.removeDevice(d.id),
                          ),
                        ],
                      ),
                    );
                  }).toList(),
                ),
              ),
          ],
        );
      },
    );
  }
}
