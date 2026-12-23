import 'dart:io';
import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import '../models/models.dart';
import '../services/device_store.dart';
import '../services/native_bridge.dart';
import '../services/transfer_service.dart';
import '../widgets/app_dialog.dart';

class ClipboardVaultScreen extends StatelessWidget {
  final DeviceStore store;
  final TransferService transferService;

  const ClipboardVaultScreen({
    super.key,
    required this.store,
    required this.transferService,
  });

  Future<void> _copyItem(BuildContext context, ClipboardHistoryItem item) async {
    if (item.type == 'image' && item.imagePath.isNotEmpty) {
      final ok = await NativeBridge.setClipboardImage(item.imagePath);
      if (!context.mounted) return;
      if (ok) {
        await AppDialog.success(context, title: 'Image Copied', message: 'Image copied to your phone clipboard.');
      } else {
        await AppDialog.warning(context, title: 'Image Missing', message: 'The saved image file was moved or deleted.');
      }
    } else {
      await Clipboard.setData(ClipboardData(text: item.text));
      if (!context.mounted) return;
      await AppDialog.success(context, title: 'Copied', message: 'Text copied to your phone clipboard.');
    }
  }

  Future<void> _resendItem(BuildContext context, ClipboardHistoryItem item) async {
    if (store.devices.isEmpty) {
      await AppDialog.warning(context, title: 'No Paired Device', message: 'Pair a PC first to resend clipboard items.');
      return;
    }
    final dev = store.devices.firstWhere((d) => d.isOnline, orElse: () => store.devices.first);
    try {
      if (item.type == 'image' && item.imagePath.isNotEmpty) {
        final f = File(item.imagePath);
        if (!await f.exists()) throw Exception('Saved image file no longer exists.');
        final bytes = await f.readAsBytes();
        await transferService.sendClipboardImage(dev, bytes);
      } else {
        await transferService.sendText(dev, item.text);
      }
      if (!context.mounted) return;
      await AppDialog.success(context, title: 'Resent', message: 'Sent clipboard item to ${dev.name}.');
    } catch (e) {
      if (!context.mounted) return;
      await AppDialog.error(context, title: 'Send Failed', message: e.toString().replaceFirst('Exception: ', ''));
    }
  }

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    return Scaffold(
      appBar: AppBar(
        title: const Text('Clipboard Vault', style: TextStyle(fontWeight: FontWeight.w800)),
        actions: [
          IconButton(
            tooltip: 'Clear History',
            icon: const Icon(Icons.delete_sweep_rounded),
            onPressed: () async {
              final ok = await AppDialog.confirm(
                context,
                title: 'Clear Clipboard Vault?',
                message: 'Remove all saved clipboard history entries from this phone?',
                confirmLabel: 'Clear',
              );
              if (ok) await store.clearClipboardHistory();
            },
          ),
        ],
      ),
      body: AnimatedBuilder(
        animation: store,
        builder: (context, _) {
          final items = store.clipboardHistory;
          if (items.isEmpty) {
            return Center(
              child: Padding(
                padding: const EdgeInsets.all(32),
                child: Column(
                  mainAxisSize: MainAxisSize.min,
                  children: [
                    Container(
                      padding: const EdgeInsets.all(20),
                      decoration: BoxDecoration(
                        color: cs.primaryContainer.withValues(alpha: 0.65),
                        borderRadius: BorderRadius.circular(26),
                      ),
                      child: Icon(Icons.inventory_2_rounded, size: 42, color: cs.primary),
                    ),
                    const SizedBox(height: 16),
                    const Text('Clipboard Vault is Empty', style: TextStyle(fontSize: 18, fontWeight: FontWeight.w700)),
                    const SizedBox(height: 6),
                    Text(
                      'Sent and received clipboard texts, links, and screenshots will be saved here for instant re-copy.',
                      textAlign: TextAlign.center,
                      style: TextStyle(color: cs.onSurfaceVariant, fontSize: 13.5),
                    ),
                  ],
                ),
              ),
            );
          }

          return ListView.separated(
            padding: const EdgeInsets.all(16),
            itemCount: items.length,
            separatorBuilder: (_, __) => const SizedBox(height: 10),
            itemBuilder: (context, i) {
              final item = items[i];
              final isImg = item.type == 'image';
              return Container(
                decoration: BoxDecoration(
                  color: cs.surfaceContainerLow,
                  borderRadius: BorderRadius.circular(20),
                  border: Border.all(color: cs.outlineVariant.withValues(alpha: 0.7)),
                ),
                padding: const EdgeInsets.all(14),
                child: Column(
                  crossAxisAlignment: CrossAxisAlignment.start,
                  children: [
                    Row(
                      children: [
                        Icon(isImg ? Icons.image_rounded : Icons.content_paste_rounded, size: 20, color: cs.primary),
                        const SizedBox(width: 8),
                        Expanded(
                          child: Text(
                            '${item.direction == "send" ? "Sent to" : "From"} ${item.deviceName} • ${item.timestamp}',
                            style: TextStyle(fontSize: 11.5, color: cs.onSurfaceVariant, fontWeight: FontWeight.w600),
                          ),
                        ),
                      ],
                    ),
                    const SizedBox(height: 8),
                    if (isImg && item.imagePath.isNotEmpty && File(item.imagePath).existsSync())
                      ClipRRect(
                        borderRadius: BorderRadius.circular(12),
                        child: Image.file(File(item.imagePath), height: 120, width: double.infinity, fit: BoxFit.cover),
                      )
                    else
                      Text(
                        item.text.isEmpty ? 'Image file' : item.text,
                        maxLines: 3,
                        overflow: TextOverflow.ellipsis,
                        style: const TextStyle(fontSize: 13.5, height: 1.4),
                      ),
                    const SizedBox(height: 10),
                    Row(
                      mainAxisAlignment: MainAxisAlignment.end,
                      children: [
                        OutlinedButton.icon(
                          onPressed: () => _copyItem(context, item),
                          icon: const Icon(Icons.copy_rounded, size: 16),
                          label: const Text('Copy'),
                        ),
                        const SizedBox(width: 8),
                        FilledButton.tonalIcon(
                          onPressed: () => _resendItem(context, item),
                          icon: const Icon(Icons.send_rounded, size: 16),
                          label: const Text('Resend'),
                        ),
                      ],
                    ),
                  ],
                ),
              );
            },
          );
        },
      ),
    );
  }
}
