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

class DeviceDetailScreen extends StatefulWidget {
  final String deviceId;
  final DeviceStore store;
  final TransferService transferService;
  final VoidCallback onOpenTransfers;

  const DeviceDetailScreen({
    super.key,
    required this.deviceId,
    required this.store,
    required this.transferService,
    required this.onOpenTransfers,
  });

  @override
  State<DeviceDetailScreen> createState() => _DeviceDetailScreenState();
}

class _DeviceDetailScreenState extends State<DeviceDetailScreen> {
  SavedDevice? get _device {
    final idx = widget.store.devices.indexWhere((d) => d.id == widget.deviceId);
    if (idx < 0) return null;
    return widget.store.devices[idx];
  }

  Future<bool> _ensureReady(SavedDevice dev) async {
    if (dev.needsRepair) {
      final rescan = await AppDialog.confirm(
        context,
        title: 'Re-Pair Required',
        message: '${dev.name} is reachable, but its pairing session expired. Scan the PC QR code again to reconnect.',
        confirmLabel: 'Scan QR',
      );
      if (rescan && mounted) {
        await Navigator.of(context).push<SavedDevice>(
          MaterialPageRoute(builder: (_) => QrScanScreen(transferService: widget.transferService)),
        );
      }
      return false;
    }
    if (!dev.isOnline) {
      await widget.transferService.refreshOnlineStatuses();
      final refreshed = _device;
      if (refreshed == null || !refreshed.isOnline) {
        if (mounted) {
          await AppDialog.warning(
            context,
            title: 'Device Offline',
            message: '${dev.name} is currently offline. Open QuickDrop on your PC on the same Wi-Fi/Hotspot and try again.',
          );
        }
        return false;
      }
    }
    return true;
  }

  Future<void> _sendFiles(SavedDevice dev, {FileType type = FileType.any}) async {
    if (!await _ensureReady(dev)) return;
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
    if (!mounted) return;
    Navigator.of(context).pop();
    widget.onOpenTransfers();
  }

  Future<void> _sendFolder(SavedDevice dev) async {
    if (!await _ensureReady(dev)) return;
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
    if (!mounted) return;
    Navigator.of(context).pop();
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

  Future<void> _sendClipboard(SavedDevice dev) async {
    if (!await _ensureReady(dev)) return;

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

  Future<void> _sendCustomText(SavedDevice dev) async {
    if (!await _ensureReady(dev)) return;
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

  Future<void> _removeDevice(SavedDevice dev) async {
    final ok = await AppDialog.confirm(
      context,
      title: 'Remove Device?',
      message: 'Remove ${dev.name} (${dev.ip}) from saved devices?',
      confirmLabel: 'Remove',
      destructive: true,
    );
    if (!ok) return;
    await widget.store.removeDevice(dev.id);
    if (!mounted) return;
    await AppDialog.success(context, title: 'Device Removed', message: '${dev.name} has been removed.');
    if (mounted) Navigator.of(context).pop();
  }


  Future<void> _runRemote(SavedDevice dev, String action, String label) async {
    if (!await _ensureReady(dev)) return;
    HapticFeedback.lightImpact();
    try {
      await widget.transferService.sendRemoteCommand(dev, action);
    } catch (e) {
      if (!mounted) return;
      await AppDialog.warning(
        context,
        title: 'Permission Required',
        message: e.toString().replaceFirst('Exception: ', ''),
      );
    }
  }

  Future<void> _capturePcScreenshot(SavedDevice dev) async {
    if (!await _ensureReady(dev)) return;
    try {
      final f = await widget.transferService.requestPcScreenshot(dev);
      if (!mounted) return;
      await AppDialog.success(
        context,
        title: 'PC Screenshot Saved',
        message: 'Saved to QuickDrop/Photos as ${f.uri.pathSegments.last}.',
      );
    } catch (e) {
      if (!mounted) return;
      await AppDialog.warning(
        context,
        title: 'Screenshot Not Allowed',
        message: e.toString().replaceFirst('Exception: ', ''),
      );
    }
  }

  Future<void> _openLinkOnPc(SavedDevice dev) async {
    if (!await _ensureReady(dev)) return;
    final clip = await Clipboard.getData(Clipboard.kTextPlain);
    final prefill = (clip?.text ?? '').trim();
    final ctrl = TextEditingController(
      text: (prefill.startsWith('http://') || prefill.startsWith('https://')) ? prefill : '',
    );
    if (!mounted) return;
    final url = await showDialog<String>(
      context: context,
      barrierDismissible: false,
      builder: (ctx) => AlertDialog(
        shape: RoundedRectangleBorder(borderRadius: BorderRadius.circular(24)),
        title: Text('Open Link on ${dev.name}', style: const TextStyle(fontWeight: FontWeight.w700)),
        content: TextField(
          controller: ctrl,
          autofocus: true,
          decoration: const InputDecoration(
            labelText: 'Website URL',
            hintText: 'https://...',
            border: OutlineInputBorder(),
          ),
        ),
        actions: [
          OutlinedButton(onPressed: () => Navigator.pop(ctx), child: const Text('Cancel')),
          FilledButton(onPressed: () => Navigator.pop(ctx, ctrl.text.trim()), child: const Text('Open on PC')),
        ],
      ),
    );
    if (url == null || url.isEmpty) return;
    try {
      await widget.transferService.sendOpenLink(dev, url);
      if (!mounted) return;
      await AppDialog.success(context, title: 'Link Opened', message: 'Opened link in ${dev.name} browser.');
    } catch (e) {
      if (!mounted) return;
      await AppDialog.warning(context, title: 'Cannot Open Link', message: e.toString().replaceFirst('Exception: ', ''));
    }
  }

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    return AnimatedBuilder(
      animation: widget.store,
      builder: (context, _) {
        final dev = _device;
        if (dev == null) {
          return Scaffold(
            appBar: AppBar(title: const Text('Device')),
            body: const Center(child: Text('Device not found.')),
          );
        }

        final statusColor = dev.needsRepair
            ? Colors.amber.shade700
            : (dev.isOnline ? Colors.green : Colors.grey);
        final statusLabel = dev.needsRepair
            ? 'Re-Pair Needed'
            : (dev.isOnline ? 'Online' : 'Offline');

        return Scaffold(
          appBar: AppBar(
            title: Text(dev.name, style: const TextStyle(fontWeight: FontWeight.w700)),
            actions: [
              IconButton(
                icon: const Icon(Icons.delete_outline_rounded, color: Colors.redAccent),
                tooltip: 'Remove Device',
                onPressed: () => _removeDevice(dev),
              ),
            ],
          ),
          body: ListView(
            padding: const EdgeInsets.fromLTRB(16, 10, 16, 28),
            children: [
              // Device Info Header Card
              Container(
                padding: const EdgeInsets.all(16),
                decoration: BoxDecoration(
                  color: cs.surfaceContainerLow,
                  borderRadius: BorderRadius.circular(22),
                  border: Border.all(color: cs.outlineVariant.withValues(alpha: 0.55)),
                ),
                child: Column(
                  children: [
                    Row(
                      children: [
                        CircleAvatar(
                          radius: 24,
                          backgroundColor: cs.primaryContainer,
                          foregroundColor: cs.onPrimaryContainer,
                          child: Icon(dev.deviceType == 'pc' ? Icons.computer_rounded : Icons.smartphone_rounded, size: 26),
                        ),
                        const SizedBox(width: 14),
                        Expanded(
                          child: Column(
                            crossAxisAlignment: CrossAxisAlignment.start,
                            children: [
                              Text(dev.name, style: const TextStyle(fontWeight: FontWeight.w800, fontSize: 16)),
                              const SizedBox(height: 2),
                              Text('${dev.ip}:${dev.port}', style: TextStyle(fontSize: 12.5, color: cs.onSurfaceVariant)),
                            ],
                          ),
                        ),
                        Container(
                          padding: const EdgeInsets.symmetric(horizontal: 11, vertical: 6),
                          decoration: BoxDecoration(
                            color: statusColor.withValues(alpha: 0.14),
                            borderRadius: BorderRadius.circular(20),
                          ),
                          child: Row(
                            mainAxisSize: MainAxisSize.min,
                            children: [
                              Container(width: 8, height: 8, decoration: BoxDecoration(shape: BoxShape.circle, color: statusColor)),
                              const SizedBox(width: 6),
                              Text(statusLabel, style: TextStyle(fontSize: 12, fontWeight: FontWeight.w700, color: statusColor)),
                            ],
                          ),
                        ),
                      ],
                    ),
                    const Divider(height: 22),
                    SwitchListTile(
                      contentPadding: EdgeInsets.zero,
                      title: const Text('Auto-Accept Files from This Device', style: TextStyle(fontWeight: FontWeight.w600, fontSize: 14)),
                      subtitle: const Text('Skip confirmation prompt for incoming transfers', style: TextStyle(fontSize: 12)),
                      value: dev.trusted,
                      onChanged: (v) => widget.store.setDeviceTrusted(dev.id, v),
                    ),
                  ],
                ),
              ),
              const SizedBox(height: 22),

              Text(
                'SEND TO ${dev.name.toUpperCase()}',
                style: TextStyle(fontSize: 11.5, fontWeight: FontWeight.w800, letterSpacing: 1.1, color: cs.onSurfaceVariant),
              ),
              const SizedBox(height: 10),

              GridView.count(
                crossAxisCount: 2,
                shrinkWrap: true,
                physics: const NeverScrollableScrollPhysics(),
                crossAxisSpacing: 12,
                mainAxisSpacing: 12,
                childAspectRatio: 1.45,
                children: [
                  _DetailActionTile(
                    icon: Icons.photo_library_rounded,
                    label: 'Photos & Videos',
                    tint: Colors.blue,
                    onTap: () => _sendFiles(dev, type: FileType.media),
                  ),
                  _DetailActionTile(
                    icon: Icons.insert_drive_file_rounded,
                    label: 'Any Files',
                    tint: Colors.teal,
                    onTap: () => _sendFiles(dev, type: FileType.any),
                  ),
                  _DetailActionTile(
                    icon: Icons.folder_rounded,
                    label: 'Whole Folder',
                    tint: Colors.amber.shade700,
                    onTap: () => _sendFolder(dev),
                  ),
                  _DetailActionTile(
                    icon: Icons.content_paste_go_rounded,
                    label: 'Send Clipboard',
                    tint: Colors.purple,
                    onTap: () => _sendClipboard(dev),
                  ),
                ],
              ),
              const SizedBox(height: 14),
              SizedBox(
                width: double.infinity,
                child: FilledButton.tonalIcon(
                  onPressed: () => _sendCustomText(dev),
                  icon: const Icon(Icons.text_fields_rounded),
                  label: const Text('Type & Send Text (Auto-Copy on PC)', style: TextStyle(fontWeight: FontWeight.w600)),
                  style: FilledButton.styleFrom(
                    padding: const EdgeInsets.symmetric(vertical: 16),
                    shape: RoundedRectangleBorder(borderRadius: BorderRadius.circular(18)),
                  ),
                ),
              ),
              const SizedBox(height: 18),
              Text(
                'PC Companion Tools',
                style: Theme.of(context).textTheme.titleSmall?.copyWith(fontWeight: FontWeight.w700),
              ),
              const SizedBox(height: 10),
              Row(
                children: [
                  Expanded(
                    child: FilledButton.tonalIcon(
                      onPressed: () => _capturePcScreenshot(dev),
                      icon: const Icon(Icons.screenshot_monitor_rounded, size: 19),
                      label: const Text('PC Screenshot', style: TextStyle(fontWeight: FontWeight.w600)),
                      style: FilledButton.styleFrom(
                        padding: const EdgeInsets.symmetric(vertical: 14),
                        shape: RoundedRectangleBorder(borderRadius: BorderRadius.circular(16)),
                      ),
                    ),
                  ),
                  const SizedBox(width: 10),
                  Expanded(
                    child: FilledButton.tonalIcon(
                      onPressed: () => _openLinkOnPc(dev),
                      icon: const Icon(Icons.open_in_browser_rounded, size: 19),
                      label: const Text('Open Link', style: TextStyle(fontWeight: FontWeight.w600)),
                      style: FilledButton.styleFrom(
                        padding: const EdgeInsets.symmetric(vertical: 14),
                        shape: RoundedRectangleBorder(borderRadius: BorderRadius.circular(16)),
                      ),
                    ),
                  ),
                ],
              ),
              const SizedBox(height: 14),
              Container(
                padding: const EdgeInsets.all(14),
                decoration: BoxDecoration(
                  color: cs.surfaceContainerLow,
                  borderRadius: BorderRadius.circular(20),
                  border: Border.all(color: cs.outlineVariant.withValues(alpha: 0.55)),
                ),
                child: Column(
                  crossAxisAlignment: CrossAxisAlignment.start,
                  children: [
                    Row(
                      children: [
                        Icon(Icons.settings_remote_rounded, size: 18, color: cs.primary),
                        const SizedBox(width: 8),
                        Text(
                          'PC Media & Volume Remote',
                          style: Theme.of(context).textTheme.titleSmall?.copyWith(fontWeight: FontWeight.w700),
                        ),
                      ],
                    ),
                    const SizedBox(height: 10),
                    Row(
                      mainAxisAlignment: MainAxisAlignment.spaceEvenly,
                      children: [
                        IconButton.filledTonal(
                          tooltip: 'Previous',
                          onPressed: () => _runRemote(dev, 'prev_track', 'Previous'),
                          icon: const Icon(Icons.skip_previous_rounded),
                        ),
                        IconButton.filled(
                          tooltip: 'Play / Pause',
                          onPressed: () => _runRemote(dev, 'play_pause', 'Play/Pause'),
                          icon: const Icon(Icons.play_arrow_rounded),
                        ),
                        IconButton.filledTonal(
                          tooltip: 'Next',
                          onPressed: () => _runRemote(dev, 'next_track', 'Next'),
                          icon: const Icon(Icons.skip_next_rounded),
                        ),
                      ],
                    ),
                    const SizedBox(height: 8),
                    Row(
                      mainAxisAlignment: MainAxisAlignment.spaceEvenly,
                      children: [
                        IconButton.outlined(
                          tooltip: 'Volume Down',
                          onPressed: () => _runRemote(dev, 'vol_down', 'Volume Down'),
                          icon: const Icon(Icons.volume_down_rounded),
                        ),
                        IconButton.outlined(
                          tooltip: 'Mute',
                          onPressed: () => _runRemote(dev, 'vol_mute', 'Mute'),
                          icon: const Icon(Icons.volume_off_rounded),
                        ),
                        IconButton.outlined(
                          tooltip: 'Volume Up',
                          onPressed: () => _runRemote(dev, 'vol_up', 'Volume Up'),
                          icon: const Icon(Icons.volume_up_rounded),
                        ),
                        IconButton.outlined(
                          tooltip: 'Lock PC',
                          onPressed: () => _runRemote(dev, 'lock_screen', 'Lock PC'),
                          icon: const Icon(Icons.lock_rounded),
                        ),
                      ],
                    ),
                  ],
                ),
              ),
            ],
          ),
        );
      },
    );
  }
}

class _DetailActionTile extends StatelessWidget {
  final IconData icon;
  final String label;
  final Color tint;
  final VoidCallback onTap;

  const _DetailActionTile({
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
