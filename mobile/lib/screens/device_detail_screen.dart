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
    String? sentText;
    try {
      sentText = await showDialog<String>(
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
    } finally {
      ctrl.dispose();
    }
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
    if (!mounted) return;
    final ctrl = TextEditingController(
      text: (prefill.startsWith('http://') || prefill.startsWith('https://')) ? prefill : '',
    );
    String? url;
    try {
      url = await showDialog<String>(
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
    } finally {
      ctrl.dispose();
    }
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
            ? const Color(0xFFFF9F0A)
            : (dev.isOnline ? const Color(0xFF30D158) : cs.onSurfaceVariant);
        final statusLabel = dev.needsRepair
            ? 'Re-Pair'
            : (dev.isOnline ? 'Online' : 'Offline');

        return Scaffold(
          appBar: AppBar(
            toolbarHeight: 48,
            title: Row(
              children: [
                Flexible(
                  child: Text(
                    dev.name,
                    maxLines: 1,
                    overflow: TextOverflow.ellipsis,
                    style: const TextStyle(fontWeight: FontWeight.w700, fontSize: 17),
                  ),
                ),
                const SizedBox(width: 8),
                Container(
                  padding: const EdgeInsets.symmetric(horizontal: 8, vertical: 3),
                  decoration: BoxDecoration(
                    color: statusColor.withValues(alpha: 0.14),
                    borderRadius: BorderRadius.circular(99),
                  ),
                  child: Row(
                    mainAxisSize: MainAxisSize.min,
                    children: [
                      Container(width: 6, height: 6, decoration: BoxDecoration(shape: BoxShape.circle, color: statusColor)),
                      const SizedBox(width: 4),
                      Text(statusLabel, style: TextStyle(fontSize: 11, fontWeight: FontWeight.w700, color: statusColor)),
                    ],
                  ),
                ),
              ],
            ),
            actions: [
              IconButton(
                icon: const Icon(Icons.delete_outline_rounded, color: Colors.redAccent, size: 21),
                tooltip: 'Remove Device',
                onPressed: () => _removeDevice(dev),
              ),
            ],
          ),
          body: SafeArea(
            top: false,
            child: LayoutBuilder(
              builder: (context, constraints) {
                final compact = constraints.maxHeight < 640;
                final gap = compact ? 8.0 : 12.0;
                final pad = compact ? 10.0 : 14.0;
                return SingleChildScrollView(
                  padding: EdgeInsets.fromLTRB(14, compact ? 4 : 8, 14, compact ? 10 : 14),
                  child: ConstrainedBox(
                    constraints: BoxConstraints(minHeight: (constraints.maxHeight - 20).clamp(0, double.infinity)),
                    child: Column(
                      mainAxisAlignment: MainAxisAlignment.spaceBetween,
                      crossAxisAlignment: CrossAxisAlignment.stretch,
                      children: [
                        Column(
                          crossAxisAlignment: CrossAxisAlignment.stretch,
                          children: [
                            // 1. Compact Device Identity + Auto-Accept Bar
                            Container(
                              padding: EdgeInsets.symmetric(horizontal: pad, vertical: compact ? 8 : 10),
                              decoration: BoxDecoration(
                                color: cs.surfaceContainerLow,
                                borderRadius: BorderRadius.circular(14),
                                border: Border.all(color: cs.outlineVariant.withValues(alpha: 0.65)),
                              ),
                              child: Row(
                                children: [
                                  Container(
                                    width: 36,
                                    height: 36,
                                    decoration: BoxDecoration(
                                      color: cs.primaryContainer,
                                      borderRadius: BorderRadius.circular(10),
                                    ),
                                    child: Icon(
                                      dev.deviceType == 'pc' ? Icons.computer_rounded : Icons.smartphone_rounded,
                                      size: 20,
                                      color: cs.onPrimaryContainer,
                                    ),
                                  ),
                                  const SizedBox(width: 10),
                                  Expanded(
                                    child: Column(
                                      crossAxisAlignment: CrossAxisAlignment.start,
                                      children: [
                                        Text(
                                          '${dev.ip}:${dev.port}',
                                          maxLines: 1,
                                          overflow: TextOverflow.ellipsis,
                                          style: const TextStyle(fontWeight: FontWeight.w700, fontSize: 12.5),
                                        ),
                                        Text(
                                          'Auto-accept incoming files',
                                          maxLines: 1,
                                          overflow: TextOverflow.ellipsis,
                                          style: TextStyle(fontSize: 11, color: cs.onSurfaceVariant),
                                        ),
                                      ],
                                    ),
                                  ),
                                  Transform.scale(
                                    scale: 0.86,
                                    child: Switch(
                                      value: dev.trusted,
                                      onChanged: (v) => widget.store.setDeviceTrusted(dev.id, v),
                                    ),
                                  ),
                                ],
                              ),
                            ),
                            SizedBox(height: gap),

                            // 2. Quick Send & Tools (2 Compact Rows — Fits Everything on 1 Screen!)
                            Padding(
                              padding: const EdgeInsets.only(left: 2, bottom: 6),
                              child: Text(
                                'SEND & TOOLS',
                                style: TextStyle(fontSize: 10.5, fontWeight: FontWeight.w800, letterSpacing: 1.0, color: cs.onSurfaceVariant),
                              ),
                            ),
                            Row(
                              children: [
                                Expanded(
                                  child: _CompactTile(
                                    icon: Icons.photo_library_rounded,
                                    label: 'Photos',
                                    tint: const Color(0xFF0A84FF),
                                    compact: compact,
                                    onTap: () => _sendFiles(dev, type: FileType.media),
                                  ),
                                ),
                                const SizedBox(width: 8),
                                Expanded(
                                  child: _CompactTile(
                                    icon: Icons.insert_drive_file_rounded,
                                    label: 'Files',
                                    tint: const Color(0xFF30D158),
                                    compact: compact,
                                    onTap: () => _sendFiles(dev, type: FileType.any),
                                  ),
                                ),
                                const SizedBox(width: 8),
                                Expanded(
                                  child: _CompactTile(
                                    icon: Icons.folder_rounded,
                                    label: 'Folder',
                                    tint: const Color(0xFFFF9F0A),
                                    compact: compact,
                                    onTap: () => _sendFolder(dev),
                                  ),
                                ),
                                const SizedBox(width: 8),
                                Expanded(
                                  child: _CompactTile(
                                    icon: Icons.content_paste_go_rounded,
                                    label: 'Clipboard',
                                    tint: const Color(0xFFBF5AF2),
                                    compact: compact,
                                    onTap: () => _sendClipboard(dev),
                                  ),
                                ),
                              ],
                            ),
                            const SizedBox(height: 8),
                            Row(
                              children: [
                                Expanded(
                                  child: _CompactTile(
                                    icon: Icons.text_fields_rounded,
                                    label: 'Send Text',
                                    tint: const Color(0xFF5E5CE6),
                                    compact: compact,
                                    onTap: () => _sendCustomText(dev),
                                  ),
                                ),
                                const SizedBox(width: 8),
                                Expanded(
                                  child: _CompactTile(
                                    icon: Icons.screenshot_monitor_rounded,
                                    label: 'Screenshot',
                                    tint: const Color(0xFF32ADE6),
                                    compact: compact,
                                    onTap: () => _capturePcScreenshot(dev),
                                  ),
                                ),
                                const SizedBox(width: 8),
                                Expanded(
                                  child: _CompactTile(
                                    icon: Icons.open_in_browser_rounded,
                                    label: 'Open Link',
                                    tint: const Color(0xFFFF375F),
                                    compact: compact,
                                    onTap: () => _openLinkOnPc(dev),
                                  ),
                                ),
                              ],
                            ),
                          ],
                        ),
                        SizedBox(height: gap),

                        // 3. Compact Apple Control-Center Media & Volume Remote (Always Visible on Screen 1!)
                        Container(
                          padding: EdgeInsets.all(pad),
                          decoration: BoxDecoration(
                            color: cs.surfaceContainerLow,
                            borderRadius: BorderRadius.circular(16),
                            border: Border.all(color: cs.outlineVariant.withValues(alpha: 0.65)),
                          ),
                          child: Column(
                            mainAxisSize: MainAxisSize.min,
                            children: [
                              Row(
                                children: [
                                  Icon(Icons.settings_remote_rounded, size: 16, color: cs.primary),
                                  const SizedBox(width: 6),
                                  const Expanded(
                                    child: Text(
                                      'Media & Volume Remote',
                                      maxLines: 1,
                                      overflow: TextOverflow.ellipsis,
                                      style: TextStyle(fontWeight: FontWeight.w700, fontSize: 13),
                                    ),
                                  ),
                                  TextButton.icon(
                                    onPressed: () => _runRemote(dev, 'lock_screen', 'Lock PC'),
                                    icon: const Icon(Icons.lock_rounded, size: 14),
                                    label: const Text('Lock PC', style: TextStyle(fontSize: 11.5, fontWeight: FontWeight.w700)),
                                    style: TextButton.styleFrom(
                                      padding: const EdgeInsets.symmetric(horizontal: 10, vertical: 4),
                                      minimumSize: Size.zero,
                                      tapTargetSize: MaterialTapTargetSize.shrinkWrap,
                                      backgroundColor: cs.surfaceContainerHigh,
                                      shape: RoundedRectangleBorder(borderRadius: BorderRadius.circular(99)),
                                    ),
                                  ),
                                ],
                              ),
                              SizedBox(height: compact ? 8 : 12),
                              Row(
                                children: [
                                  Expanded(
                                    child: _RemoteBtn(
                                      icon: Icons.skip_previous_rounded,
                                      label: 'Prev',
                                      compact: compact,
                                      onTap: () => _runRemote(dev, 'prev_track', 'Previous'),
                                    ),
                                  ),
                                  const SizedBox(width: 8),
                                  Expanded(
                                    flex: 2,
                                    child: _RemoteBtn(
                                      icon: Icons.play_arrow_rounded,
                                      label: 'Play / Pause',
                                      primary: true,
                                      compact: compact,
                                      onTap: () => _runRemote(dev, 'play_pause', 'Play/Pause'),
                                    ),
                                  ),
                                  const SizedBox(width: 8),
                                  Expanded(
                                    child: _RemoteBtn(
                                      icon: Icons.skip_next_rounded,
                                      label: 'Next',
                                      compact: compact,
                                      onTap: () => _runRemote(dev, 'next_track', 'Next'),
                                    ),
                                  ),
                                ],
                              ),
                              const SizedBox(height: 8),
                              Row(
                                children: [
                                  Expanded(
                                    child: _RemoteBtn(
                                      icon: Icons.volume_down_rounded,
                                      label: 'Vol -',
                                      compact: compact,
                                      onTap: () => _runRemote(dev, 'vol_down', 'Volume Down'),
                                    ),
                                  ),
                                  const SizedBox(width: 8),
                                  Expanded(
                                    child: _RemoteBtn(
                                      icon: Icons.volume_off_rounded,
                                      label: 'Mute',
                                      compact: compact,
                                      onTap: () => _runRemote(dev, 'vol_mute', 'Mute'),
                                    ),
                                  ),
                                  const SizedBox(width: 8),
                                  Expanded(
                                    child: _RemoteBtn(
                                      icon: Icons.volume_up_rounded,
                                      label: 'Vol +',
                                      compact: compact,
                                      onTap: () => _runRemote(dev, 'vol_up', 'Volume Up'),
                                    ),
                                  ),
                                ],
                              ),
                            ],
                          ),
                        ),
                      ],
                    ),
                  ),
                );
              },
            ),
          ),
        );
      },
    );
  }
}

class _CompactTile extends StatelessWidget {
  final IconData icon;
  final String label;
  final Color tint;
  final bool compact;
  final VoidCallback onTap;

  const _CompactTile({
    required this.icon,
    required this.label,
    required this.tint,
    required this.compact,
    required this.onTap,
  });

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    return Material(
      color: cs.surfaceContainerLow,
      borderRadius: BorderRadius.circular(14),
      child: InkWell(
        borderRadius: BorderRadius.circular(14),
        onTap: onTap,
        child: Container(
          padding: EdgeInsets.symmetric(horizontal: 6, vertical: compact ? 9 : 12),
          decoration: BoxDecoration(
            borderRadius: BorderRadius.circular(14),
            border: Border.all(color: cs.outlineVariant.withValues(alpha: 0.65)),
          ),
          child: Column(
            mainAxisSize: MainAxisSize.min,
            children: [
              Container(
                padding: EdgeInsets.all(compact ? 7 : 8),
                decoration: BoxDecoration(
                  color: tint.withValues(alpha: 0.14),
                  borderRadius: BorderRadius.circular(10),
                ),
                child: Icon(icon, size: compact ? 18 : 20, color: tint),
              ),
              SizedBox(height: compact ? 5 : 6),
              Text(
                label,
                maxLines: 1,
                overflow: TextOverflow.ellipsis,
                style: const TextStyle(fontWeight: FontWeight.w700, fontSize: 11.5),
              ),
            ],
          ),
        ),
      ),
    );
  }
}

class _RemoteBtn extends StatelessWidget {
  final IconData icon;
  final String label;
  final bool primary;
  final bool compact;
  final VoidCallback onTap;

  const _RemoteBtn({
    required this.icon,
    required this.label,
    this.primary = false,
    required this.compact,
    required this.onTap,
  });

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    final bg = primary ? cs.primary : cs.surfaceContainerHigh;
    final fg = primary ? cs.onPrimary : cs.onSurface;
    return Material(
      color: bg,
      borderRadius: BorderRadius.circular(12),
      child: InkWell(
        borderRadius: BorderRadius.circular(12),
        onTap: onTap,
        child: Padding(
          padding: EdgeInsets.symmetric(horizontal: 8, vertical: compact ? 9 : 11),
          child: Row(
            mainAxisAlignment: MainAxisAlignment.center,
            mainAxisSize: MainAxisSize.min,
            children: [
              Icon(icon, size: 18, color: fg),
              const SizedBox(width: 4),
              Flexible(
                child: Text(
                  label,
                  maxLines: 1,
                  overflow: TextOverflow.ellipsis,
                  style: TextStyle(fontSize: 11.5, fontWeight: FontWeight.w700, color: fg),
                ),
              ),
            ],
          ),
        ),
      ),
    );
  }
}
