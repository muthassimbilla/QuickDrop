import 'dart:async';
import 'dart:io';
import 'package:file_picker/file_picker.dart';
import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import '../models/models.dart';
import '../services/device_store.dart';
import '../services/transfer_service.dart';
import 'qr_scan_screen.dart';

class HomeScreen extends StatefulWidget {
  final DeviceStore store;
  final TransferService transferService;
  final VoidCallback onOpenTransfers;

  const HomeScreen({
    super.key,
    required this.store,
    required this.transferService,
    required this.onOpenTransfers,
  });

  @override
  State<HomeScreen> createState() => _HomeScreenState();
}

class _HomeScreenState extends State<HomeScreen> {
  SavedDevice? _selected;
  Timer? _statusTimer;

  @override
  void initState() {
    super.initState();
    widget.transferService.refreshOnlineStatuses();
    _statusTimer = Timer.periodic(
      const Duration(seconds: 5),
      (_) => widget.transferService.refreshOnlineStatuses(),
    );
  }

  @override
  void dispose() {
    _statusTimer?.cancel();
    super.dispose();
  }

  SavedDevice? get _activeDevice {
    if (widget.store.devices.isEmpty) return null;
    if (_selected != null && widget.store.devices.any((d) => d.id == _selected!.id)) {
      return widget.store.devices.firstWhere((d) => d.id == _selected!.id);
    }
    return widget.store.devices.first;
  }

  Future<void> _scanQr() async {
    final result = await Navigator.of(context).push<SavedDevice>(
      MaterialPageRoute(builder: (_) => QrScanScreen(transferService: widget.transferService)),
    );
    if (result != null && mounted) {
      setState(() => _selected = result);
    }
  }

  Future<void> _sendFiles({FileType type = FileType.any}) async {
    final dev = _activeDevice;
    if (dev == null) {
      _toast('Pair a PC first by scanning its QR code.');
      return;
    }
    final res = await FilePicker.platform.pickFiles(allowMultiple: true, type: type);
    if (res == null || res.files.isEmpty) return;

    final files = res.paths.whereType<String>().map((p) => File(p)).toList();
    await widget.transferService.enqueueFiles(dev, files);
    widget.onOpenTransfers();
  }

  Future<void> _sendFolder() async {
    final dev = _activeDevice;
    if (dev == null) {
      _toast('Pair a PC first by scanning its QR code.');
      return;
    }
    final dirPath = await FilePicker.platform.getDirectoryPath();
    if (dirPath == null) return;

    final dir = Directory(dirPath);
    final files = dir.listSync(recursive: true).whereType<File>().toList();
    if (files.isEmpty) {
      _toast('Selected folder is empty.');
      return;
    }
    await widget.transferService.enqueueFiles(dev, files, rootFolderPath: dirPath);
    widget.onOpenTransfers();
  }

  Future<void> _sendClipboard() async {
    final dev = _activeDevice;
    if (dev == null) {
      _toast('Pair a PC first by scanning its QR code.');
      return;
    }
    final clip = await Clipboard.getData(Clipboard.kTextPlain);
    final text = clip?.text?.trim() ?? '';
    if (text.isEmpty) {
      _toast('Your clipboard is empty.');
      return;
    }
    try {
      final copied = await widget.transferService.sendText(dev, text);
      _toast(copied ? 'Sent & auto-copied to ${dev.name} clipboard!' : 'Text sent to ${dev.name}.');
    } catch (e) {
      _toast(e.toString().replaceFirst('Exception: ', ''));
    }
  }

  Future<void> _sendCustomText() async {
    final dev = _activeDevice;
    if (dev == null) {
      _toast('Pair a PC first by scanning its QR code.');
      return;
    }
    final ctrl = TextEditingController();
    final sentText = await showDialog<String>(
      context: context,
      builder: (ctx) => AlertDialog(
        title: Text('Send Text to ${dev.name}'),
        content: TextField(
          controller: ctrl,
          maxLines: 4,
          autofocus: true,
          decoration: const InputDecoration(
            hintText: 'Type or paste text to auto-copy on PC...',
            border: OutlineInputBorder(),
          ),
        ),
        actions: [
          TextButton(onPressed: () => Navigator.pop(ctx), child: const Text('Cancel')),
          FilledButton(onPressed: () => Navigator.pop(ctx, ctrl.text.trim()), child: const Text('Send')),
        ],
      ),
    );
    if (sentText == null || sentText.isEmpty) return;
    try {
      final copied = await widget.transferService.sendText(dev, sentText);
      _toast(copied ? 'Sent & auto-copied to ${dev.name}!' : 'Text sent.');
    } catch (e) {
      _toast(e.toString().replaceFirst('Exception: ', ''));
    }
  }

  void _toast(String msg) {
    if (!mounted) return;
    ScaffoldMessenger.of(context).showSnackBar(SnackBar(content: Text(msg)));
  }

  @override
  Widget build(BuildContext context) {
    return AnimatedBuilder(
      animation: widget.store,
      builder: (context, _) {
        final active = _activeDevice;
        return RefreshIndicator(
          onRefresh: widget.transferService.refreshOnlineStatuses,
          child: ListView(
            padding: const EdgeInsets.all(16),
            children: [
              // Pending Manual Transfer Approvals (when Auto-Accept is OFF)
              if (widget.store.pendingApprovals.isNotEmpty) ...[
                ...widget.store.pendingApprovals.map((a) => Card(
                      color: Theme.of(context).colorScheme.tertiaryContainer,
                      child: Padding(
                        padding: const EdgeInsets.all(14),
                        child: Column(
                          crossAxisAlignment: CrossAxisAlignment.start,
                          children: [
                            Text('Incoming Transfer from ${a.deviceName}', style: const TextStyle(fontWeight: FontWeight.bold)),
                            const SizedBox(height: 4),
                            Text(a.fileName),
                            const SizedBox(height: 10),
                            Row(
                              mainAxisAlignment: MainAxisAlignment.end,
                              children: [
                                OutlinedButton(onPressed: () => a.decide(false), child: const Text('Decline')),
                                const SizedBox(width: 10),
                                FilledButton(onPressed: () => a.decide(true), child: const Text('Accept')),
                              ],
                            ),
                          ],
                        ),
                      ),
                    )),
                const SizedBox(height: 12),
              ],

              // Scan QR Banner
              Card(
                elevation: 0,
                color: Theme.of(context).colorScheme.primaryContainer,
                child: ListTile(
                  contentPadding: const EdgeInsets.symmetric(horizontal: 18, vertical: 10),
                  leading: const Icon(Icons.qr_code_scanner, size: 32),
                  title: const Text('Pair New PC via QR Code', style: TextStyle(fontWeight: FontWeight.w600)),
                  subtitle: const Text('Works over Wi-Fi, Mobile Hotspot, or USB'),
                  trailing: FilledButton(onPressed: _scanQr, child: const Text('Scan')),
                ),
              ),
              const SizedBox(height: 20),

              const Text('SAVED DEVICES', style: TextStyle(fontSize: 12, fontWeight: FontWeight.w700, letterSpacing: 1)),
              const SizedBox(height: 8),
              if (widget.store.devices.isEmpty)
                const Card(
                  child: Padding(
                    padding: EdgeInsets.all(20),
                    child: Text('No paired devices yet. Tap "Scan" above to connect to your PC.'),
                  ),
                )
              else
                ...widget.store.devices.map((d) {
                  final selected = active?.id == d.id;
                  return Card(
                    shape: RoundedRectangleBorder(
                      borderRadius: BorderRadius.circular(14),
                      side: BorderSide(
                        color: selected ? Theme.of(context).colorScheme.primary : Colors.transparent,
                        width: 2,
                      ),
                    ),
                    child: ListTile(
                      onTap: () => setState(() => _selected = d),
                      leading: CircleAvatar(
                        child: Icon(d.deviceType == 'pc' ? Icons.computer : Icons.smartphone),
                      ),
                      title: Text(d.name, style: const TextStyle(fontWeight: FontWeight.w600)),
                      subtitle: Text('${d.ip}:${d.port}'),
                      trailing: Row(
                        mainAxisSize: MainAxisSize.min,
                        children: [
                          Container(
                            width: 10,
                            height: 10,
                            decoration: BoxDecoration(
                              shape: BoxShape.circle,
                              color: d.isOnline ? Colors.green : Colors.grey,
                            ),
                          ),
                          const SizedBox(width: 6),
                          Text(d.isOnline ? 'Online' : 'Offline', style: const TextStyle(fontSize: 12)),
                        ],
                      ),
                    ),
                  );
                }),

              const SizedBox(height: 24),
              Text(
                active != null ? 'QUICK SEND TO ${active.name.toUpperCase()}' : 'QUICK SEND',
                style: const TextStyle(fontSize: 12, fontWeight: FontWeight.w700, letterSpacing: 1),
              ),
              const SizedBox(height: 10),

              GridView.count(
                crossAxisCount: 2,
                shrinkWrap: true,
                physics: const NeverScrollableScrollPhysics(),
                crossAxisSpacing: 12,
                mainAxisSpacing: 12,
                childAspectRatio: 1.65,
                children: [
                  _ActionTile(icon: Icons.photo_library, label: 'Photos & Videos', onTap: () => _sendFiles(type: FileType.media)),
                  _ActionTile(icon: Icons.insert_drive_file, label: 'Any Files', onTap: () => _sendFiles(type: FileType.any)),
                  _ActionTile(icon: Icons.folder, label: 'Whole Folder', onTap: _sendFolder),
                  _ActionTile(icon: Icons.paste, label: 'Send Clipboard', onTap: _sendClipboard),
                ],
              ),
              const SizedBox(height: 12),
              OutlinedButton.icon(
                onPressed: _sendCustomText,
                icon: const Icon(Icons.text_fields),
                label: const Text('Type & Send Text (Auto-Copy on PC)'),
                style: OutlinedButton.styleFrom(padding: const EdgeInsets.symmetric(vertical: 14)),
              ),
            ],
          ),
        );
      },
    );
  }
}

class _ActionTile extends StatelessWidget {
  final IconData icon;
  final String label;
  final VoidCallback onTap;

  const _ActionTile({required this.icon, required this.label, required this.onTap});

  @override
  Widget build(BuildContext context) {
    return InkWell(
      borderRadius: BorderRadius.circular(14),
      onTap: onTap,
      child: Ink(
        decoration: BoxDecoration(
          borderRadius: BorderRadius.circular(14),
          color: Theme.of(context).colorScheme.surfaceContainerHighest,
        ),
        child: Column(
          mainAxisAlignment: MainAxisAlignment.center,
          children: [
            Icon(icon, size: 28, color: Theme.of(context).colorScheme.primary),
            const SizedBox(height: 8),
            Text(label, style: const TextStyle(fontWeight: FontWeight.w600, fontSize: 13)),
          ],
        ),
      ),
    );
  }
}
