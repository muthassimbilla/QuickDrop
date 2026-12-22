import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import '../models/models.dart';
import '../services/native_bridge.dart';
import '../services/transfer_service.dart';
import '../widgets/app_dialog.dart';

class TransfersScreen extends StatefulWidget {
  final TransferService transferService;
  const TransfersScreen({super.key, required this.transferService});

  @override
  State<TransfersScreen> createState() => _TransfersScreenState();
}

class _TransfersScreenState extends State<TransfersScreen> {
  String _filter = 'receive'; // 'receive' or 'send'

  String _fmtBytes(int bytes) {
    if (bytes < 1024) return '$bytes B';
    if (bytes < 1024 * 1024) return '${(bytes / 1024).toStringAsFixed(1)} KB';
    if (bytes < 1024 * 1024 * 1024) return '${(bytes / (1024 * 1024)).toStringAsFixed(1)} MB';
    return '${(bytes / (1024 * 1024 * 1024)).toStringAsFixed(2)} GB';
  }

  String _fmtSpeed(double bps) {
    if (bps >= 1024 * 1024) return '${(bps / (1024 * 1024)).toStringAsFixed(1)} MB/s';
    if (bps >= 1024) return '${(bps / 1024).toStringAsFixed(0)} KB/s';
    return '${bps.toStringAsFixed(0)} B/s';
  }

  ({IconData icon, Color color, String badge}) _fileTypeMeta(TransferItem t) {
    if (t.isFolder) return (icon: Icons.folder_rounded, color: Colors.orange, badge: 'FOLDER');
    final ext = t.fileName.contains('.') ? t.fileName.split('.').last.toLowerCase() : '';
    if (const {'jpg', 'jpeg', 'png', 'webp', 'gif', 'heic', 'bmp'}.contains(ext)) {
      return (icon: Icons.image_rounded, color: Colors.blue, badge: ext.toUpperCase());
    }
    if (const {'mp4', 'mkv', 'mov', 'avi', 'webm', '3gp'}.contains(ext)) {
      return (icon: Icons.movie_rounded, color: Colors.purple, badge: ext.toUpperCase());
    }
    if (const {'mp3', 'wav', 'flac', 'm4a', 'ogg', 'aac'}.contains(ext)) {
      return (icon: Icons.audiotrack_rounded, color: Colors.pink, badge: ext.toUpperCase());
    }
    if (ext == 'pdf') {
      return (icon: Icons.picture_as_pdf_rounded, color: Colors.redAccent, badge: 'PDF');
    }
    if (const {'zip', 'rar', '7z', 'tar', 'gz'}.contains(ext)) {
      return (icon: Icons.folder_zip_rounded, color: Colors.amber.shade700, badge: ext.toUpperCase());
    }
    if (const {'apk', 'xapk', 'exe', 'msi'}.contains(ext)) {
      return (icon: Icons.android_rounded, color: Colors.green, badge: ext.toUpperCase());
    }
    if (const {'doc', 'docx', 'xls', 'xlsx', 'ppt', 'pptx', 'txt', 'csv'}.contains(ext)) {
      return (icon: Icons.description_rounded, color: Colors.indigo, badge: ext.toUpperCase());
    }
    return (icon: Icons.insert_drive_file_rounded, color: Colors.teal, badge: ext.isEmpty ? 'FILE' : ext.toUpperCase());
  }

  Future<void> _openFile(BuildContext context, TransferItem t) async {
    final ok = await NativeBridge.openFile(t.filePath);
    if (!ok && context.mounted) {
      await AppDialog.warning(
        context,
        title: 'Cannot Open File',
        message: 'No app was found to open "${t.fileName}", or the file was moved.\n\nPath: ${t.filePath}',
      );
    }
  }

  Future<void> _locatePath(BuildContext context, TransferItem t) async {
    await showDialog<void>(
      context: context,
      barrierDismissible: false,
      builder: (ctx) => AlertDialog(
        shape: RoundedRectangleBorder(borderRadius: BorderRadius.circular(24)),
        icon: const Icon(Icons.folder_open_rounded, size: 34),
        title: const Text('Saved File Location', textAlign: TextAlign.center, style: TextStyle(fontWeight: FontWeight.w700)),
        content: SelectableText(
          t.filePath,
          textAlign: TextAlign.center,
          style: const TextStyle(fontSize: 13, height: 1.4),
        ),
        actionsAlignment: MainAxisAlignment.center,
        actions: [
          OutlinedButton.icon(
            onPressed: () async {
              await Clipboard.setData(ClipboardData(text: t.filePath));
              if (ctx.mounted) Navigator.pop(ctx);
              if (context.mounted) {
                await AppDialog.success(context, title: 'Path Copied', message: 'File path copied to clipboard.');
              }
            },
            icon: const Icon(Icons.copy_rounded, size: 17),
            label: const Text('Copy Path'),
          ),
          FilledButton.icon(
            onPressed: () async {
              Navigator.pop(ctx);
              final ok = await NativeBridge.openFolder(t.filePath);
              if (!ok && context.mounted) {
                await AppDialog.warning(
                  context,
                  title: 'Folder Path',
                  message: 'Saved at:\n${t.filePath}',
                );
              }
            },
            icon: const Icon(Icons.open_in_new_rounded, size: 17),
            label: const Text('Open Folder'),
          ),
        ],
      ),
    );
  }

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    return AnimatedBuilder(
      animation: widget.transferService,
      builder: (context, _) {
        final all = widget.transferService.queue;
        final recvList = all.where((t) => t.direction == 'receive').toList();
        final sentList = all.where((t) => t.direction != 'receive').toList();
        final items = _filter == 'receive' ? recvList : sentList;

        return Column(
          children: [
            Padding(
              padding: const EdgeInsets.fromLTRB(16, 10, 16, 8),
              child: SizedBox(
                width: double.infinity,
                child: SegmentedButton<String>(
                  segments: [
                    ButtonSegment(
                      value: 'receive',
                      label: Text('Received (${recvList.length})'),
                      icon: const Icon(Icons.download_rounded, size: 18),
                    ),
                    ButtonSegment(
                      value: 'send',
                      label: Text('Sent (${sentList.length})'),
                      icon: const Icon(Icons.upload_rounded, size: 18),
                    ),
                  ],
                  selected: {_filter},
                  onSelectionChanged: (v) => setState(() => _filter = v.first),
                ),
              ),
            ),
            Expanded(
              child: items.isEmpty
                  ? Center(
                      child: Padding(
                        padding: const EdgeInsets.all(32),
                        child: Column(
                          mainAxisSize: MainAxisSize.min,
                          children: [
                            Container(
                              padding: const EdgeInsets.all(20),
                              decoration: BoxDecoration(
                                color: cs.primaryContainer.withValues(alpha: 0.55),
                                borderRadius: BorderRadius.circular(26),
                              ),
                              child: Icon(
                                _filter == 'receive' ? Icons.download_rounded : Icons.upload_rounded,
                                size: 42,
                                color: cs.primary,
                              ),
                            ),
                            const SizedBox(height: 16),
                            Text(
                              _filter == 'receive' ? 'No Received Files Yet' : 'No Sent Files Yet',
                              style: const TextStyle(fontSize: 18, fontWeight: FontWeight.w700),
                            ),
                            const SizedBox(height: 6),
                            Text(
                              _filter == 'receive'
                                  ? 'Files received from your PC will appear here with Open & Locate options.'
                                  : 'Files you send from your phone will appear here with live transfer speed.',
                              textAlign: TextAlign.center,
                              style: TextStyle(color: cs.onSurfaceVariant, fontSize: 13.5, height: 1.4),
                            ),
                          ],
                        ),
                      ),
                    )
                  : ListView.separated(
                      padding: const EdgeInsets.fromLTRB(16, 8, 16, 100),
                      itemCount: items.length,
                      separatorBuilder: (_, __) => const SizedBox(height: 12),
                      itemBuilder: (context, i) {
                        final t = items[i];
                        final meta = _fileTypeMeta(t);
                        final pct = (t.progress * 100).toStringAsFixed(0);
                        final speed = t.speedBytesPerSec > 0
                            ? '${_fmtSpeed(t.speedBytesPerSec)} • ETA ${t.etaText}'
                            : t.status.name.toUpperCase();

                        return Container(
                          decoration: BoxDecoration(
                            color: cs.surfaceContainerLow,
                            borderRadius: BorderRadius.circular(22),
                            border: Border.all(color: cs.outlineVariant.withValues(alpha: 0.55)),
                          ),
                          padding: const EdgeInsets.all(15),
                          child: Column(
                            crossAxisAlignment: CrossAxisAlignment.start,
                            children: [
                              Row(
                                children: [
                                  Container(
                                    padding: const EdgeInsets.all(10),
                                    decoration: BoxDecoration(
                                      color: meta.color.withValues(alpha: 0.14),
                                      borderRadius: BorderRadius.circular(14),
                                    ),
                                    child: Icon(meta.icon, size: 22, color: meta.color),
                                  ),
                                  const SizedBox(width: 12),
                                  Expanded(
                                    child: Column(
                                      crossAxisAlignment: CrossAxisAlignment.start,
                                      children: [
                                        Text(
                                          t.fileName,
                                          style: const TextStyle(fontWeight: FontWeight.w700, fontSize: 14.5),
                                          overflow: TextOverflow.ellipsis,
                                        ),
                                        const SizedBox(height: 2),
                                        Text(
                                          '${meta.badge} • ${t.deviceName}',
                                          style: TextStyle(fontSize: 11.5, color: cs.onSurfaceVariant),
                                          overflow: TextOverflow.ellipsis,
                                        ),
                                      ],
                                    ),
                                  ),
                                  const SizedBox(width: 8),
                                  Text('$pct%', style: TextStyle(fontWeight: FontWeight.w800, color: cs.primary, fontSize: 14)),
                                ],
                              ),
                              const SizedBox(height: 12),
                              ClipRRect(
                                borderRadius: BorderRadius.circular(8),
                                child: LinearProgressIndicator(value: t.progress, minHeight: 7),
                              ),
                              const SizedBox(height: 8),
                              Row(
                                mainAxisAlignment: MainAxisAlignment.spaceBetween,
                                children: [
                                  Text('${_fmtBytes(t.sentBytes)} / ${_fmtBytes(t.totalBytes)}', style: TextStyle(fontSize: 12, color: cs.onSurfaceVariant)),
                                  Text(speed, style: TextStyle(fontSize: 12, fontWeight: FontWeight.w600, color: cs.onSurfaceVariant)),
                                ],
                              ),
                              if (t.errorMessage != null) ...[
                                const SizedBox(height: 6),
                                Text(t.errorMessage!, style: const TextStyle(color: Colors.redAccent, fontSize: 12)),
                              ],
                              const SizedBox(height: 10),
                              Row(
                                mainAxisAlignment: MainAxisAlignment.end,
                                children: [
                                  if (t.status == TransferStatus.completed) ...[
                                    // Locate button ONLY on Received files (not Sent!)
                                    if (t.direction == 'receive') ...[
                                      OutlinedButton.icon(
                                        onPressed: () => _locatePath(context, t),
                                        icon: const Icon(Icons.folder_open_rounded, size: 17),
                                        label: const Text('Locate'),
                                      ),
                                      const SizedBox(width: 8),
                                    ],
                                    FilledButton.tonalIcon(
                                      onPressed: () => _openFile(context, t),
                                      icon: const Icon(Icons.open_in_new_rounded, size: 17),
                                      label: const Text('Open'),
                                    ),
                                  ] else if (t.direction == 'send') ...[
                                    if (t.status == TransferStatus.inProgress)
                                      TextButton.icon(
                                        onPressed: () => widget.transferService.pauseTransfer(t),
                                        icon: const Icon(Icons.pause_rounded, size: 18),
                                        label: const Text('Pause'),
                                      ),
                                    if (t.status == TransferStatus.paused || t.status == TransferStatus.failed)
                                      FilledButton.tonalIcon(
                                        onPressed: () => widget.transferService.resumeTransfer(t),
                                        icon: const Icon(Icons.play_arrow_rounded, size: 18),
                                        label: const Text('Resume'),
                                      ),
                                  ],
                                ],
                              ),
                            ],
                          ),
                        );
                      },
                    ),
            ),
          ],
        );
      },
    );
  }
}
