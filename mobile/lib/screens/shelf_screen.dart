import 'dart:async';
import 'dart:convert';
import 'dart:io';
import 'package:flutter/foundation.dart';
import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:path/path.dart' as p;
import '../models/models.dart';
import '../services/device_store.dart';
import '../services/native_bridge.dart';
import '../services/transfer_service.dart';
import '../widgets/app_dialog.dart';

class _ScannedEntry {
  final String path;
  final int size;
  final bool isDir;
  final int modifiedMs;
  final int mediaId;
  const _ScannedEntry(this.path, this.size, this.isDir, this.modifiedMs, {this.mediaId = 0});
}

class _ThumbReq {
  final String path;
  final bool isVideo;
  final int mediaId;
  final void Function(Uint8List?) onDone;
  bool cancelled = false;
  _ThumbReq(this.path, this.isVideo, this.mediaId, this.onDone);
}

/// Strict 2-in-flight LIFO thumbnail loader with 56-entry LRU cache & off-screen cancellation.
/// Prevents MethodChannel floods, UI rebuild storms, and Android OOM crashes while scrolling fast.
class _ThumbQueue {
  final Map<String, Uint8List?> cache = {};
  final List<_ThumbReq> _pending = [];
  int _inFlight = 0;
  static const int _maxConcurrent = 2;
  static const int _maxCache = 56;

  void put(String path, Uint8List? bytes) {
    if (cache.length >= _maxCache && !cache.containsKey(path)) {
      cache.remove(cache.keys.first);
    }
    cache[path] = bytes;
  }

  _ThumbReq enqueue(String path, {required bool isVideo, required int mediaId, required void Function(Uint8List?) onDone}) {
    final req = _ThumbReq(path, isVideo, mediaId, onDone);
    _pending.add(req);
    _pump();
    return req;
  }

  void cancel(_ThumbReq? req) {
    if (req == null) return;
    req.cancelled = true;
    _pending.remove(req);
  }

  void clearPending() {
    for (final r in _pending) {
      r.cancelled = true;
    }
    _pending.clear();
  }

  void _pump() {
    while (_inFlight < _maxConcurrent && _pending.isNotEmpty) {
      final req = _pending.removeLast(); // LIFO: prioritize currently visible tiles!
      if (req.cancelled) continue;
      if (cache.containsKey(req.path)) {
        req.onDone(cache[req.path]);
        continue;
      }
      _inFlight++;
      NativeBridge.getMicroThumbnail(req.path, isVideo: req.isVideo, mediaId: req.mediaId).then((bytes) {
        _inFlight--;
        put(req.path, bytes);
        if (!req.cancelled) {
          req.onDone(bytes);
        }
        _pump();
      }).catchError((_) {
        _inFlight--;
        put(req.path, null);
        if (!req.cancelled) {
          req.onDone(null);
        }
        _pump();
      });
    }
  }
}

class _AsyncThumbTile extends StatefulWidget {
  final String path;
  final int mediaId;
  final bool isVideo;
  final _ThumbQueue queue;
  final Widget placeholder;

  const _AsyncThumbTile({
    super.key,
    required this.path,
    required this.mediaId,
    required this.isVideo,
    required this.queue,
    required this.placeholder,
  });

  @override
  State<_AsyncThumbTile> createState() => _AsyncThumbTileState();
}

class _AsyncThumbTileState extends State<_AsyncThumbTile> {
  Uint8List? _bytes;
  bool _loaded = false;
  Timer? _debounce;
  _ThumbReq? _req;

  @override
  void initState() {
    super.initState();
    _kickoff();
  }

  @override
  void didUpdateWidget(covariant _AsyncThumbTile oldWidget) {
    super.didUpdateWidget(oldWidget);
    if (oldWidget.path != widget.path) {
      _cancelPending();
      _bytes = null;
      _loaded = false;
      _kickoff();
    }
  }

  void _cancelPending() {
    _debounce?.cancel();
    _debounce = null;
    widget.queue.cancel(_req);
    _req = null;
  }

  void _kickoff() {
    if (widget.queue.cache.containsKey(widget.path)) {
      _bytes = widget.queue.cache[widget.path];
      _loaded = true;
      return;
    }
    // 55ms visibility debounce: fast fling-scrolling skips off-screen tiles completely (0 wasted calls!)
    _debounce = Timer(const Duration(milliseconds: 55), () {
      if (!mounted) return;
      _req = widget.queue.enqueue(
        widget.path,
        isVideo: widget.isVideo,
        mediaId: widget.mediaId,
        onDone: (b) {
          _req = null;
          if (!mounted) return;
          setState(() {
            _bytes = b;
            _loaded = true;
          });
        },
      );
    });
  }

  @override
  void dispose() {
    _cancelPending();
    super.dispose();
  }

  @override
  Widget build(BuildContext context) {
    if (_bytes != null && _bytes!.isNotEmpty) {
      return Image.memory(
        _bytes!,
        fit: BoxFit.cover,
        gaplessPlayback: true,
        filterQuality: FilterQuality.medium,
      );
    }
    if (_loaded && !widget.isVideo) {
      return Image.file(
        File(widget.path),
        fit: BoxFit.cover,
        cacheWidth: 320,
        gaplessPlayback: true,
        filterQuality: FilterQuality.medium,
        errorBuilder: (_, __, ___) => widget.placeholder,
      );
    }
    return widget.placeholder;
  }
}

List<_ScannedEntry> _scanMediaIsolate(Map<String, dynamic> args) {
  final exts = (args['exts'] as List).cast<String>().toSet();
  final roots = (args['roots'] as List).cast<String>();
  final seen = <String>{};
  final found = <_ScannedEntry>[];
  for (final root in roots) {
    final dir = Directory(root);
    try {
      if (!dir.existsSync()) continue;
      for (final entity in dir.listSync(recursive: true, followLinks: false)) {
        if (entity is! File) continue;
        final base = p.basename(entity.path);
        if (base.startsWith('.')) continue;
        final ext = p.extension(base).toLowerCase();
        if (!exts.contains(ext)) continue;
        if (!seen.add(entity.path)) continue;
        try {
          final st = entity.statSync();
          if (st.size <= 0) continue;
          found.add(_ScannedEntry(entity.path, st.size, false, st.modified.millisecondsSinceEpoch));
        } catch (_) {}
        if (found.length >= 240) break;
      }
    } catch (_) {}
    if (found.length >= 240) break;
  }
  found.sort((a, b) => b.modifiedMs.compareTo(a.modifiedMs));
  return found.take(150).toList();
}

List<_ScannedEntry> _listDirIsolate(String dirPath) {
  final entries = <_ScannedEntry>[];
  try {
    final dir = Directory(dirPath);
    if (dir.existsSync()) {
      for (final e in dir.listSync(recursive: false, followLinks: false)) {
        final name = p.basename(e.path);
        if (name.startsWith('.')) continue;
        final isDir = e is Directory;
        int sz = 0;
        if (!isDir) {
          try {
            sz = e.statSync().size;
          } catch (_) {}
        }
        entries.add(_ScannedEntry(e.path, sz, isDir, 0));
      }
      entries.sort((a, b) {
        if (a.isDir != b.isDir) return a.isDir ? -1 : 1;
        return p.basename(a.path).toLowerCase().compareTo(p.basename(b.path).toLowerCase());
      });
    }
  } catch (_) {}
  return entries;
}

class ShelfScreen extends StatefulWidget {
  final DeviceStore store;
  final TransferService transferService;
  final VoidCallback onOpenTransfers;

  const ShelfScreen({
    super.key,
    required this.store,
    required this.transferService,
    required this.onOpenTransfers,
  });

  @override
  State<ShelfScreen> createState() => _ShelfScreenState();
}

class _ShelfScreenState extends State<ShelfScreen> {
  static const _rootStorage = '/storage/emulated/0';
  static const _imgExts = {'.jpg', '.jpeg', '.png', '.webp', '.gif', '.bmp', '.heic'};
  static const _vidExts = {'.mp4', '.mkv', '.mov', '.webm', '.3gp', '.avi', '.m4v'};

  int _category = 0; // 0: Photos, 1: Videos, 2: Files
  bool _loading = true;
  List<_ScannedEntry> _photos = [];
  List<_ScannedEntry> _videos = [];
  String _currentDir = _rootStorage;
  List<_ScannedEntry> _dirEntries = [];

  final _ThumbQueue _thumbQueue = _ThumbQueue();

  String _selectedTargetId = '';
  bool _isDragging = false;
  String? _hoveredEdge;
  bool _multiSelect = false;
  final Set<String> _selectedPaths = {};

  String? _statusPillText;
  bool _statusPillError = false;
  Timer? _statusTimer;
  int _hoverSeq = 0;

  @override
  void initState() {
    super.initState();
    _loadCurrentCategory();
  }

  @override
  void dispose() {
    _statusTimer?.cancel();
    _thumbQueue.clearPending();
    super.dispose();
  }

  void _showStatusPill(String text, {bool error = false}) {
    _statusTimer?.cancel();
    if (!mounted) return;
    setState(() {
      _statusPillText = text;
      _statusPillError = error;
    });
    _statusTimer = Timer(const Duration(milliseconds: 2400), () {
      if (mounted) {
        setState(() => _statusPillText = null);
      }
    });
  }

  List<SavedDevice> get _onlineDevices =>
      widget.store.devices.where((d) => d.isOnline).toList();

  SavedDevice? get _resolvedTarget {
    final online = _onlineDevices;
    if (online.isEmpty) return null;
    if (_selectedTargetId == '__ALL__') return null;
    if (_selectedTargetId.isNotEmpty) {
      for (final d in online) {
        if (d.id == _selectedTargetId) return d;
      }
    }
    return online.first;
  }

  List<SavedDevice> get _activeTargets {
    final online = _onlineDevices;
    if (online.isEmpty) return const [];
    if (_selectedTargetId == '__ALL__' && online.length > 1) return online;
    return [_resolvedTarget ?? online.first];
  }

  String get _targetLabel {
    final online = _onlineDevices;
    if (online.isEmpty) return 'No Device Online';
    if (_selectedTargetId == '__ALL__' && online.length > 1) {
      return 'All Online (${online.length})';
    }
    return _resolvedTarget?.name ?? online.first.name;
  }

  Future<void> _loadCurrentCategory() async {
    if (!mounted) return;
    setState(() => _loading = true);
    if (_category == 0) {
      final nativeRows = await NativeBridge.queryGalleryMedia(isVideo: false, limit: 180);
      List<_ScannedEntry> items;
      if (nativeRows.isNotEmpty) {
        items = nativeRows
            .map((m) => _ScannedEntry(
                  (m['path'] ?? '').toString(),
                  (m['size'] as num?)?.toInt() ?? 0,
                  false,
                  (m['modifiedMs'] as num?)?.toInt() ?? 0,
                  mediaId: (m['id'] as num?)?.toInt() ?? 0,
                ))
            .where((e) => e.path.isNotEmpty)
            .toList();
      } else {
        items = await compute(_scanMediaIsolate, {
          'exts': _imgExts.toList(),
          'roots': [
            '$_rootStorage/DCIM/Camera',
            '$_rootStorage/DCIM/Screenshots',
            '$_rootStorage/Pictures',
            '$_rootStorage/Download',
            '$_rootStorage/WhatsApp/Media/WhatsApp Images',
            '$_rootStorage/Android/media/com.whatsapp/WhatsApp/Media/WhatsApp Images',
            '$_rootStorage/DCIM',
          ],
        });
      }
      if (mounted) {
        setState(() {
          _photos = items;
          _loading = false;
        });
      }
    } else if (_category == 1) {
      final nativeRows = await NativeBridge.queryGalleryMedia(isVideo: true, limit: 120);
      List<_ScannedEntry> items;
      if (nativeRows.isNotEmpty) {
        items = nativeRows
            .map((m) => _ScannedEntry(
                  (m['path'] ?? '').toString(),
                  (m['size'] as num?)?.toInt() ?? 0,
                  false,
                  (m['modifiedMs'] as num?)?.toInt() ?? 0,
                  mediaId: (m['id'] as num?)?.toInt() ?? 0,
                ))
            .where((e) => e.path.isNotEmpty)
            .toList();
      } else {
        items = await compute(_scanMediaIsolate, {
          'exts': _vidExts.toList(),
          'roots': [
            '$_rootStorage/DCIM/Camera',
            '$_rootStorage/Movies',
            '$_rootStorage/Download',
            '$_rootStorage/WhatsApp/Media/WhatsApp Video',
            '$_rootStorage/Android/media/com.whatsapp/WhatsApp/Media/WhatsApp Video',
            '$_rootStorage/DCIM',
          ],
        });
      }
      if (mounted) {
        setState(() {
          _videos = items;
          _loading = false;
        });
      }
    } else {
      await _loadDirectory(_currentDir);
    }
  }

  Future<void> _loadDirectory(String dirPath) async {
    if (!mounted) return;
    setState(() => _loading = true);
    final entries = await compute(_listDirIsolate, dirPath);
    if (mounted) {
      setState(() {
        _currentDir = dirPath;
        _dirEntries = entries;
        _loading = false;
      });
    }
  }

  int _mediaIdForPath(String path) {
    for (final e in _photos) {
      if (e.path == path) return e.mediaId;
    }
    for (final e in _videos) {
      if (e.path == path) return e.mediaId;
    }
    return 0;
  }

  // Thumbnails are now loaded per-tile via _AsyncThumbTile + _ThumbQueue (zero parent setState!)

  Future<void> _notifyEdgeHover(String state, List<FileSystemEntity>? entities) async {
    final targets = _activeTargets;
    if (targets.isEmpty) return;
    final seq = ++_hoverSeq;

    if (state == 'cancel') {
      for (final dev in targets) {
        unawaited(widget.transferService.sendEdgeHover(dev, state: 'cancel'));
      }
      return;
    }

    String fileName = '';
    bool isImage = false;
    bool isVideo = false;
    String thumbB64 = '';
    int count = entities?.length ?? 1;

    String? firstPath;
    if (entities != null && entities.isNotEmpty) {
      final first = entities.first;
      fileName = p.basename(first.path);
      if (first is File) {
        firstPath = first.path;
        final ext = p.extension(first.path).toLowerCase();
        isImage = _imgExts.contains(ext);
        isVideo = _vidExts.contains(ext);
        final cached = _thumbQueue.cache[first.path];
        if (cached != null && cached.isNotEmpty) {
          thumbB64 = base64Encode(cached);
        }
      }
    }

    final displayName = count > 1 ? '$fileName (+${count - 1})' : fileName;
    // 1. Fire IMMEDIATELY (0ms) with cached 384px thumb so PC center preview pops up instantly!
    for (final dev in targets) {
      unawaited(widget.transferService.sendEdgeHover(
        dev,
        state: state,
        fileName: displayName,
        isImage: isImage,
        isVideo: isVideo,
        thumbB64: thumbB64,
      ));
    }

    // 2. Upgrade live PC preview to crisp 720px HD thumbnail!
    if (firstPath != null && (state == 'hover' || state == 'dropping') && (isImage || isVideo)) {
      final mid = _mediaIdForPath(firstPath);
      final hdThumb = await NativeBridge.getMicroThumbnail(firstPath, isVideo: isVideo, mediaId: mid, hd: true);
      if (state == 'hover' && seq != _hoverSeq) return;
      if (hdThumb != null && hdThumb.isNotEmpty) {
        final b64 = base64Encode(hdThumb);
        for (final dev in targets) {
          unawaited(widget.transferService.sendEdgeHover(
            dev,
            state: state,
            fileName: displayName,
            isImage: isImage,
            isVideo: isVideo,
            thumbB64: b64,
          ));
        }
      }
    }
  }

  Future<void> _sendEntities(List<FileSystemEntity> entities) async {
    final targets = _activeTargets;
    if (targets.isEmpty) {
      HapticFeedback.vibrate();
      _showStatusPill('No device online. Connect PC or phone first.', error: true);
      return;
    }

    int totalFilesSent = 0;
    for (final dev in targets) {
      final standaloneFiles = <File>[];
      for (final entity in entities) {
        if (entity is File) {
          if (await entity.exists()) {
            standaloneFiles.add(entity);
          }
        } else if (entity is Directory) {
          final dirFiles = <File>[];
          try {
            await for (final sub in entity.list(recursive: true, followLinks: false)) {
              if (sub is File) {
                final b = p.basename(sub.path);
                if (!b.startsWith('.')) dirFiles.add(sub);
              }
            }
          } catch (_) {}
          if (dirFiles.isNotEmpty) {
            await widget.transferService.enqueueFiles(
              dev,
              dirFiles,
              rootFolderPath: entity.path,
            );
            totalFilesSent += dirFiles.length;
          }
        }
      }
      if (standaloneFiles.isNotEmpty) {
        await widget.transferService.enqueueFiles(dev, standaloneFiles);
        totalFilesSent += standaloneFiles.length;
      }
    }

    if (totalFilesSent == 0) {
      _showStatusPill('Selected folder is empty.', error: true);
      return;
    }

    HapticFeedback.heavyImpact();
    if (_multiSelect) {
      setState(() {
        _multiSelect = false;
        _selectedPaths.clear();
      });
    }
    final targetName = targets.length > 1 ? '${targets.length} devices' : targets.first.name;
    _showStatusPill('Sent $totalFilesSent item(s) to $targetName');
  }

  List<FileSystemEntity> _dragPayloadFor(FileSystemEntity primary) {
    if (_multiSelect && _selectedPaths.contains(primary.path)) {
      final list = <FileSystemEntity>[];
      for (final path in _selectedPaths) {
        if (FileSystemEntity.isDirectorySync(path)) {
          list.add(Directory(path));
        } else {
          list.add(File(path));
        }
      }
      if (list.isNotEmpty) return list;
    }
    return [primary];
  }

  void _cycleTargetDevice() {
    final online = _onlineDevices;
    if (online.isEmpty) {
      widget.transferService.refreshOnlineStatuses();
      _showStatusPill('Scanning LAN for online devices...');
      return;
    }
    HapticFeedback.selectionClick();
    if (online.length == 1) {
      setState(() => _selectedTargetId = online.first.id);
      return;
    }
    final ids = [...online.map((d) => d.id), '__ALL__'];
    final cur = _selectedTargetId.isEmpty ? online.first.id : _selectedTargetId;
    final idx = ids.indexOf(cur);
    final next = ids[(idx + 1) % ids.length];
    setState(() => _selectedTargetId = next);
  }

  void _cycleEdgeSide() {
    HapticFeedback.selectionClick();
    final cur = widget.store.settings.edgeShareSide;
    final next = cur == 'both'
        ? 'right'
        : cur == 'right'
            ? 'left'
            : 'both';
    widget.store.settings.edgeShareSide = next;
    widget.store.saveSettings();
    setState(() {});
  }

  String _edgeSideLabel(String side) {
    switch (side) {
      case 'left':
        return 'Left Edge';
      case 'right':
        return 'Right Edge';
      default:
        return 'Both Edges';
    }
  }

  String _fmtSize(int bytes) {
    if (bytes < 1024) return '$bytes B';
    if (bytes < 1024 * 1024) return '${(bytes / 1024).toStringAsFixed(0)} KB';
    if (bytes < 1024 * 1024 * 1024) {
      return '${(bytes / (1024 * 1024)).toStringAsFixed(1)} MB';
    }
    return '${(bytes / (1024 * 1024 * 1024)).toStringAsFixed(2)} GB';
  }

  IconData _iconForFile(String path) {
    final ext = p.extension(path).toLowerCase();
    if (_imgExts.contains(ext)) return Icons.image_rounded;
    if (_vidExts.contains(ext)) return Icons.movie_rounded;
    if (ext == '.pdf') return Icons.picture_as_pdf_rounded;
    if (ext == '.apk') return Icons.android_rounded;
    if (ext == '.zip' || ext == '.rar' || ext == '.7z') return Icons.folder_zip_rounded;
    if (ext == '.mp3' || ext == '.wav' || ext == '.m4a' || ext == '.flac') return Icons.audio_file_rounded;
    return Icons.insert_drive_file_rounded;
  }

  Widget _buildEdgePortal(ColorScheme cs, {required bool isLeft}) {
    final side = widget.store.settings.edgeShareSide;
    if (isLeft && side == 'right') return const SizedBox.shrink();
    if (!isLeft && side == 'left') return const SizedBox.shrink();

    final edgeKey = isLeft ? 'left' : 'right';
    final hovered = _hoveredEdge == edgeKey;

    return Positioned(
      left: isLeft ? 0 : null,
      right: isLeft ? null : 0,
      top: 110,
      bottom: 130,
      width: _isDragging ? (hovered ? 56 : 34) : 10,
      child: DragTarget<List<FileSystemEntity>>(
        onWillAcceptWithDetails: (details) {
          if (_hoveredEdge != edgeKey) {
            HapticFeedback.heavyImpact();
            setState(() => _hoveredEdge = edgeKey);
            unawaited(_notifyEdgeHover('hover', details.data));
          }
          return true;
        },
        onLeave: (_) {
          if (_hoveredEdge == edgeKey) {
            setState(() => _hoveredEdge = null);
            unawaited(_notifyEdgeHover('cancel', null));
          }
        },
        onAcceptWithDetails: (details) {
          setState(() {
            _isDragging = false;
            _hoveredEdge = null;
          });
          unawaited(_notifyEdgeHover('dropping', details.data));
          _sendEntities(details.data);
        },
        builder: (context, candidateData, rejectedData) {
          final active = hovered || candidateData.isNotEmpty;
          return IgnorePointer(
            ignoring: !_isDragging,
            child: AnimatedContainer(
              duration: const Duration(milliseconds: 150),
              curve: Curves.easeOutCubic,
              alignment: isLeft ? Alignment.centerLeft : Alignment.centerRight,
              child: AnimatedContainer(
                duration: const Duration(milliseconds: 150),
                curve: Curves.easeOutCubic,
                width: !_isDragging ? 3 : (active ? 42 : 12),
                height: !_isDragging ? 46 : (active ? 108 : 86),
                decoration: BoxDecoration(
                  color: cs.primary.withValues(alpha: !_isDragging ? 0.5 : (active ? 1.0 : 0.85)),
                  borderRadius: isLeft
                      ? BorderRadius.horizontal(right: Radius.circular(active ? 18 : 6))
                      : BorderRadius.horizontal(left: Radius.circular(active ? 18 : 6)),
                  boxShadow: _isDragging
                      ? [
                          BoxShadow(
                            color: cs.primary.withValues(alpha: active ? 0.5 : 0.28),
                            blurRadius: active ? 18 : 8,
                            spreadRadius: active ? 1 : 0,
                          ),
                        ]
                      : null,
                ),
                child: active
                    ? Center(
                        child: Icon(
                          isLeft ? Icons.west_rounded : Icons.east_rounded,
                          color: Colors.white,
                          size: 20,
                        ),
                      )
                    : null,
              ),
            ),
          );
        },
      ),
    );
  }

  Widget _buildDragFeedback(FileSystemEntity entity, int count) {
    final ext = p.extension(entity.path).toLowerCase();
    final isImg = entity is File && _imgExts.contains(ext);
    final isVid = entity is File && _vidExts.contains(ext);
    final isDir = entity is Directory;
    final vidThumb = isVid ? _thumbQueue.cache[entity.path] : null;
    final primaryColor = Theme.of(context).colorScheme.primary;

    return Material(
      color: Colors.transparent,
      child: Transform.scale(
        scale: 1.05,
        child: Container(
          width: 104,
          height: 104,
          decoration: BoxDecoration(
            color: const Color(0xFF1C1C1E),
            borderRadius: BorderRadius.circular(18),
            border: Border.all(color: primaryColor, width: 2.2),
            boxShadow: [
              BoxShadow(
                color: Colors.black.withValues(alpha: 0.38),
                blurRadius: 18,
                offset: const Offset(0, 8),
              ),
            ],
          ),
          clipBehavior: Clip.antiAlias,
          child: Stack(
            fit: StackFit.expand,
            children: [
              if (isImg)
                Image.file(entity, fit: BoxFit.cover, cacheWidth: 160)
              else if (vidThumb != null)
                Image.memory(vidThumb, fit: BoxFit.cover)
              else
                Column(
                  mainAxisAlignment: MainAxisAlignment.center,
                  children: [
                    Icon(
                      isDir ? Icons.folder_rounded : _iconForFile(entity.path),
                      color: isDir ? primaryColor : Colors.white,
                      size: 34,
                    ),
                    const SizedBox(height: 5),
                    Padding(
                      padding: const EdgeInsets.symmetric(horizontal: 6),
                      child: Text(
                        p.basename(entity.path),
                        maxLines: 1,
                        overflow: TextOverflow.ellipsis,
                        style: const TextStyle(color: Colors.white, fontSize: 10, fontWeight: FontWeight.w700),
                      ),
                    ),
                  ],
                ),
              if (isVid)
                Center(
                  child: Container(
                    padding: const EdgeInsets.all(6),
                    decoration: BoxDecoration(
                      color: Colors.black.withValues(alpha: 0.55),
                      shape: BoxShape.circle,
                    ),
                    child: const Icon(Icons.play_arrow_rounded, color: Colors.white, size: 22),
                  ),
                ),
              if (count > 1)
                Positioned(
                  top: 6,
                  right: 6,
                  child: Container(
                    padding: const EdgeInsets.symmetric(horizontal: 7, vertical: 2),
                    decoration: BoxDecoration(
                      color: primaryColor,
                      borderRadius: BorderRadius.circular(99),
                    ),
                    child: Text(
                      '$count',
                      style: const TextStyle(color: Colors.white, fontSize: 11, fontWeight: FontWeight.w800),
                    ),
                  ),
                ),
            ],
          ),
        ),
      ),
    );
  }

  Widget _wrapDraggable(FileSystemEntity entity, Widget child) {
    final payload = _dragPayloadFor(entity);
    return LongPressDraggable<List<FileSystemEntity>>(
      data: payload,
      delay: const Duration(milliseconds: 170),
      hapticFeedbackOnStart: true,
      feedback: _buildDragFeedback(entity, payload.length),
      childWhenDragging: Opacity(opacity: 0.35, child: child),
      onDragStarted: () {
        HapticFeedback.mediumImpact();
        setState(() => _isDragging = true);
      },
      onDragEnd: (_) {
        if (mounted) {
          setState(() {
            _isDragging = false;
            _hoveredEdge = null;
          });
        }
      },
      onDraggableCanceled: (_, __) {
        unawaited(_notifyEdgeHover('cancel', null));
        if (mounted) {
          setState(() {
            _isDragging = false;
            _hoveredEdge = null;
          });
        }
      },
      child: child,
    );
  }

  Widget _buildPhotosGrid(ColorScheme cs) {
    if (_photos.isEmpty) {
      return _emptyState(cs, Icons.photo_library_outlined, 'No Photos Found', 'Grant storage access or capture a photo to see it here.');
    }
    return GridView.builder(
      padding: const EdgeInsets.fromLTRB(14, 4, 14, 108),
      cacheExtent: 120,
      addAutomaticKeepAlives: false,
      addRepaintBoundaries: true,
      gridDelegate: const SliverGridDelegateWithFixedCrossAxisCount(
        crossAxisCount: 3,
        crossAxisSpacing: 8,
        mainAxisSpacing: 8,
      ),
      itemCount: _photos.length,
      itemBuilder: (context, idx) {
        final item = _photos[idx];
        final file = File(item.path);
        final selected = _selectedPaths.contains(item.path);
        final tile = RepaintBoundary(
          child: GestureDetector(
            onTap: () {
              if (_multiSelect) {
                setState(() {
                  if (selected) {
                    _selectedPaths.remove(item.path);
                  } else {
                    _selectedPaths.add(item.path);
                  }
                });
              } else {
                _showQuickSendConfirm(file);
              }
            },
            child: Container(
              decoration: BoxDecoration(
                borderRadius: BorderRadius.circular(14),
                border: Border.all(
                  color: selected ? cs.primary : cs.outlineVariant.withValues(alpha: 0.45),
                  width: selected ? 2.4 : 1,
                ),
              ),
              clipBehavior: Clip.antiAlias,
              child: Stack(
                fit: StackFit.expand,
                children: [
                  _AsyncThumbTile(
                    key: ValueKey('p_${item.path}'),
                    path: item.path,
                    mediaId: item.mediaId,
                    isVideo: false,
                    queue: _thumbQueue,
                    placeholder: Container(
                      color: cs.surfaceContainerHigh,
                      child: Icon(Icons.photo_rounded, color: cs.onSurfaceVariant.withValues(alpha: 0.35), size: 22),
                    ),
                  ),
                  if (_multiSelect)
                    Positioned(
                      top: 6,
                      right: 6,
                      child: Container(
                        width: 22,
                        height: 22,
                        decoration: BoxDecoration(
                          color: selected ? cs.primary : Colors.black.withValues(alpha: 0.45),
                          shape: BoxShape.circle,
                          border: Border.all(color: Colors.white, width: 1.5),
                        ),
                        child: selected ? const Icon(Icons.check_rounded, size: 14, color: Colors.white) : null,
                      ),
                    ),
                ],
              ),
            ),
          ),
        );
        return _wrapDraggable(file, tile);
      },
    );
  }

  Widget _buildVideosGrid(ColorScheme cs) {
    if (_videos.isEmpty) {
      return _emptyState(cs, Icons.video_library_outlined, 'No Videos Found', 'Videos in Camera, Movies, or Downloads will appear here.');
    }
    return GridView.builder(
      padding: const EdgeInsets.fromLTRB(14, 4, 14, 108),
      cacheExtent: 120,
      addAutomaticKeepAlives: false,
      addRepaintBoundaries: true,
      gridDelegate: const SliverGridDelegateWithFixedCrossAxisCount(
        crossAxisCount: 2,
        crossAxisSpacing: 10,
        mainAxisSpacing: 10,
        childAspectRatio: 1.25,
      ),
      itemCount: _videos.length,
      itemBuilder: (context, idx) {
        final item = _videos[idx];
        final file = File(item.path);
        final selected = _selectedPaths.contains(item.path);

        final card = RepaintBoundary(
          child: GestureDetector(
            onTap: () {
              if (_multiSelect) {
                setState(() {
                  if (selected) {
                    _selectedPaths.remove(item.path);
                  } else {
                    _selectedPaths.add(item.path);
                  }
                });
              } else {
                _showQuickSendConfirm(file);
              }
            },
            child: Container(
              decoration: BoxDecoration(
                color: cs.surfaceContainerLow,
                borderRadius: BorderRadius.circular(16),
                border: Border.all(
                  color: selected ? cs.primary : cs.outlineVariant.withValues(alpha: 0.65),
                  width: selected ? 2.2 : 1,
                ),
              ),
              clipBehavior: Clip.antiAlias,
              child: Stack(
                fit: StackFit.expand,
                children: [
                  _AsyncThumbTile(
                    key: ValueKey('v_${item.path}'),
                    path: item.path,
                    mediaId: item.mediaId,
                    isVideo: true,
                    queue: _thumbQueue,
                    placeholder: Container(
                      color: cs.surfaceContainerHigh,
                      child: Icon(Icons.movie_rounded, color: cs.onSurfaceVariant.withValues(alpha: 0.5), size: 32),
                    ),
                  ),
                  Container(
                    decoration: BoxDecoration(
                      gradient: LinearGradient(
                        begin: Alignment.topCenter,
                        end: Alignment.bottomCenter,
                        colors: [Colors.black.withValues(alpha: 0.15), Colors.black.withValues(alpha: 0.72)],
                      ),
                    ),
                  ),
                  Center(
                    child: Container(
                      padding: const EdgeInsets.all(8),
                      decoration: BoxDecoration(
                        color: Colors.black.withValues(alpha: 0.48),
                        shape: BoxShape.circle,
                      ),
                      child: const Icon(Icons.play_arrow_rounded, color: Colors.white, size: 22),
                    ),
                  ),
                  Positioned(
                    top: 7,
                    right: 7,
                    child: Container(
                      padding: const EdgeInsets.symmetric(horizontal: 7, vertical: 3),
                      decoration: BoxDecoration(
                        color: Colors.black.withValues(alpha: 0.6),
                        borderRadius: BorderRadius.circular(8),
                      ),
                      child: Text(
                        _fmtSize(item.size),
                        style: const TextStyle(fontSize: 10, fontWeight: FontWeight.w700, color: Colors.white),
                      ),
                    ),
                  ),
                  Positioned(
                    left: 8,
                    right: 8,
                    bottom: 7,
                    child: Text(
                      p.basename(item.path),
                      maxLines: 1,
                      overflow: TextOverflow.ellipsis,
                      style: const TextStyle(fontSize: 11.5, fontWeight: FontWeight.w700, color: Colors.white),
                    ),
                  ),
                ],
              ),
            ),
          ),
        );
        return _wrapDraggable(file, card);
      },
    );
  }

  Widget _buildFilesManager(ColorScheme cs) {
    final isRoot = _currentDir == _rootStorage;
    final relLabel = isRoot
        ? 'Internal Storage'
        : _currentDir.replaceFirst('$_rootStorage/', '');

    return Column(
      children: [
        Padding(
          padding: const EdgeInsets.fromLTRB(14, 0, 14, 8),
          child: Row(
            children: [
              if (!isRoot)
                Padding(
                  padding: const EdgeInsets.only(right: 6),
                  child: InkWell(
                    borderRadius: BorderRadius.circular(10),
                    onTap: () => _loadDirectory(p.dirname(_currentDir)),
                    child: Container(
                      padding: const EdgeInsets.symmetric(horizontal: 10, vertical: 6),
                      decoration: BoxDecoration(
                        color: cs.surfaceContainerHigh,
                        borderRadius: BorderRadius.circular(10),
                      ),
                      child: const Icon(Icons.arrow_back_rounded, size: 17),
                    ),
                  ),
                ),
              Expanded(
                child: SingleChildScrollView(
                  scrollDirection: Axis.horizontal,
                  child: Row(
                    children: [
                      _quickFolderChip(cs, 'Home', _rootStorage),
                      const SizedBox(width: 6),
                      _quickFolderChip(cs, 'Download', '$_rootStorage/Download'),
                      const SizedBox(width: 6),
                      _quickFolderChip(cs, 'Documents', '$_rootStorage/Documents'),
                      const SizedBox(width: 6),
                      _quickFolderChip(cs, 'QuickDrop', '$_rootStorage/Download/QuickDrop'),
                    ],
                  ),
                ),
              ),
            ],
          ),
        ),
        Padding(
          padding: const EdgeInsets.fromLTRB(16, 0, 16, 6),
          child: Align(
            alignment: Alignment.centerLeft,
            child: Text(
              relLabel,
              maxLines: 1,
              overflow: TextOverflow.ellipsis,
              style: TextStyle(fontSize: 11.5, fontWeight: FontWeight.w700, color: cs.onSurfaceVariant),
            ),
          ),
        ),
        Expanded(
          child: _dirEntries.isEmpty
              ? _emptyState(cs, Icons.folder_open_rounded, 'Empty Folder', 'Hold & drag any file or folder to the screen edge to share.')
              : ListView.separated(
                  padding: const EdgeInsets.fromLTRB(14, 2, 14, 108),
                  cacheExtent: 320,
                  addAutomaticKeepAlives: false,
                  itemCount: _dirEntries.length,
                  separatorBuilder: (_, __) => const SizedBox(height: 6),
                  itemBuilder: (context, idx) {
                    final item = _dirEntries[idx];
                    final FileSystemEntity entity = item.isDir ? Directory(item.path) : File(item.path);
                    final name = p.basename(item.path);
                    final selected = _selectedPaths.contains(item.path);
                    final sub = item.isDir
                        ? 'Folder • Hold & drag to edge to send'
                        : '${_fmtSize(item.size)} • Hold & drag to edge';

                    final row = RepaintBoundary(
                      child: GestureDetector(
                        onTap: () {
                          if (_multiSelect) {
                            setState(() {
                              if (selected) {
                                _selectedPaths.remove(item.path);
                              } else {
                                _selectedPaths.add(item.path);
                              }
                            });
                          } else if (item.isDir) {
                            _loadDirectory(item.path);
                          } else {
                            _showQuickSendConfirm(entity);
                          }
                        },
                        child: Container(
                          padding: const EdgeInsets.symmetric(horizontal: 12, vertical: 10),
                          decoration: BoxDecoration(
                            color: cs.surfaceContainerLow,
                            borderRadius: BorderRadius.circular(14),
                            border: Border.all(
                              color: selected ? cs.primary : cs.outlineVariant.withValues(alpha: 0.65),
                              width: selected ? 2 : 1,
                            ),
                          ),
                          child: Row(
                            children: [
                              Container(
                                width: 40,
                                height: 40,
                                decoration: BoxDecoration(
                                  color: (item.isDir ? cs.primary : cs.secondary).withValues(alpha: 0.13),
                                  borderRadius: BorderRadius.circular(11),
                                ),
                                child: Icon(
                                  item.isDir ? Icons.folder_rounded : _iconForFile(item.path),
                                  color: item.isDir ? cs.primary : cs.onSurfaceVariant,
                                  size: 22,
                                ),
                              ),
                              const SizedBox(width: 11),
                              Expanded(
                                child: Column(
                                  crossAxisAlignment: CrossAxisAlignment.start,
                                  children: [
                                    Text(
                                      name,
                                      maxLines: 1,
                                      overflow: TextOverflow.ellipsis,
                                      style: const TextStyle(fontSize: 13.5, fontWeight: FontWeight.w700),
                                    ),
                                    const SizedBox(height: 2),
                                    Text(
                                      sub,
                                      maxLines: 1,
                                      overflow: TextOverflow.ellipsis,
                                      style: TextStyle(fontSize: 11, color: cs.onSurfaceVariant),
                                    ),
                                  ],
                                ),
                              ),
                              Icon(
                                item.isDir ? Icons.chevron_right_rounded : Icons.drag_indicator_rounded,
                                color: cs.onSurfaceVariant,
                                size: 20,
                              ),
                            ],
                          ),
                        ),
                      ),
                    );
                    return _wrapDraggable(entity, row);
                  },
                ),
        ),
      ],
    );
  }

  Widget _quickFolderChip(ColorScheme cs, String label, String path) {
    final active = _currentDir == path;
    return GestureDetector(
      onTap: () => _loadDirectory(path),
      child: Container(
        padding: const EdgeInsets.symmetric(horizontal: 10, vertical: 6),
        decoration: BoxDecoration(
          color: active ? cs.primary : cs.surfaceContainerHigh,
          borderRadius: BorderRadius.circular(10),
        ),
        child: Text(
          label,
          style: TextStyle(
            fontSize: 11.5,
            fontWeight: FontWeight.w700,
            color: active ? Colors.white : cs.onSurfaceVariant,
          ),
        ),
      ),
    );
  }

  Future<void> _showQuickSendConfirm(FileSystemEntity entity) async {
    final online = _onlineDevices;
    if (online.isEmpty) {
      await AppDialog.warning(
        context,
        title: 'No Device Online',
        message: 'Connect your PC or phone on the same Wi-Fi/Hotspot first.',
      );
      return;
    }
    final name = p.basename(entity.path);
    final sendNow = await showDialog<bool>(
      context: context,
      builder: (ctx) => AlertDialog(
        shape: RoundedRectangleBorder(borderRadius: BorderRadius.circular(22)),
        icon: Icon(Icons.send_rounded, color: Theme.of(ctx).colorScheme.primary, size: 30),
        title: const Text('Send via Edge Share?', textAlign: TextAlign.center, style: TextStyle(fontWeight: FontWeight.w800, fontSize: 16)),
        content: Text(
          'Send "$name" to $_targetLabel now?\n\nTip: Hold & drag directly to the screen edge for instant borderless drop!',
          textAlign: TextAlign.center,
          style: const TextStyle(fontSize: 13),
        ),
        actionsAlignment: MainAxisAlignment.center,
        actions: [
          OutlinedButton(onPressed: () => Navigator.pop(ctx, false), child: const Text('Cancel')),
          const SizedBox(width: 8),
          FilledButton(onPressed: () => Navigator.pop(ctx, true), child: const Text('Send Now')),
        ],
      ),
    );
    if (sendNow == true && mounted) {
      await _sendEntities([entity]);
    }
  }

  Widget _emptyState(ColorScheme cs, IconData icon, String title, String sub) {
    return Center(
      child: Padding(
        padding: const EdgeInsets.symmetric(horizontal: 32),
        child: Column(
          mainAxisSize: MainAxisSize.min,
          children: [
            Icon(icon, size: 46, color: cs.onSurfaceVariant.withValues(alpha: 0.6)),
            const SizedBox(height: 10),
            Text(title, style: const TextStyle(fontSize: 15, fontWeight: FontWeight.w800)),
            const SizedBox(height: 4),
            Text(sub, textAlign: TextAlign.center, style: TextStyle(fontSize: 12.5, color: cs.onSurfaceVariant)),
          ],
        ),
      ),
    );
  }

  Widget _catPill(ColorScheme cs, int idx, String label, IconData icon) {
    final active = _category == idx;
    return Expanded(
      child: GestureDetector(
        onTap: () {
          if (_category == idx) return;
          HapticFeedback.selectionClick();
          setState(() {
            _category = idx;
            _selectedPaths.clear();
          });
          _loadCurrentCategory();
        },
        behavior: HitTestBehavior.opaque,
        child: AnimatedContainer(
          duration: const Duration(milliseconds: 180),
          height: 34,
          alignment: Alignment.center,
          decoration: BoxDecoration(
            color: active ? cs.primary : Colors.transparent,
            borderRadius: BorderRadius.circular(10),
          ),
          child: Row(
            mainAxisAlignment: MainAxisAlignment.center,
            mainAxisSize: MainAxisSize.min,
            children: [
              Icon(icon, size: 15, color: active ? Colors.white : cs.onSurfaceVariant),
              const SizedBox(width: 5),
              Text(
                label,
                maxLines: 1,
                softWrap: false,
                style: TextStyle(
                  fontSize: 12.5,
                  fontWeight: active ? FontWeight.w700 : FontWeight.w600,
                  color: active ? Colors.white : cs.onSurfaceVariant,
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

    return Stack(
      children: [
        Column(
          children: [
            // Scoped AnimatedBuilder ONLY around the tiny top target bar (never rebuilds the photo GridView!)
            AnimatedBuilder(
              animation: widget.store,
              builder: (context, _) {
                final online = _onlineDevices;
                final edgeSide = widget.store.settings.edgeShareSide;
                return Padding(
                  padding: const EdgeInsets.fromLTRB(14, 6, 14, 8),
                  child: Container(
                    padding: const EdgeInsets.symmetric(horizontal: 12, vertical: 9),
                    decoration: BoxDecoration(
                      color: cs.surfaceContainerLow,
                      borderRadius: BorderRadius.circular(16),
                      border: Border.all(color: cs.outlineVariant.withValues(alpha: 0.7)),
                    ),
                    child: Row(
                      children: [
                        Expanded(
                          child: GestureDetector(
                            onTap: _cycleTargetDevice,
                            behavior: HitTestBehavior.opaque,
                            child: Row(
                              children: [
                                Container(
                                  width: 10,
                                  height: 10,
                                  decoration: BoxDecoration(
                                    color: online.isNotEmpty ? const Color(0xFF30D158) : cs.onSurfaceVariant,
                                    shape: BoxShape.circle,
                                  ),
                                ),
                                const SizedBox(width: 8),
                                Expanded(
                                  child: Column(
                                    crossAxisAlignment: CrossAxisAlignment.start,
                                    children: [
                                      Text(
                                        _targetLabel,
                                        maxLines: 1,
                                        overflow: TextOverflow.ellipsis,
                                        style: const TextStyle(fontSize: 13.5, fontWeight: FontWeight.w800),
                                      ),
                                      Text(
                                        'Hold & drag to screen edge to send',
                                        maxLines: 1,
                                        overflow: TextOverflow.ellipsis,
                                        style: TextStyle(fontSize: 10.5, color: cs.onSurfaceVariant),
                                      ),
                                    ],
                                  ),
                                ),
                              ],
                            ),
                          ),
                        ),
                        const SizedBox(width: 6),
                        GestureDetector(
                          onTap: _cycleEdgeSide,
                          child: Container(
                            padding: const EdgeInsets.symmetric(horizontal: 9, vertical: 5),
                            decoration: BoxDecoration(
                              color: cs.primaryContainer,
                              borderRadius: BorderRadius.circular(10),
                            ),
                            child: Text(
                              _edgeSideLabel(edgeSide),
                              style: TextStyle(fontSize: 11, fontWeight: FontWeight.w700, color: cs.onPrimaryContainer),
                            ),
                          ),
                        ),
                        const SizedBox(width: 6),
                        InkWell(
                          borderRadius: BorderRadius.circular(10),
                          onTap: () {
                            HapticFeedback.selectionClick();
                            setState(() {
                              _multiSelect = !_multiSelect;
                              if (!_multiSelect) _selectedPaths.clear();
                            });
                          },
                          child: Container(
                            padding: const EdgeInsets.all(6),
                            decoration: BoxDecoration(
                              color: _multiSelect ? cs.primary : cs.surfaceContainerHigh,
                              borderRadius: BorderRadius.circular(10),
                            ),
                            child: Icon(
                              Icons.checklist_rounded,
                              size: 17,
                              color: _multiSelect ? Colors.white : cs.onSurfaceVariant,
                            ),
                          ),
                        ),
                      ],
                    ),
                  ),
                );
              },
            ),

            // Category Segmented Bar (Photos | Videos | Files)
            Padding(
              padding: const EdgeInsets.fromLTRB(14, 0, 14, 10),
              child: Container(
                padding: const EdgeInsets.all(3),
                decoration: BoxDecoration(
                  color: cs.surfaceContainerHigh,
                  borderRadius: BorderRadius.circular(12),
                ),
                child: Row(
                  children: [
                    _catPill(cs, 0, 'Photos', Icons.photo_rounded),
                    _catPill(cs, 1, 'Videos', Icons.videocam_rounded),
                    _catPill(cs, 2, 'Files', Icons.folder_rounded),
                  ],
                ),
              ),
            ),

            // Smooth 60fps Content Grid / File Manager
            Expanded(
              child: _loading
                  ? const Center(child: CircularProgressIndicator(strokeWidth: 2.6))
                  : _category == 0
                      ? _buildPhotosGrid(cs)
                      : _category == 1
                          ? _buildVideosGrid(cs)
                          : _buildFilesManager(cs),
            ),
          ],
        ),

        // Left & Right Magnetic Edge Drop Portals
        _buildEdgePortal(cs, isLeft: true),
        _buildEdgePortal(cs, isLeft: false),

        // Floating Status Pill (zero toast/snackbar)
        if (_statusPillText != null)
          Positioned(
            left: 24,
            right: 24,
            bottom: 92,
            child: Center(
              child: GestureDetector(
                onTap: widget.onOpenTransfers,
                child: AnimatedContainer(
                  duration: const Duration(milliseconds: 220),
                  padding: const EdgeInsets.symmetric(horizontal: 16, vertical: 10),
                  decoration: BoxDecoration(
                    color: _statusPillError ? const Color(0xFFFF3B30) : const Color(0xFF1C1C1E),
                    borderRadius: BorderRadius.circular(99),
                    border: Border.all(
                      color: _statusPillError ? Colors.redAccent : const Color(0xFF30D158).withValues(alpha: 0.7),
                    ),
                    boxShadow: [
                      BoxShadow(
                        color: Colors.black.withValues(alpha: 0.32),
                        blurRadius: 16,
                        offset: const Offset(0, 6),
                      ),
                    ],
                  ),
                  child: Row(
                    mainAxisSize: MainAxisSize.min,
                    children: [
                      Icon(
                        _statusPillError ? Icons.error_outline_rounded : Icons.check_circle_rounded,
                        color: _statusPillError ? Colors.white : const Color(0xFF30D158),
                        size: 16,
                      ),
                      const SizedBox(width: 8),
                      Flexible(
                        child: Text(
                          _statusPillText!,
                          maxLines: 1,
                          overflow: TextOverflow.ellipsis,
                          style: const TextStyle(color: Colors.white, fontSize: 12.5, fontWeight: FontWeight.w700),
                        ),
                      ),
                    ],
                  ),
                ),
              ),
            ),
          ),
      ],
    );
  }
}
