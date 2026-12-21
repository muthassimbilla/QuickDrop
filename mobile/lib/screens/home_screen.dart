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
      _toast('Pair a PC first by tapping "Scan QR".');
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
      _toast('Pair a PC first by tapping "Scan QR".');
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
      _toast('Pair a PC first by tapping "Scan QR".');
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
      _toast('Pair a PC first by tapping "Scan QR".');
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
    final cs = Theme.of(context).colorScheme;
    final isDark = Theme.of(context).brightness == Brightness.dark;

    return AnimatedBuilder(
      animation: widget.store,
      builder: (context, _) {
        final active = _activeDevice;
        return RefreshIndicator(
          onRefresh: widget.transferService.refreshOnlineStatuses,
          child: ListView(
            padding: const EdgeInsets.fromLTRB(16, 12, 16, 24),
            children: [
              // Pending Manual Transfer Approvals
              if (widget.store.pendingApprovals.isNotEmpty) ...[
                ...widget.store.pendingApprovals.map((a) => Card(
                      color: cs.tertiaryContainer,
                      margin: const EdgeInsets.only(bottom: 12),
                      child: Padding(
                        padding: const EdgeInsets.all(16),
                        child: Column(
                          crossAxisAlignment: CrossAxisAlignment.start,
                          children: [
                            Text(
                              'Incoming Transfer from ${a.deviceName}',
                              style: TextStyle(fontWeight: FontWeight.w700, color: cs.onTertiaryContainer),
                            ),
                            const SizedBox(height: 4),
                            Text(a.fileName, style: TextStyle(color: cs.onTertiaryContainer)),
                            const SizedBox(height: 12),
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
              ],

              // Hero QR Pairing Card
              Container(
                padding: const EdgeInsets.all(18),
                decoration: BoxDecoration(
                  borderRadius: BorderRadius.circular(20),
                  gradient: LinearGradient(
                    colors: isDark
                        ? [const Color(0xFF0369A1), const Color(0xFF0C4A6E)]
                        : [const Color(0xFF0284C7), const Color(0xFF0369A1)],
                    begin: Alignment.topLeft,
                    end: Alignment.bottomRight,
                  ),
                ),
                child: Row(
                  children: [
                    Container(
                      padding: const EdgeInsets.all(12),
                      decoration: BoxDecoration(
                        color: Colors.white.withValues(alpha: 0.16),
                        borderRadius: BorderRadius.circular(14),
                      ),
                      child: const Icon(Icons.qr_code_scanner, color: Colors.white, size: 28),
                    ),
                    const SizedBox(width: 14),
                    const Expanded(
                      child: Column(
                        crossAxisAlignment: CrossAxisAlignment.start,
                        children: [
                          Text(
                            'Pair New PC',
                            style: TextStyle(color: Colors.white, fontSize: 16, fontWeight: FontWeight.w700),
                          ),
                          SizedBox(height: 3),
                          Text(
                            'Wi-Fi, Mobile Hotspot, or USB',
                            style: TextStyle(color: Colors.white70, fontSize: 12.5),
                          ),
                        ],
                      ),
                    ),
                    const SizedBox(width: 10),
                    FilledButton(
                      onPressed: _scanQr,
                      style: FilledButton.styleFrom(
                        backgroundColor: Colors.white,
                        foregroundColor: const Color(0xFF0369A1),
                        padding: const EdgeInsets.symmetric(horizontal: 16, vertical: 10),
                      ),
                      child: const Text('Scan QR', style: TextStyle(fontWeight: FontWeight.w700)),
                    ),
                  ],
                ),
              ),
              const SizedBox(height: 22),

              // Saved Devices Section
              Text(
                'SAVED DEVICES',
                style: TextStyle(
                  fontSize: 11.5,
                  fontWeight: FontWeight.w700,
                  letterSpacing: 1.1,
                  color: cs.onSurfaceVariant,
                ),
              ),
              const SizedBox(height: 10),
              if (widget.store.devices.isEmpty)
                Container(
                  padding: const EdgeInsets.all(18),
                  decoration: BoxDecoration(
                    color: cs.surfaceContainerLow,
                    borderRadius: BorderRadius.circular(16),
                    border: Border.all(color: cs.outlineVariant.withValues(alpha: 0.6)),
                  ),
                  child: Row(
                    children: [
                      Icon(Icons.devices_other, color: cs.onSurfaceVariant, size: 26),
                      const SizedBox(width: 14),
                      Expanded(
                        child: Text(
                          'No paired devices yet. Tap "Scan QR" above to pair your PC.',
                          style: TextStyle(color: cs.onSurfaceVariant, fontSize: 13.5),
                        ),
                      ),
                    ],
                  ),
                )
              else
                ...widget.store.devices.map((d) {
                  final selected = active?.id == d.id;
                  return Container(
                    margin: const EdgeInsets.only(bottom: 10),
                    decoration: BoxDecoration(
                      color: cs.surfaceContainerLow,
                      borderRadius: BorderRadius.circular(16),
                      border: Border.all(
                        color: selected ? cs.primary : cs.outlineVariant.withValues(alpha: 0.6),
                        width: selected ? 1.8 : 1,
                      ),
                    ),
                    child: ListTile(
                      onTap: () => setState(() => _selected = d),
                      contentPadding: const EdgeInsets.symmetric(horizontal: 14, vertical: 4),
                      leading: CircleAvatar(
                        backgroundColor: cs.primaryContainer,
                        foregroundColor: cs.onPrimaryContainer,
                        child: Icon(d.deviceType == 'pc' ? Icons.computer : Icons.smartphone),
                      ),
                      title: Text(d.name, style: const TextStyle(fontWeight: FontWeight.w600)),
                      subtitle: Text('${d.ip}:${d.port}', style: const TextStyle(fontSize: 12.5)),
                      trailing: Container(
                        padding: const EdgeInsets.symmetric(horizontal: 10, vertical: 5),
                        decoration: BoxDecoration(
                          color: (d.isOnline ? Colors.green : Colors.grey).withValues(alpha: 0.14),
                          borderRadius: BorderRadius.circular(20),
                        ),
                        child: Row(
                          mainAxisSize: MainAxisSize.min,
                          children: [
                            Container(
                              width: 8,
                              height: 8,
                              decoration: BoxDecoration(
                                shape: BoxShape.circle,
                                color: d.isOnline ? Colors.green : Colors.grey,
                              ),
                            ),
                            const SizedBox(width: 6),
                            Text(
                              d.isOnline ? 'Online' : 'Offline',
                              style: TextStyle(
                                fontSize: 12,
                                fontWeight: FontWeight.w600,
                                color: d.isOnline ? Colors.green : cs.onSurfaceVariant,
                              ),
                            ),
                          ],
                        ),
                      ),
                    ),
                  );
                }),

              const SizedBox(height: 22),
              Text(
                active != null ? 'QUICK SEND TO ${active.name.toUpperCase()}' : 'QUICK SEND',
                style: TextStyle(
                  fontSize: 11.5,
                  fontWeight: FontWeight.w700,
                  letterSpacing: 1.1,
                  color: cs.onSurfaceVariant,
                ),
              ),
              const SizedBox(height: 10),

              GridView.count(
                crossAxisCount: 2,
                shrinkWrap: true,
                physics: const NeverScrollableScrollPhysics(),
                crossAxisSpacing: 12,
                mainAxisSpacing: 12,
                childAspectRatio: 1.5,
                children: [
                  _ActionTile(
                    icon: Icons.photo_library_rounded,
                    label: 'Photos & Videos',
                    tint: Colors.blue,
                    onTap: () => _sendFiles(type: FileType.media),
                  ),
                  _ActionTile(
                    icon: Icons.insert_drive_file_rounded,
                    label: 'Any Files',
                    tint: Colors.teal,
                    onTap: () => _sendFiles(type: FileType.any),
                  ),
                  _ActionTile(
                    icon: Icons.folder_rounded,
                    label: 'Whole Folder',
                    tint: Colors.amber,
                    onTap: _sendFolder,
                  ),
                  _ActionTile(
                    icon: Icons.content_paste_go_rounded,
                    label: 'Send Clipboard',
                    tint: Colors.purple,
                    onTap: _sendClipboard,
                  ),
                ],
              ),
              const SizedBox(height: 14),
              SizedBox(
                width: double.infinity,
                child: FilledButton.tonalIcon(
                  onPressed: _sendCustomText,
                  icon: const Icon(Icons.text_fields_rounded),
                  label: const Text('Type & Send Text (Auto-Copy on PC)'),
                  style: FilledButton.styleFrom(
                    padding: const EdgeInsets.symmetric(vertical: 15),
                    shape: RoundedRectangleBorder(borderRadius: BorderRadius.circular(14)),
                  ),
                ),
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
  final Color tint;
  final VoidCallback onTap;

  const _ActionTile({
    required this.icon,
    required this.label,
    required this.tint,
    required this.onTap,
  });

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    return Material(
      color: cs.surfaceContainerLow,
      borderRadius: BorderRadius.circular(16),
      child: InkWell(
        borderRadius: BorderRadius.circular(16),
        onTap: onTap,
        child: Container(
          decoration: BoxDecoration(
            borderRadius: BorderRadius.circular(16),
            border: Border.all(color: cs.outlineVariant.withValues(alpha: 0.6)),
          ),
          padding: const EdgeInsets.all(14),
          child: Column(
            mainAxisAlignment: MainAxisAlignment.center,
            children: [
              Container(
                padding: const EdgeInsets.all(10),
                decoration: BoxDecoration(
                  color: tint.withValues(alpha: 0.14),
                  shape: BoxShape.circle,
                ),
                child: Icon(icon, size: 24, color: tint),
              ),
              const SizedBox(height: 10),
              Text(
                label,
                style: const TextStyle(fontWeight: FontWeight.w600, fontSize: 13),
                maxLines: 1,
                overflow: TextOverflow.ellipsis,
              ),
            ],
          ),
        ),
      ),
    );
  }
}
