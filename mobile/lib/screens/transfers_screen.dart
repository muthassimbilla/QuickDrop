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
  String _mode = 'all'; // 'all', 'receive', 'send', 'active'
  String _catFilter = 'all';
  String _deviceFilter = 'all';
  String _query = '';
  final TextEditingController _searchCtrl = TextEditingController();

  static const _categories = [
    ('all', 'All'),
    ('photos', 'Photos'),
    ('videos', 'Videos'),
    ('audio', 'Audio'),
    ('documents', 'Documents'),
    ('programs', 'Programs'),
    ('archives', 'Archives'),
    ('folders', 'Folders'),
    ('other', 'Others'),
  ];

  @override
  void dispose() {
    _searchCtrl.dispose();
    super.dispose();
  }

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

  ({String cat, Color color, String badge}) _fileTypeMeta(TransferItem t) {
    if (t.isFolder) {
      return (cat: 'folders', color: const Color(0xFFD97706), badge: 'DIR');
    }
    final ext = t.fileName.contains('.') ? t.fileName.split('.').last.toLowerCase() : '';
    if (const {'jpg', 'jpeg', 'png', 'webp', 'gif', 'heic', 'bmp', 'svg'}.contains(ext)) {
      return (cat: 'photos', color: const Color(0xFF2563EB), badge: 'IMG');
    }
    if (const {'mp4', 'mkv', 'mov', 'avi', 'webm', '3gp', 'm4v'}.contains(ext)) {
      return (cat: 'videos', color: const Color(0xFF9333EA), badge: 'VID');
    }
    if (const {'mp3', 'wav', 'flac', 'm4a', 'ogg', 'aac'}.contains(ext)) {
      return (cat: 'audio', color: const Color(0xFFDB2777), badge: 'AUD');
    }
    if (ext == 'pdf') {
      return (cat: 'documents', color: const Color(0xFFEF4444), badge: 'PDF');
    }
    if (const {'zip', 'rar', '7z', 'tar', 'gz'}.contains(ext)) {
      return (cat: 'archives', color: const Color(0xFFB45309), badge: 'ZIP');
    }
    if (const {'exe', 'msi', 'msix', 'appx', 'bat', 'cmd', 'ps1', 'iso', 'dmg', 'deb', 'rpm', 'apk', 'xapk', 'apks', 'aab'}.contains(ext)) {
      return (cat: 'programs', color: const Color(0xFF059669), badge: ext.toUpperCase().substring(0, ext.length > 4 ? 4 : ext.length));
    }
    if (const {'doc', 'docx', 'xls', 'xlsx', 'ppt', 'pptx', 'txt', 'csv', 'md', 'rtf'}.contains(ext)) {
      return (cat: 'documents', color: const Color(0xFF4F46E5), badge: ext.toUpperCase().substring(0, ext.length > 4 ? 4 : ext.length));
    }
    return (cat: 'other', color: const Color(0xFF64748B), badge: ext.isEmpty ? 'FILE' : ext.toUpperCase().substring(0, ext.length > 4 ? 4 : ext.length));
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
        shape: RoundedRectangleBorder(borderRadius: BorderRadius.circular(18)),
        icon: Icon(Icons.folder_open_rounded, size: 32, color: Theme.of(ctx).colorScheme.primary),
        title: const Text('Saved File Location', textAlign: TextAlign.center, style: TextStyle(fontWeight: FontWeight.w700, fontSize: 16)),
        content: SelectableText(
          t.filePath,
          textAlign: TextAlign.center,
          style: const TextStyle(fontSize: 12.5, height: 1.4),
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
            icon: const Icon(Icons.copy_rounded, size: 16),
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
            icon: const Icon(Icons.open_in_new_rounded, size: 16),
            label: const Text('Open Folder'),
          ),
        ],
      ),
    );
  }

  Widget _modeChip(ColorScheme cs, String key, String label, int count, {bool live = false}) {
    final active = _mode == key;
    return Expanded(
      child: InkWell(
        borderRadius: BorderRadius.circular(8),
        onTap: () => setState(() => _mode = key),
        child: Container(
          height: 32,
          alignment: Alignment.center,
          decoration: BoxDecoration(
            color: active ? cs.primary : cs.surfaceContainerLow,
            borderRadius: BorderRadius.circular(8),
            border: Border.all(color: active ? cs.primary : cs.outlineVariant),
          ),
          child: Row(
            mainAxisAlignment: MainAxisAlignment.center,
            children: [
              Flexible(
                child: Text(
                  label,
                  overflow: TextOverflow.ellipsis,
                  style: TextStyle(
                    fontSize: 11.5,
                    fontWeight: FontWeight.w700,
                    color: active ? Colors.white : cs.onSurface,
                  ),
                ),
              ),
              const SizedBox(width: 4),
              Container(
                padding: const EdgeInsets.symmetric(horizontal: 5, vertical: 1),
                decoration: BoxDecoration(
                  color: active
                      ? Colors.white.withValues(alpha: 0.22)
                      : (live && count > 0 ? cs.secondary.withValues(alpha: 0.16) : cs.surfaceContainerHigh),
                  borderRadius: BorderRadius.circular(8),
                ),
                child: Text(
                  '$count',
                  style: TextStyle(
                    fontSize: 10.5,
                    fontWeight: FontWeight.w800,
                    color: active ? Colors.white : (live && count > 0 ? cs.secondary : cs.onSurfaceVariant),
                  ),
                ),
              ),
            ],
          ),
        ),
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
        final activeList = all.where((t) => t.status == TransferStatus.inProgress).toList();

        final catCounts = <String, int>{};
        for (final t in all) {
          final c = _fileTypeMeta(t).cat;
          catCounts[c] = (catCounts[c] ?? 0) + 1;
        }

        var items = switch (_mode) {
          'receive' => recvList,
          'send' => sentList,
          'active' => activeList,
          _ => all,
        };
        final deviceNames = <String, String>{};
        for (final t in all) {
          if (t.deviceId.isNotEmpty) {
            deviceNames[t.deviceId] = t.deviceName.isNotEmpty ? t.deviceName : t.deviceId;
          }
        }
        if (_deviceFilter != 'all' && !deviceNames.containsKey(_deviceFilter)) {
          _deviceFilter = 'all';
        }
        if (_deviceFilter != 'all') {
          items = items.where((t) => t.deviceId == _deviceFilter).toList();
        }
        if (_catFilter != 'all') {
          items = items.where((t) => _fileTypeMeta(t).cat == _catFilter).toList();
        }
        if (_query.isNotEmpty) {
          final q = _query.toLowerCase();
          items = items.where((t) =>
            t.fileName.toLowerCase().contains(q) || t.deviceName.toLowerCase().contains(q)
          ).toList();
        }

        return Column(
          children: [
            // Compact Search Bar + Clear History (mirrors PC IDM)
            Padding(
              padding: const EdgeInsets.fromLTRB(12, 8, 12, 6),
              child: Row(
                children: [
                  Expanded(
                    child: SizedBox(
                      height: 38,
                      child: TextField(
                  controller: _searchCtrl,
                  onChanged: (v) => setState(() => _query = v.trim()),
                  style: const TextStyle(fontSize: 13),
                  decoration: InputDecoration(
                    hintText: 'Search transfers by file or PC...',
                    hintStyle: TextStyle(fontSize: 12.5, color: cs.onSurfaceVariant),
                    prefixIcon: Icon(Icons.search_rounded, size: 18, color: cs.onSurfaceVariant),
                    suffixIcon: _query.isNotEmpty
                        ? IconButton(
                            icon: const Icon(Icons.close_rounded, size: 16),
                            onPressed: () {
                              _searchCtrl.clear();
                              setState(() => _query = '');
                            },
                          )
                        : null,
                    filled: true,
                    fillColor: cs.surfaceContainerLow,
                    contentPadding: const EdgeInsets.symmetric(vertical: 0, horizontal: 10),
                    border: OutlineInputBorder(
                      borderRadius: BorderRadius.circular(10),
                      borderSide: BorderSide(color: cs.outlineVariant),
                    ),
                    enabledBorder: OutlineInputBorder(
                      borderRadius: BorderRadius.circular(10),
                      borderSide: BorderSide(color: cs.outlineVariant),
                    ),
                  ),
                ),
              ),
                  ),
                  const SizedBox(width: 6),
                  SizedBox(
                    height: 38,
                    child: OutlinedButton(
                      onPressed: all.any((t) => t.status != TransferStatus.inProgress)
                          ? () => widget.transferService.clearHistory()
                          : null,
                      style: OutlinedButton.styleFrom(
                        padding: const EdgeInsets.symmetric(horizontal: 10),
                        shape: RoundedRectangleBorder(borderRadius: BorderRadius.circular(10)),
                      ),
                      child: const Icon(Icons.delete_sweep_rounded, size: 19),
                    ),
                  ),
                ],
              ),
            ),

            // 4-Way Compact Mode Bar (All / Received / Sent / Active)
            Padding(
              padding: const EdgeInsets.symmetric(horizontal: 12, vertical: 2),
              child: Row(
                children: [
                  _modeChip(cs, 'all', 'All', all.length),
                  const SizedBox(width: 6),
                  _modeChip(cs, 'receive', 'Recv', recvList.length),
                  const SizedBox(width: 6),
                  _modeChip(cs, 'send', 'Sent', sentList.length),
                  const SizedBox(width: 6),
                  _modeChip(cs, 'active', 'Live', activeList.length, live: true),
                ],
              ),
            ),

            // Category Strip with Live Counts (mirrors PC Left Tree)
            SizedBox(
              height: 38,
              child: ListView.separated(
                scrollDirection: Axis.horizontal,
                padding: const EdgeInsets.symmetric(horizontal: 12, vertical: 4),
                itemCount: _categories.length,
                separatorBuilder: (_, __) => const SizedBox(width: 6),
                itemBuilder: (context, i) {
                  final (key, label) = _categories[i];
                  final selected = _catFilter == key;
                  final cnt = key == 'all' ? all.length : (catCounts[key] ?? 0);
                  return InkWell(
                    borderRadius: BorderRadius.circular(16),
                    onTap: () => setState(() => _catFilter = key),
                    child: Container(
                      padding: const EdgeInsets.symmetric(horizontal: 10),
                      alignment: Alignment.center,
                      decoration: BoxDecoration(
                        color: selected ? cs.primary.withValues(alpha: 0.14) : cs.surfaceContainerLow,
                        borderRadius: BorderRadius.circular(16),
                        border: Border.all(color: selected ? cs.primary : cs.outlineVariant),
                      ),
                      child: Text(
                        cnt > 0 ? '$label ($cnt)' : label,
                        style: TextStyle(
                          fontSize: 11.5,
                          fontWeight: selected ? FontWeight.w700 : FontWeight.w500,
                          color: selected ? cs.primary : cs.onSurfaceVariant,
                        ),
                      ),
                    ),
                  );
                },
              ),
            ),

            // Per-Device Filter Strip (shown automatically when 2+ devices appear in transfers)
            if (deviceNames.length >= 2)
              SizedBox(
                height: 34,
                child: ListView(
                  scrollDirection: Axis.horizontal,
                  padding: const EdgeInsets.symmetric(horizontal: 12, vertical: 3),
                  children: [
                    Padding(
                      padding: const EdgeInsets.only(right: 6),
                      child: InkWell(
                        borderRadius: BorderRadius.circular(14),
                        onTap: () => setState(() => _deviceFilter = 'all'),
                        child: Container(
                          padding: const EdgeInsets.symmetric(horizontal: 10),
                          alignment: Alignment.center,
                          decoration: BoxDecoration(
                            color: _deviceFilter == 'all' ? cs.secondary.withValues(alpha: 0.16) : cs.surfaceContainerLow,
                            borderRadius: BorderRadius.circular(14),
                            border: Border.all(color: _deviceFilter == 'all' ? cs.secondary : cs.outlineVariant),
                          ),
                          child: Text(
                            'All Devices',
                            style: TextStyle(
                              fontSize: 11,
                              fontWeight: _deviceFilter == 'all' ? FontWeight.w700 : FontWeight.w500,
                              color: _deviceFilter == 'all' ? cs.secondary : cs.onSurfaceVariant,
                            ),
                          ),
                        ),
                      ),
                    ),
                    ...deviceNames.entries.map((e) {
                      final sel = _deviceFilter == e.key;
                      return Padding(
                        padding: const EdgeInsets.only(right: 6),
                        child: InkWell(
                          borderRadius: BorderRadius.circular(14),
                          onTap: () => setState(() => _deviceFilter = e.key),
                          child: Container(
                            padding: const EdgeInsets.symmetric(horizontal: 10),
                            alignment: Alignment.center,
                            decoration: BoxDecoration(
                              color: sel ? cs.secondary.withValues(alpha: 0.16) : cs.surfaceContainerLow,
                              borderRadius: BorderRadius.circular(14),
                              border: Border.all(color: sel ? cs.secondary : cs.outlineVariant),
                            ),
                            child: Text(
                              e.value,
                              style: TextStyle(
                                fontSize: 11,
                                fontWeight: sel ? FontWeight.w700 : FontWeight.w500,
                                color: sel ? cs.secondary : cs.onSurfaceVariant,
                              ),
                            ),
                          ),
                        ),
                      );
                    }),
                  ],
                ),
              ),

            // Dense IDM-Style Transfer List
            Expanded(
              child: items.isEmpty
                  ? Center(
                      child: Padding(
                        padding: const EdgeInsets.all(28),
                        child: Column(
                          mainAxisSize: MainAxisSize.min,
                          children: [
                            Icon(Icons.swap_vert_rounded, size: 38, color: cs.onSurfaceVariant),
                            const SizedBox(height: 10),
                            const Text('No Matching Transfers', style: TextStyle(fontSize: 15, fontWeight: FontWeight.w700)),
                            const SizedBox(height: 4),
                            Text(
                              'Files you send or receive over LAN will appear here in a compact list.',
                              textAlign: TextAlign.center,
                              style: TextStyle(color: cs.onSurfaceVariant, fontSize: 12.5),
                            ),
                          ],
                        ),
                      ),
                    )
                  : Container(
                      margin: const EdgeInsets.fromLTRB(12, 6, 12, 86),
                      decoration: BoxDecoration(
                        color: cs.surfaceContainerLow,
                        borderRadius: BorderRadius.circular(12),
                        border: Border.all(color: cs.outlineVariant),
                      ),
                      child: ClipRRect(
                        borderRadius: BorderRadius.circular(12),
                        child: ListView.separated(
                          padding: EdgeInsets.zero,
                          itemCount: items.length,
                          separatorBuilder: (_, __) => Divider(height: 1, thickness: 1, color: cs.outlineVariant.withValues(alpha: 0.6)),
                          itemBuilder: (context, i) {
                            final t = items[i];
                            final meta = _fileTypeMeta(t);
                            final isRecv = t.direction == 'receive';
                            final isDone = t.status == TransferStatus.completed;
                            final isProg = t.status == TransferStatus.inProgress;
                            final pct = (t.progress * 100).toStringAsFixed(0);
                            final statusText = isDone
                                ? 'Completed'
                                : (isProg
                                    ? '$pct%${t.speedBytesPerSec > 0 ? ' • ${_fmtSpeed(t.speedBytesPerSec)}' : ''}'
                                    : t.status.name.toUpperCase());

                            return InkWell(
                              onTap: isDone ? () => _openFile(context, t) : null,
                              child: Padding(
                                padding: const EdgeInsets.symmetric(horizontal: 10, vertical: 9),
                                child: Column(
                                  crossAxisAlignment: CrossAxisAlignment.start,
                                  children: [
                                    Row(
                                      children: [
                                        // Color-coded type badge (identical to PC)
                                        Container(
                                          width: 38,
                                          height: 24,
                                          alignment: Alignment.center,
                                          decoration: BoxDecoration(
                                            color: meta.color.withValues(alpha: 0.15),
                                            borderRadius: BorderRadius.circular(5),
                                          ),
                                          child: Text(
                                            meta.badge,
                                            style: TextStyle(fontSize: 9.5, fontWeight: FontWeight.w800, color: meta.color),
                                          ),
                                        ),
                                        const SizedBox(width: 7),
                                        Icon(
                                          isRecv ? Icons.arrow_downward_rounded : Icons.arrow_upward_rounded,
                                          size: 14,
                                          color: isRecv ? cs.secondary : cs.primary,
                                        ),
                                        const SizedBox(width: 5),
                                        Expanded(
                                          child: Column(
                                            crossAxisAlignment: CrossAxisAlignment.start,
                                            children: [
                                              Text(
                                                t.fileName,
                                                style: const TextStyle(fontWeight: FontWeight.w600, fontSize: 13),
                                                overflow: TextOverflow.ellipsis,
                                              ),
                                              const SizedBox(height: 2),
                                              Row(
                                                children: [
                                                  Flexible(
                                                    child: Text(
                                                      '${_fmtBytes(t.totalBytes)} • ${t.deviceName} • ',
                                                      style: TextStyle(fontSize: 11, color: cs.onSurfaceVariant),
                                                      overflow: TextOverflow.ellipsis,
                                                    ),
                                                  ),
                                                  Flexible(
                                                    child: Text(
                                                      statusText,
                                                      overflow: TextOverflow.ellipsis,
                                                      style: TextStyle(
                                                        fontSize: 11,
                                                        fontWeight: FontWeight.w700,
                                                        color: isDone
                                                            ? cs.secondary
                                                            : (t.status == TransferStatus.failed ? Colors.redAccent : cs.primary),
                                                      ),
                                                    ),
                                                  ),
                                                ],
                                              ),
                                            ],
                                          ),
                                        ),
                                        const SizedBox(width: 6),
                                        if (isDone) ...[
                                          if (isRecv)
                                            IconButton(
                                              tooltip: 'Locate Folder',
                                              visualDensity: VisualDensity.compact,
                                              icon: Icon(Icons.folder_open_rounded, size: 18, color: cs.onSurfaceVariant),
                                              onPressed: () => _locatePath(context, t),
                                            ),
                                          SizedBox(
                                            height: 26,
                                            child: FilledButton(
                                              onPressed: () => _openFile(context, t),
                                              style: FilledButton.styleFrom(
                                                padding: const EdgeInsets.symmetric(horizontal: 10),
                                                minimumSize: Size.zero,
                                                shape: RoundedRectangleBorder(borderRadius: BorderRadius.circular(6)),
                                              ),
                                              child: const Text('Open', style: TextStyle(fontSize: 11.5, fontWeight: FontWeight.w700)),
                                            ),
                                          ),
                                        ] else if (!isRecv) ...[
                                          if (isProg)
                                            IconButton(
                                              tooltip: 'Pause',
                                              visualDensity: VisualDensity.compact,
                                              icon: const Icon(Icons.pause_rounded, size: 19),
                                              onPressed: () => widget.transferService.pauseTransfer(t),
                                            ),
                                          if (t.status == TransferStatus.paused || t.status == TransferStatus.failed)
                                            IconButton(
                                              tooltip: 'Resume',
                                              visualDensity: VisualDensity.compact,
                                              icon: Icon(Icons.play_arrow_rounded, size: 19, color: cs.primary),
                                              onPressed: () => widget.transferService.resumeTransfer(t),
                                            ),
                                          if (isProg || t.status == TransferStatus.paused || t.status == TransferStatus.queued)
                                            IconButton(
                                              tooltip: 'Cancel',
                                              visualDensity: VisualDensity.compact,
                                              icon: const Icon(Icons.close_rounded, size: 18, color: Colors.redAccent),
                                              onPressed: () => widget.transferService.cancelTransfer(t),
                                            ),
                                        ],
                                      ],
                                    ),
                                    if (isProg) ...[
                                      const SizedBox(height: 6),
                                      ClipRRect(
                                        borderRadius: BorderRadius.circular(4),
                                        child: LinearProgressIndicator(
                                          value: t.progress.clamp(0.0, 1.0),
                                          minHeight: 5,
                                        ),
                                      ),
                                    ],
                                    if (t.errorMessage != null) ...[
                                      const SizedBox(height: 4),
                                      Text(t.errorMessage!, style: const TextStyle(color: Colors.redAccent, fontSize: 11)),
                                    ],
                                  ],
                                ),
                              ),
                            );
                          },
                        ),
                      ),
                    ),
            ),
          ],
        );
      },
    );
  }
}
