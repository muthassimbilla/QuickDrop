import 'dart:async';
import 'dart:io';
import 'dart:typed_data';
import 'package:file_picker/file_picker.dart';
import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import '../models/models.dart';
import '../services/device_store.dart';
import '../services/native_bridge.dart';
import '../services/transfer_service.dart';
import '../widgets/app_dialog.dart';
import 'qr_scan_screen.dart';

class DevicesScreen extends StatefulWidget {
  final DeviceStore store;
  final TransferService transferService;
  final VoidCallback onOpenTransfers;

  const DevicesScreen({
    super.key,
    required this.store,
    required this.transferService,
    required this.onOpenTransfers,
  });

  @override
  State<DevicesScreen> createState() => _DevicesScreenState();
}

class _DevicesScreenState extends State<DevicesScreen> {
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

  Future<bool> _ensureDeviceReady() async {
    final dev = _activeDevice;
    if (dev == null) {
      await AppDialog.warning(
        context,
        title: 'No Device Selected',
        message: 'Pair and select a PC from the Devices list first by tapping "Scan QR".',
      );
      return false;
    }
    if (dev.needsRepair) {
      final rescan = await AppDialog.confirm(
        context,
        title: 'Re-Pair Required',
        message: '${dev.name} is reachable, but its pairing session expired. Scan the PC QR code again to reconnect.',
        confirmLabel: 'Scan QR',
      );
      if (rescan) await _scanQr();
      return false;
    }
    return true;
  }

  Future<void> _sendFiles({FileType type = FileType.any}) async {
    if (!await _ensureDeviceReady()) return;
    final dev = _activeDevice!;
    final res = await FilePicker.platform.pickFiles(allowMultiple: true, type: type);
    if (res == null || res.files.isEmpty) return;

    final files = res.paths.whereType<String>().map((p) => File(p)).toList();
    if (files.isEmpty) return;
    await widget.transferService.enqueueFiles(dev, files);
    if (!mounted) return;
    await AppDialog.success(
      context,
      title: 'Transfer Started',
      message: '${files.length} file(s) queued to send to ${dev.name}.',
    );
    widget.onOpenTransfers();
  }

  Future<void> _sendFolder() async {
    if (!await _ensureDeviceReady()) return;
    final dev = _activeDevice!;
    final dirPath = await FilePicker.platform.getDirectoryPath();
    if (dirPath == null) return;

    final dir = Directory(dirPath);
    final files = dir.listSync(recursive: true).whereType<File>().toList();
    if (files.isEmpty) {
      if (!mounted) return;
      await AppDialog.warning(
        context,
        title: 'Empty Folder',
        message: 'The selected folder contains no files to send.',
      );
      return;
    }
    await widget.transferService.enqueueFiles(dev, files, rootFolderPath: dirPath);
    if (!mounted) return;
    await AppDialog.success(
      context,
      title: 'Folder Transfer Started',
      message: 'Sending folder (${files.length} files intact) to ${dev.name}.',
    );
    widget.onOpenTransfers();
  }

  Future<bool> _confirmClipboardDialog({
    required SavedDevice dev,
    Uint8List? imageBytes,
    String? text,
  }) async {
    final res = await showDialog<bool>(
      context: context,
      barrierDismissible: false,
      builder: (ctx) => AlertDialog(
        shape: RoundedRectangleBorder(borderRadius: BorderRadius.circular(24)),
        icon: Icon(
          imageBytes != null ? Icons.image_rounded : Icons.content_paste_go_rounded,
          size: 34,
          color: Theme.of(ctx).colorScheme.primary,
        ),
        title: Text(
          imageBytes != null ? 'Send Clipboard Image?' : 'Send Clipboard Text?',
          textAlign: TextAlign.center,
          style: const TextStyle(fontWeight: FontWeight.w700),
        ),
        content: SingleChildScrollView(
          child: Column(
            mainAxisSize: MainAxisSize.min,
            children: [
              Text('Target: ${dev.name}', style: TextStyle(fontSize: 12.5, color: Theme.of(ctx).colorScheme.onSurfaceVariant)),
              const SizedBox(height: 12),
              if (imageBytes != null)
                ClipRRect(
                  borderRadius: BorderRadius.circular(14),
                  child: Image.memory(imageBytes, height: 160, fit: BoxFit.contain),
                )
              else
                Container(
                  width: double.infinity,
                  padding: const EdgeInsets.all(12),
                  decoration: BoxDecoration(
                    color: Theme.of(ctx).colorScheme.surfaceContainerHighest,
                    borderRadius: BorderRadius.circular(12),
                  ),
                  child: Text(
                    (text ?? '').length > 220 ? '${text!.substring(0, 220)}...' : (text ?? ''),
                    style: const TextStyle(fontSize: 13),
                  ),
                ),
            ],
          ),
        ),
        actionsAlignment: MainAxisAlignment.center,
        actions: [
          OutlinedButton(onPressed: () => Navigator.pop(ctx, false), child: const Text('Cancel')),
          const SizedBox(width: 8),
          FilledButton(onPressed: () => Navigator.pop(ctx, true), child: const Text('Send Now')),
        ],
      ),
    );
    return res == true;
  }

  Future<void> _sendClipboard() async {
    if (!await _ensureDeviceReady()) return;
    final dev = _activeDevice!;

    // 1. Check Clipboard Image first
    final imgBytes = await NativeBridge.getClipboardImage();
    if (imgBytes != null && imgBytes.isNotEmpty) {
      if (widget.store.settings.confirmBeforeClipboardSend) {
        if (!mounted) return;
        final ok = await _confirmClipboardDialog(dev: dev, imageBytes: imgBytes);
        if (!ok) return;
      }
      try {
        final copied = await widget.transferService.sendClipboardImage(dev, imgBytes);
        if (!mounted) return;
        await AppDialog.success(
          context,
          title: 'Clipboard Image Sent',
          message: copied
              ? 'Image sent & auto-copied to ${dev.name} clipboard!'
              : 'Image delivered to ${dev.name}.',
        );
      } catch (e) {
        if (!mounted) return;
        await AppDialog.error(context, title: 'Send Failed', message: e.toString().replaceFirst('Exception: ', ''));
      }
      return;
    }

    // 2. Fallback to Clipboard Text
    final clip = await Clipboard.getData(Clipboard.kTextPlain);
    final text = clip?.text?.trim() ?? '';
    if (text.isEmpty) {
      if (!mounted) return;
      await AppDialog.warning(
        context,
        title: 'Clipboard Empty',
        message: 'Copy text or an image on your phone first before sending your clipboard.',
      );
      return;
    }

    if (widget.store.settings.confirmBeforeClipboardSend) {
      if (!mounted) return;
      final ok = await _confirmClipboardDialog(dev: dev, text: text);
      if (!ok) return;
    }

    try {
      final copied = await widget.transferService.sendText(dev, text);
      if (!mounted) return;
      await AppDialog.success(
        context,
        title: 'Clipboard Sent',
        message: copied
            ? 'Text sent & auto-copied to ${dev.name} clipboard!'
            : 'Text delivered to ${dev.name}.',
      );
    } catch (e) {
      if (!mounted) return;
      await AppDialog.error(context, title: 'Send Failed', message: e.toString().replaceFirst('Exception: ', ''));
    }
  }

  Future<void> _sendCustomText() async {
    if (!await _ensureDeviceReady()) return;
    final dev = _activeDevice!;
    final ctrl = TextEditingController();
    final sentText = await showDialog<String>(
      context: context,
      barrierDismissible: false,
      builder: (ctx) => AlertDialog(
        shape: RoundedRectangleBorder(borderRadius: BorderRadius.circular(24)),
        title: Text('Send Text to ${dev.name}', style: const TextStyle(fontWeight: FontWeight.w700)),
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
          OutlinedButton(onPressed: () => Navigator.pop(ctx), child: const Text('Cancel')),
          FilledButton(onPressed: () => Navigator.pop(ctx, ctrl.text.trim()), child: const Text('Send')),
        ],
      ),
    );
    if (sentText == null || sentText.isEmpty) return;
    try {
      final copied = await widget.transferService.sendText(dev, sentText);
      if (!mounted) return;
      await AppDialog.success(
        context,
        title: 'Text Sent',
        message: copied
            ? 'Sent & auto-copied to ${dev.name} clipboard!'
            : 'Text delivered to ${dev.name}.',
      );
    } catch (e) {
      if (!mounted) return;
      await AppDialog.error(context, title: 'Send Failed', message: e.toString().replaceFirst('Exception: ', ''));
    }
  }

  Future<void> _removeDevice(SavedDevice d) async {
    final ok = await AppDialog.confirm(
      context,
      title: 'Remove Device?',
      message: 'Remove ${d.name} (${d.ip}) from saved devices?',
      confirmLabel: 'Remove',
      destructive: true,
    );
    if (!ok) return;
    await widget.store.removeDevice(d.id);
    if (mounted) {
      if (_selected?.id == d.id) setState(() => _selected = null);
      await AppDialog.success(context, title: 'Device Removed', message: '${d.name} has been removed.');
    }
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
            padding: const EdgeInsets.fromLTRB(16, 12, 16, 100),
            children: [
              if (widget.store.pendingApprovals.isNotEmpty) ...[
                ...widget.store.pendingApprovals.map((a) => Card(
                      color: cs.tertiaryContainer,
                      shape: RoundedRectangleBorder(borderRadius: BorderRadius.circular(22)),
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

              // Expressive Hero Pair Card
              Container(
                padding: const EdgeInsets.all(20),
                decoration: BoxDecoration(
                  borderRadius: BorderRadius.circular(26),
                  gradient: LinearGradient(
                    colors: isDark
                        ? [const Color(0xFF0369A1), const Color(0xFF0C4A6E)]
                        : [const Color(0xFF0284C7), const Color(0xFF06B6D4)],
                    begin: Alignment.topLeft,
                    end: Alignment.bottomRight,
                  ),
                ),
                child: Row(
                  children: [
                    Container(
                      padding: const EdgeInsets.all(13),
                      decoration: BoxDecoration(
                        color: Colors.white.withValues(alpha: 0.18),
                        borderRadius: BorderRadius.circular(18),
                      ),
                      child: const Icon(Icons.qr_code_scanner_rounded, color: Colors.white, size: 28),
                    ),
                    const SizedBox(width: 14),
                    const Expanded(
                      child: Column(
                        crossAxisAlignment: CrossAxisAlignment.start,
                        children: [
                          Text(
                            'Pair New PC',
                            style: TextStyle(color: Colors.white, fontSize: 17, fontWeight: FontWeight.w800),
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
                        shape: RoundedRectangleBorder(borderRadius: BorderRadius.circular(16)),
                        padding: const EdgeInsets.symmetric(horizontal: 16, vertical: 12),
                      ),
                      child: const Text('Scan QR', style: TextStyle(fontWeight: FontWeight.w800)),
                    ),
                  ],
                ),
              ),
              const SizedBox(height: 22),

              Row(
                mainAxisAlignment: MainAxisAlignment.spaceBetween,
                children: [
                  Text(
                    'SELECT DEVICE',
                    style: TextStyle(fontSize: 11.5, fontWeight: FontWeight.w800, letterSpacing: 1.1, color: cs.onSurfaceVariant),
                  ),
                  if (widget.store.devices.isNotEmpty)
                    Text('Tap to select', style: TextStyle(fontSize: 11.5, color: cs.onSurfaceVariant)),
                ],
              ),
              const SizedBox(height: 10),

              if (widget.store.devices.isEmpty)
                Container(
                  padding: const EdgeInsets.all(18),
                  decoration: BoxDecoration(
                    color: cs.surfaceContainerLow,
                    borderRadius: BorderRadius.circular(22),
                    border: Border.all(color: cs.outlineVariant.withValues(alpha: 0.55)),
                  ),
                  child: Row(
                    children: [
                      Icon(Icons.devices_other_rounded, color: cs.onSurfaceVariant, size: 26),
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
                  final statusColor = d.needsRepair
                      ? Colors.amber.shade700
                      : (d.isOnline ? Colors.green : Colors.grey);
                  final statusLabel = d.needsRepair
                      ? 'Re-Pair'
                      : (d.isOnline ? 'Online' : 'Offline');

                  return Container(
                    margin: const EdgeInsets.only(bottom: 10),
                    decoration: BoxDecoration(
                      color: selected ? cs.primaryContainer.withValues(alpha: 0.35) : cs.surfaceContainerLow,
                      borderRadius: BorderRadius.circular(22),
                      border: Border.all(
                        color: selected ? cs.primary : cs.outlineVariant.withValues(alpha: 0.55),
                        width: selected ? 2 : 1,
                      ),
                    ),
                    child: InkWell(
                      borderRadius: BorderRadius.circular(22),
                      onTap: () => setState(() => _selected = d),
                      child: Padding(
                        padding: const EdgeInsets.symmetric(horizontal: 14, vertical: 13),
                        child: Column(
                          children: [
                            Row(
                              children: [
                                CircleAvatar(
                                  backgroundColor: selected ? cs.primary : cs.primaryContainer,
                                  foregroundColor: selected ? cs.onPrimary : cs.onPrimaryContainer,
                                  child: Icon(d.deviceType == 'pc' ? Icons.computer_rounded : Icons.smartphone_rounded),
                                ),
                                const SizedBox(width: 12),
                                Expanded(
                                  child: Column(
                                    crossAxisAlignment: CrossAxisAlignment.start,
                                    children: [
                                      Row(
                                        children: [
                                          Flexible(
                                            child: Text(
                                              d.name,
                                              style: const TextStyle(fontWeight: FontWeight.w700, fontSize: 15),
                                              overflow: TextOverflow.ellipsis,
                                            ),
                                          ),
                                          if (selected) ...[
                                            const SizedBox(width: 6),
                                            Icon(Icons.check_circle_rounded, size: 17, color: cs.primary),
                                          ],
                                        ],
                                      ),
                                      const SizedBox(height: 2),
                                      Text('${d.ip}:${d.port}', style: TextStyle(fontSize: 12, color: cs.onSurfaceVariant)),
                                    ],
                                  ),
                                ),
                                Container(
                                  padding: const EdgeInsets.symmetric(horizontal: 10, vertical: 5),
                                  decoration: BoxDecoration(
                                    color: statusColor.withValues(alpha: 0.14),
                                    borderRadius: BorderRadius.circular(20),
                                  ),
                                  child: Row(
                                    mainAxisSize: MainAxisSize.min,
                                    children: [
                                      Container(
                                        width: 7,
                                        height: 7,
                                        decoration: BoxDecoration(shape: BoxShape.circle, color: statusColor),
                                      ),
                                      const SizedBox(width: 5),
                                      Text(
                                        statusLabel,
                                        style: TextStyle(fontSize: 11.5, fontWeight: FontWeight.w700, color: statusColor),
                                      ),
                                    ],
                                  ),
                                ),
                              ],
                            ),
                            if (selected) ...[
                              const Divider(height: 20),
                              Row(
                                mainAxisAlignment: MainAxisAlignment.spaceBetween,
                                children: [
                                  Row(
                                    children: [
                                      Switch.adaptive(
                                        value: d.trusted,
                                        onChanged: (v) => widget.store.setDeviceTrusted(d.id, v),
                                      ),
                                      const SizedBox(width: 4),
                                      Text(
                                        d.trusted ? 'Auto-Accept ON' : 'Ask First',
                                        style: const TextStyle(fontSize: 12.5, fontWeight: FontWeight.w600),
                                      ),
                                    ],
                                  ),
                                  TextButton.icon(
                                    onPressed: () => _removeDevice(d),
                                    icon: const Icon(Icons.delete_outline_rounded, size: 18, color: Colors.redAccent),
                                    label: const Text('Remove', style: TextStyle(color: Colors.redAccent)),
                                  ),
                                ],
                              ),
                            ],
                          ],
                        ),
                      ),
                    ),
                  );
                }),

              const SizedBox(height: 20),
              Text(
                active != null ? 'ACTIONS FOR ${active.name.toUpperCase()}' : 'DEVICE ACTIONS',
                style: TextStyle(fontSize: 11.5, fontWeight: FontWeight.w800, letterSpacing: 1.1, color: cs.onSurfaceVariant),
              ),
              const SizedBox(height: 10),

              GridView.count(
                crossAxisCount: 2,
                shrinkWrap: true,
                physics: const NeverScrollableScrollPhysics(),
                crossAxisSpacing: 12,
                mainAxisSpacing: 12,
                childAspectRatio: 1.48,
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
                    tint: Colors.amber.shade700,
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
                  label: const Text('Type & Send Text (Auto-Copy on PC)', style: TextStyle(fontWeight: FontWeight.w600)),
                  style: FilledButton.styleFrom(
                    padding: const EdgeInsets.symmetric(vertical: 16),
                    shape: RoundedRectangleBorder(borderRadius: BorderRadius.circular(18)),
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
      borderRadius: BorderRadius.circular(22),
      child: InkWell(
        borderRadius: BorderRadius.circular(22),
        onTap: onTap,
        child: Container(
          decoration: BoxDecoration(
            borderRadius: BorderRadius.circular(22),
            border: Border.all(color: cs.outlineVariant.withValues(alpha: 0.55)),
          ),
          padding: const EdgeInsets.all(14),
          child: Column(
            mainAxisAlignment: MainAxisAlignment.center,
            children: [
              Container(
                padding: const EdgeInsets.all(11),
                decoration: BoxDecoration(
                  color: tint.withValues(alpha: 0.14),
                  borderRadius: BorderRadius.circular(16),
                ),
                child: Icon(icon, size: 24, color: tint),
              ),
              const SizedBox(height: 10),
              Text(
                label,
                style: const TextStyle(fontWeight: FontWeight.w700, fontSize: 13),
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
