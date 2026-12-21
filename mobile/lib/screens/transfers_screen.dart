import 'package:flutter/material.dart';
import '../models/models.dart';
import '../services/transfer_service.dart';

class TransfersScreen extends StatelessWidget {
  final TransferService transferService;
  const TransfersScreen({super.key, required this.transferService});

  String _fmtBytes(int bytes) {
    if (bytes < 1024) return '$bytes B';
    if (bytes < 1024 * 1024) return '${(bytes / 1024).toStringAsFixed(1)} KB';
    if (bytes < 1024 * 1024 * 1024) return '${(bytes / (1024 * 1024)).toStringAsFixed(1)} MB';
    return '${(bytes / (1024 * 1024 * 1024)).toStringAsFixed(2)} GB';
  }

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    return AnimatedBuilder(
      animation: transferService,
      builder: (context, _) {
        final items = transferService.queue;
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
                      color: cs.primaryContainer.withValues(alpha: 0.5),
                      shape: BoxShape.circle,
                    ),
                    child: Icon(Icons.swap_vert_rounded, size: 44, color: cs.primary),
                  ),
                  const SizedBox(height: 16),
                  const Text(
                    'No Transfers Yet',
                    style: TextStyle(fontSize: 18, fontWeight: FontWeight.w700),
                  ),
                  const SizedBox(height: 8),
                  Text(
                    'Send or receive files, folders, photos, or videos to view live speed and progress here.',
                    textAlign: TextAlign.center,
                    style: TextStyle(color: cs.onSurfaceVariant, fontSize: 13.5, height: 1.4),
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
            final t = items[i];
            final pct = (t.progress * 100).toStringAsFixed(0);
            final dirBadge = t.direction == 'receive' ? 'RECV' : 'SEND';
            final speed = t.speedBytesPerSec > 0
                ? '${(t.speedBytesPerSec / (1024 * 1024)).toStringAsFixed(1)} MB/s • ETA ${t.etaText}'
                : t.status.name.toUpperCase();

            return Container(
              decoration: BoxDecoration(
                color: cs.surfaceContainerLow,
                borderRadius: BorderRadius.circular(16),
                border: Border.all(color: cs.outlineVariant.withValues(alpha: 0.6)),
              ),
              padding: const EdgeInsets.all(14),
              child: Column(
                crossAxisAlignment: CrossAxisAlignment.start,
                children: [
                  Row(
                    children: [
                      Icon(t.isFolder ? Icons.folder_rounded : Icons.insert_drive_file_rounded, size: 20, color: cs.primary),
                      const SizedBox(width: 8),
                      Expanded(
                        child: Text(
                          '[$dirBadge] ${t.fileName}',
                          style: const TextStyle(fontWeight: FontWeight.w600),
                          overflow: TextOverflow.ellipsis,
                        ),
                      ),
                      Text('$pct%', style: TextStyle(fontWeight: FontWeight.bold, color: cs.primary)),
                    ],
                  ),
                  const SizedBox(height: 10),
                  ClipRRect(
                    borderRadius: BorderRadius.circular(6),
                    child: LinearProgressIndicator(value: t.progress, minHeight: 6),
                  ),
                  const SizedBox(height: 8),
                  Row(
                    mainAxisAlignment: MainAxisAlignment.spaceBetween,
                    children: [
                      Text('${_fmtBytes(t.sentBytes)} / ${_fmtBytes(t.totalBytes)}', style: TextStyle(fontSize: 12, color: cs.onSurfaceVariant)),
                      Text(speed, style: TextStyle(fontSize: 12, color: cs.onSurfaceVariant)),
                    ],
                  ),
                  if (t.errorMessage != null) ...[
                    const SizedBox(height: 6),
                    Text(t.errorMessage!, style: const TextStyle(color: Colors.redAccent, fontSize: 12)),
                  ],
                  if (t.direction == 'send') ...[
                    const SizedBox(height: 8),
                    Row(
                      mainAxisAlignment: MainAxisAlignment.end,
                      children: [
                        if (t.status == TransferStatus.inProgress)
                          TextButton.icon(
                            onPressed: () => transferService.pauseTransfer(t),
                            icon: const Icon(Icons.pause, size: 18),
                            label: const Text('Pause'),
                          ),
                        if (t.status == TransferStatus.paused || t.status == TransferStatus.failed)
                          FilledButton.tonalIcon(
                            onPressed: () => transferService.resumeTransfer(t),
                            icon: const Icon(Icons.play_arrow, size: 18),
                            label: const Text('Resume'),
                          ),
                      ],
                    ),
                  ],
                ],
              ),
            );
          },
        );
      },
    );
  }
}
