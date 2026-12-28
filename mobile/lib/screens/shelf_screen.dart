import 'dart:async';
import 'dart:io';
import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:path/path.dart' as p;
import '../models/models.dart';
import '../services/device_store.dart';
import '../services/transfer_service.dart';
import '../widgets/app_dialog.dart';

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
  List<File> _photos = [];
  List<File> _videos = [];
  String _currentDir = _rootStorage;
  List<FileSystemEntity> _dirEntries = [];
  final Map<String, int> _sizeCache = {};

  String _selectedTargetId = ''; // '' = auto first online, '__ALL__' = all online
  bool _isDragging = false;
  String? _hoveredEdge; // 'left' | 'right' | null
  bool _multiSelect = false;
  final Set<String> _selectedPaths = {};

  String? _statusPillText;
  bool _statusPillError = false;
  Timer? _statusTimer;

  @override
  void initState() {
    super.initState();
    _loadCurrentCategory();
  }

  @override
  void dispose() {
    _statusTimer?.cancel();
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
      final items = await _scanMedia(_imgExts, [
        '$_rootStorage/DCIM/Camera',
        '$_rootStorage/DCIM/Screenshots',
        '$_rootStorage/Pictures',
        '$_rootStorage/Download',
        '$_rootStorage/WhatsApp/Media/WhatsApp Images',
        '$_rootStorage/Android/media/com.whatsapp/WhatsApp/Media/WhatsApp Images',
        '$_rootStorage/DCIM',
      ]);
      if (mounted) {
        setState(() {
          _photos = items;
          _loading = false;
        });
      }
    } else if (_category == 1) {
      final items = await _scanMedia(_vidExts, [
        '$_rootStorage/DCIM/Camera',
        '$_rootStorage/Movies',
        '$_rootStorage/Download',
        '$_rootStorage/WhatsApp/Media/WhatsApp Video',
        '$_rootStorage/Android/media/com.whatsapp/WhatsApp/Media/WhatsApp Video',
        '$_rootStorage/DCIM',
      ]);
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

  Future<List<File>> _scanMedia(Set<String> exts, List<String> roots) async {
    final seen = <String>{};
    final found = <(File, DateTime)>[];
    for (final root in roots) {
      final dir = Directory(root);
      try {
        if (!await dir.exists()) continue;
        await for (final entity in dir.list(recursive: true, followLinks: false)) {
          if (entity is! File) continue;
          final base = p.basename(entity.path);
          if (base.startsWith('.')) continue;
          final ext = p.extension(base).toLowerCase();
          if (!exts.contains(ext)) continue;
          if (!seen.add(entity.path)) continue;
          try {
            final stat = await entity.stat();
            if (stat.size <= 0) continue;
            _sizeCache[entity.path] = stat.size;
            found.add((entity, stat.modified));
          } catch (_) {}
          if (found.length >= 260) break;
        }
      } catch (_) {}
      if (found.length >= 260) break;
    }
    found.sort((a, b) => b.$2.compareTo(a.$2));
    return found.take(180).map((e) => e.$1).toList();
  }

  Future<void> _loadDirectory(String dirPath) async {
    if (!mounted) return;
    setState(() => _loading = true);
    final entries = <FileSystemEntity>[];
    try {
      final dir = Directory(dirPath);
      if (await dir.exists()) {
        await for (final e in dir.list(recursive: false, followLinks: false)) {
          final name = p.basename(e.path);
          if (name.startsWith('.')) continue;
          if (e is File) {
            try {
              final st = await e.stat();
              _sizeCache[e.path] = st.size;
            } catch (_) {}
          }
          entries.add(e);
        }
        entries.sort((a, b) {
          final aDir = a is Directory;
          final bDir = b is Directory;
          if (aDir != bDir) return aDir ? -1 : 1;
          return p.basename(a.path).toLowerCase().compareTo(p.basename(b.path).toLowerCase());
        });
      }
    } catch (_) {}
    if (mounted) {
      setState(() {
        _currentDir = dirPath;
        _dirEntries = entries;
        _loading = false;
      });
    }
  }

  Future<void> _sendEntities(List<FileSystemEntity> entities) async {
    final online = _onlineDevices;
    if (online.isEmpty) {
      HapticFeedback.vibrate();
      _showStatusPill('No device online. Connect PC or phone first.', error: true);
      return;
    }

    final targets = (_selectedTargetId == '__ALL__' && online.length > 1)
        ? online
        : [_resolvedTarget ?? online.first];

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
      top: 90,
      bottom: 110,
      width: _isDragging ? (hovered ? 76 : 44) : 14,
      child: DragTarget<List<FileSystemEntity>>(
        onWillAcceptWithDetails: (_) {
          if (_hoveredEdge != edgeKey) {
            HapticFeedback.heavyImpact();
            setState(() => _hoveredEdge = edgeKey);
          }
          return true;
        },
        onLeave: (_) {
          if (_hoveredEdge == edgeKey) {
            setState(() => _hoveredEdge = null);
          }
        },
        onAcceptWithDetails: (details) {
          setState(() {
            _isDragging = false;
            _hoveredEdge = null;
          });
          _sendEntities(details.data);
        },
        builder: (context, candidateData, rejectedData) {
          final active = hovered || candidateData.isNotEmpty;
          return IgnorePointer(
            ignoring: !_isDragging,
            child: AnimatedContainer(
              duration: const Duration(milliseconds: 160),
              curve: Curves.easeOutCubic,
              alignment: isLeft ? Alignment.centerLeft : Alignment.centerRight,
              child: AnimatedContainer(
                duration: const Duration(milliseconds: 160),
                curve: Curves.easeOutCubic,
                width: !_isDragging ? 4 : (active ? 68 : 26),
                height: !_isDragging ? 86 : (active ? 220 : 165),
                decoration: BoxDecoration(
                  gradient: LinearGradient(
                    begin: Alignment.topCenter,
                    end: Alignment.bottomCenter,
                    colors: active
                        ? [const Color(0xFF0A84FF), const Color(0xFF30D158)]
                        : [
                            cs.primary.withValues(alpha: _isDragging ? 0.85 : 0.25),
                            cs.secondary.withValues(alpha: _isDragging ? 0.85 : 0.25),
                          ],
                  ),
                  borderRadius: isLeft
                      ? const BorderRadius.horizontal(right: Radius.circular(22))
                      : const BorderRadius.horizontal(left: Radius.circular(22)),
                  boxShadow: _isDragging
                      ? [
                          BoxShadow(
                            color: (active ? const Color(0xFF30D158) : cs.primary)
                                .withValues(alpha: active ? 0.55 : 0.35),
                            blurRadius: active ? 22 : 12,
                            spreadRadius: active ? 2 : 0,
                          ),
                        ]
                      : null,
                ),
                child: _isDragging
                    ? Column(
                        mainAxisAlignment: MainAxisAlignment.center,
                        children: [
                          Icon(
                            isLeft ? Icons.west_rounded : Icons.east_rounded,
                            color: Colors.white,
                            size: active ? 26 : 16,
                          ),
                          if (active) ...[
                            const SizedBox(height: 6),
                            const Text(
                              'DROP',
                              style: TextStyle(
                                color: Colors.white,
                                fontWeight: FontWeight.w900,
                                fontSize: 11,
                                letterSpacing: 1.0,
                              ),
                            ),
                          ],
                        ],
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
    final isImg = entity is File && _imgExts.contains(p.extension(entity.path).toLowerCase());
    final isDir = entity is Directory;
    return Material(
      color: Colors.transparent,
      child: Transform.scale(
        scale: 1.06,
        child: Container(
          width: 108,
          height: 108,
          decoration: BoxDecoration(
            color: const Color(0xFF1C1C1E),
            borderRadius: BorderRadius.circular(18),
            border: Border.all(
              color: _hoveredEdge != null ? const Color(0xFF30D158) : const Color(0xFF0A84FF),
              width: 2.5,
            ),
            boxShadow: [
              BoxShadow(
                color: Colors.black.withValues(alpha: 0.4),
                blurRadius: 20,
                offset: const Offset(0, 10),
              ),
            ],
          ),
          clipBehavior: Clip.antiAlias,
          child: Stack(
            fit: StackFit.expand,
            children: [
              if (isImg)
                Image.file(entity, fit: BoxFit.cover, cacheWidth: 240)
              else
                Column(
                  mainAxisAlignment: MainAxisAlignment.center,
                  children: [
                    Icon(
                      isDir ? Icons.folder_rounded : _iconForFile(entity.path),
                      color: isDir ? const Color(0xFF0A84FF) : Colors.white,
                      size: 36,
                    ),
                    const SizedBox(height: 6),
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
              if (count > 1)
                Positioned(
                  top: 6,
                  right: 6,
                  child: Container(
                    padding: const EdgeInsets.symmetric(horizontal: 7, vertical: 2),
                    decoration: BoxDecoration(
                      color: const Color(0xFF0A84FF),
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
      delay: const Duration(milliseconds: 160),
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
      gridDelegate: const SliverGridDelegateWithFixedCrossAxisCount(
        crossAxisCount: 3,
        crossAxisSpacing: 8,
        mainAxisSpacing: 8,
      ),
      itemCount: _photos.length,
      itemBuilder: (context, idx) {
        final file = _photos[idx];
        final selected = _selectedPaths.contains(file.path);
        final tile = GestureDetector(
          onTap: () {
            if (_multiSelect) {
              setState(() {
                if (selected) {
                  _selectedPaths.remove(file.path);
                } else {
                  _selectedPaths.add(file.path);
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
                color: selected ? cs.primary : cs.outlineVariant.withValues(alpha: 0.5),
                width: selected ? 2.5 : 1,
              ),
            ),
            clipBehavior: Clip.antiAlias,
            child: Stack(
              fit: StackFit.expand,
              children: [
                Image.file(
                  file,
                  fit: BoxFit.cover,
                  cacheWidth: 260,
                  filterQuality: FilterQuality.low,
                  errorBuilder: (_, __, ___) => Container(
                    color: cs.surfaceContainerHigh,
                    child: Icon(Icons.broken_image_rounded, color: cs.onSurfaceVariant),
                  ),
                ),
                Positioned(
                  left: 0,
                  right: 0,
                  bottom: 0,
                  child: Container(
                    padding: const EdgeInsets.fromLTRB(6, 12, 6, 4),
                    decoration: BoxDecoration(
                      gradient: LinearGradient(
                        begin: Alignment.topCenter,
                        end: Alignment.bottomCenter,
                        colors: [Colors.transparent, Colors.black.withValues(alpha: 0.62)],
                      ),
                    ),
                    child: Text(
                      p.basename(file.path),
                      maxLines: 1,
                      overflow: TextOverflow.ellipsis,
                      style: const TextStyle(color: Colors.white, fontSize: 9.5, fontWeight: FontWeight.w600),
                    ),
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
      gridDelegate: const SliverGridDelegateWithFixedCrossAxisCount(
        crossAxisCount: 2,
        crossAxisSpacing: 10,
        mainAxisSpacing: 10,
        childAspectRatio: 1.28,
      ),
      itemCount: _videos.length,
      itemBuilder: (context, idx) {
        final file = _videos[idx];
        final selected = _selectedPaths.contains(file.path);
        final bytes = _sizeCache[file.path] ?? 0;
        final card = GestureDetector(
          onTap: () {
            if (_multiSelect) {
              setState(() {
                if (selected) {
                  _selectedPaths.remove(file.path);
                } else {
                  _selectedPaths.add(file.path);
                }
              });
            } else {
              _showQuickSendConfirm(file);
            }
          },
          child: Container(
            padding: const EdgeInsets.all(12),
            decoration: BoxDecoration(
              color: cs.surfaceContainerLow,
              borderRadius: BorderRadius.circular(16),
              border: Border.all(
                color: selected ? cs.primary : cs.outlineVariant.withValues(alpha: 0.7),
                width: selected ? 2.2 : 1,
              ),
            ),
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                Row(
                  children: [
                    Container(
                      padding: const EdgeInsets.all(9),
                      decoration: BoxDecoration(
                        color: cs.primary.withValues(alpha: 0.14),
                        borderRadius: BorderRadius.circular(12),
                      ),
                      child: Icon(Icons.play_arrow_rounded, color: cs.primary, size: 22),
                    ),
                    const Spacer(),
                    Container(
                      padding: const EdgeInsets.symmetric(horizontal: 7, vertical: 3),
                      decoration: BoxDecoration(
                        color: cs.surfaceContainerHigh,
                        borderRadius: BorderRadius.circular(8),
                      ),
                      child: Text(
                        _fmtSize(bytes),
                        style: TextStyle(fontSize: 10.5, fontWeight: FontWeight.w700, color: cs.onSurfaceVariant),
                      ),
                    ),
                  ],
                ),
                const Spacer(),
                Text(
                  p.basename(file.path),
                  maxLines: 2,
                  overflow: TextOverflow.ellipsis,
                  style: const TextStyle(fontSize: 12.5, fontWeight: FontWeight.w700),
                ),
              ],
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
                  itemCount: _dirEntries.length,
                  separatorBuilder: (_, __) => const SizedBox(height: 6),
                  itemBuilder: (context, idx) {
                    final entity = _dirEntries[idx];
                    final isDir = entity is Directory;
                    final name = p.basename(entity.path);
                    final selected = _selectedPaths.contains(entity.path);
                    String sub = isDir ? 'Folder • Hold & drag to edge to send' : 'File • Hold & drag to edge';
                    if (!isDir && entity is File) {
                      final cached = _sizeCache[entity.path];
                      if (cached != null) {
                        sub = '${_fmtSize(cached)} • Hold & drag to edge';
                      }
                    }

                    final row = GestureDetector(
                      onTap: () {
                        if (_multiSelect) {
                          setState(() {
                            if (selected) {
                              _selectedPaths.remove(entity.path);
                            } else {
                              _selectedPaths.add(entity.path);
                            }
                          });
                        } else if (isDir) {
                          _loadDirectory(entity.path);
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
                                color: (isDir ? cs.primary : cs.secondary).withValues(alpha: 0.13),
                                borderRadius: BorderRadius.circular(11),
                              ),
                              child: Icon(
                                isDir ? Icons.folder_rounded : _iconForFile(entity.path),
                                color: isDir ? cs.primary : cs.onSurfaceVariant,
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
                              isDir ? Icons.chevron_right_rounded : Icons.drag_indicator_rounded,
                              color: cs.onSurfaceVariant,
                              size: 20,
                            ),
                          ],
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
    return AnimatedBuilder(
      animation: widget.store,
      builder: (context, _) {
        final online = _onlineDevices;
        final edgeSide = widget.store.settings.edgeShareSide;

        return Stack(
          children: [
            Column(
              children: [
                // Top Connected Target + Edge Portal Selector Bar
                Padding(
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

                // Content Grid / File Manager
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

            // Floating Status Pill (like "Sent to PC" in screenshot — zero SnackBars!)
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
      },
    );
  }
}
