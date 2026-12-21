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
        ? 'Battery optimization disabled — multi-hour background transfers enabled!'
        : 'Open Android Settings -> Battery to allow unrestricted background usage.';
    ScaffoldMessenger.of(context).showSnackBar(SnackBar(content: Text(msg)));
  }

  Future<void> _requestStorageAccess(BuildContext context) async {
    await Permission.manageExternalStorage.request();
    await Permission.notification.request();
    if (!context.mounted) return;
    ScaffoldMessenger.of(context).showSnackBar(
      const SnackBar(content: Text('Storage & Notification permissions checked.')),
    );
  }

  @override
  Widget build(BuildContext context) {
    return AnimatedBuilder(
      animation: store,
      builder: (context, _) {
        final s = store.settings;
        return ListView(
          padding: const EdgeInsets.all(16),
          children: [
            const Text('GENERAL', style: TextStyle(fontSize: 12, fontWeight: FontWeight.w700, letterSpacing: 1)),
            const SizedBox(height: 8),
            Card(
              child: Column(
                children: [
                  SwitchListTile(
                    title: const Text('Global Auto-Accept (Trusted Devices)'),
                    subtitle: const Text('Receive files automatically without confirmation'),
                    value: s.globalAutoAccept,
                    onChanged: (v) {
                      s.globalAutoAccept = v;
                      store.saveSettings();
                    },
                  ),
                  SwitchListTile(
                    title: const Text('Auto-Copy Received Text'),
                    subtitle: const Text('Automatically copy incoming text to clipboard'),
                    value: s.autoCopyText,
                    onChanged: (v) {
                      s.autoCopyText = v;
                      store.saveSettings();
                    },
                  ),
                  SwitchListTile(
                    title: const Text('Auto-Organize Files by Type'),
                    subtitle: const Text('Sort Photos, Videos, Documents/PDF, etc. (Folders stay intact)'),
                    value: s.autoOrganize,
                    onChanged: (v) {
                      s.autoOrganize = v;
                      store.saveSettings();
                    },
                  ),
                  SwitchListTile(
                    title: const Text('Keep Awake During Transfers'),
                    subtitle: const Text('Prevent sleep during multi-hour transfers'),
                    value: s.keepAwake,
                    onChanged: (v) {
                      s.keepAwake = v;
                      store.saveSettings();
                    },
                  ),
                  ListTile(
                    leading: const Icon(Icons.battery_saver),
                    title: const Text('Disable Battery Optimization'),
                    subtitle: const Text('Recommended for uninterrupted long transfers'),
                    trailing: FilledButton.tonal(
                      onPressed: () => _requestBatteryExemption(context),
                      child: const Text('Allow'),
                    ),
                  ),
                  ListTile(
                    leading: const Icon(Icons.folder_open),
                    title: const Text('Storage & Notification Permissions'),
                    subtitle: const Text('Required for /Internal Storage/QuickDrop/'),
                    trailing: FilledButton.tonal(
                      onPressed: () => _requestStorageAccess(context),
                      child: const Text('Grant'),
                    ),
                  ),
                ],
              ),
            ),
            const SizedBox(height: 20),
            const Text('TRUSTED DEVICES', style: TextStyle(fontSize: 12, fontWeight: FontWeight.w700, letterSpacing: 1)),
            const SizedBox(height: 8),
            if (store.devices.isEmpty)
              const Card(
                child: Padding(
                  padding: EdgeInsets.all(16),
                  child: Text('No paired devices saved.'),
                ),
              )
            else
              Card(
                child: Column(
                  children: store.devices.map((d) {
                    return ListTile(
                      title: Text(d.name),
                      subtitle: Text('${d.ip}:${d.port} • ${d.trusted ? "Trusted (Auto-Accept ON)" : "Confirmation Required"}'),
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
