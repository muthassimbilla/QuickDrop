import 'dart:async';
import 'dart:convert';
import 'dart:io';
import 'dart:isolate';
import 'dart:typed_data';
import 'package:crypto/crypto.dart';
import 'package:flutter/services.dart';
import '../models/models.dart';
import 'device_store.dart';
import 'native_bridge.dart';
import 'notification_service.dart';
import 'storage_service.dart';
import 'transfer_service.dart';

Future<String> _hashFileBackground(String path) async {
  return Isolate.run(() async {
    final digest = await sha256.bind(File(path).openRead()).first;
    return digest.toString();
  });
}

class _IncomingSession {
  final String id;
  final File partFile;
  final File finalFile;
  final String expectedHash;
  final TransferItem uiItem;
  final Stopwatch sw = Stopwatch()..start();
  RandomAccessFile? raf;
  int lastUiMs = 0;
  int lastNotifMs = 0;
  int lastSpeedMs = 0;
  int bytesSinceSpeed = 0;

  _IncomingSession({
    required this.id,
    required this.partFile,
    required this.finalFile,
    required this.expectedHash,
    required this.uiItem,
    this.raf,
  });

  Future<void> closeFile() async {
    try {
      await raf?.flush();
      await raf?.close();
    } catch (_) {}
    raf = null;
  }
}

class LocalReceiver {
  final DeviceStore store;
  final TransferService transferService;
  HttpServer? _server;
  Timer? _beaconTimer;
  RawDatagramSocket? _discoveryListener;
  final Map<String, _IncomingSession> _sessions = {};
  final Map<String, Future<bool>> _batchApprovals = {};
  static String lastSyncedClipboard = '';
  static DateTime lastSyncedAt = DateTime.fromMillisecondsSinceEpoch(0);
  static void markSyncedClipboard(String text) {
    lastSyncedClipboard = text.trim();
    lastSyncedAt = DateTime.now();
  }
  static bool isRecentSyncEcho(String text) {
    return text.trim() == lastSyncedClipboard && DateTime.now().difference(lastSyncedAt).inSeconds < 12;
  }

  LocalReceiver(this.store, this.transferService);

  Future<void> start() async {
    await StorageService.ensureQuickDropFolders();
    try {
      _server = await HttpServer.bind(InternetAddress.anyIPv4, 53317, shared: true);
      _server!.listen(_handleRequest);
    } catch (_) {}

    _startUdpBeacon();
    await _startUdpDiscoveryListener();
  }

  void _startUdpBeacon() {
    _beaconTimer?.cancel();
    _beaconTimer = Timer.periodic(const Duration(seconds: 3), (_) async {
      try {
        final socket = await RawDatagramSocket.bind(InternetAddress.anyIPv4, 0);
        socket.broadcastEnabled = true;
        final payload = utf8.encode(jsonEncode({
          'device_id': store.settings.deviceId,
          'device_name': store.settings.deviceName,
          'device_type': 'phone',
          'port': 53317,
        }));
        final sentTargets = <String>{'255.255.255.255'};
        socket.send(payload, InternetAddress('255.255.255.255'), 53318);
        try {
          final ifaces = await NetworkInterface.list(type: InternetAddressType.IPv4);
          for (final iface in ifaces) {
            for (final addr in iface.addresses) {
              if (addr.isLoopback) continue;
              final parts = addr.address.split('.');
              if (parts.length == 4) {
                final bcast = '${parts[0]}.${parts[1]}.${parts[2]}.255';
                if (sentTargets.add(bcast)) {
                  try { socket.send(payload, InternetAddress(bcast), 53318); } catch (_) {}
                }
              }
            }
          }
        } catch (_) {}
        for (final d in store.devices) {
          if (d.ip.isNotEmpty && sentTargets.add(d.ip)) {
            try { socket.send(payload, InternetAddress(d.ip), 53318); } catch (_) {}
          }
        }
        socket.close();
      } catch (_) {}
    });
  }

  Future<void> _startUdpDiscoveryListener() async {
    try {
      _discoveryListener?.close();
      _discoveryListener = await RawDatagramSocket.bind(
        InternetAddress.anyIPv4,
        53318,
        reuseAddress: true,
      );
      _discoveryListener!.listen((event) {
        if (event != RawSocketEvent.read) return;
        final dg = _discoveryListener?.receive();
        if (dg == null) return;
        try {
          final data = jsonDecode(utf8.decode(dg.data));
          if (data is! Map<String, dynamic>) return;
          final devId = (data['device_id'] ?? '').toString();
          if (devId.isEmpty || devId == store.settings.deviceId) return;
          final port = int.tryParse((data['port'] ?? 53317).toString()) ?? 53317;
          final newIp = dg.address.address;
          if (newIp.isEmpty || newIp == '0.0.0.0') return;
          unawaited(store.updateDeviceEndpoint(devId, newIp, port));
        } catch (_) {}
      });
    } catch (_) {}
  }

  SavedDevice? _authorize(HttpRequest req) {
    final devId = req.headers.value('X-Device-ID') ?? '';
    final tok = req.headers.value('X-Auth-Token') ?? '';
    for (final d in store.devices) {
      if (d.id == devId && d.authToken == tok) return d;
    }
    return null;
  }

  Future<Uint8List> _readBodyBytes(HttpRequest req) async {
    final builder = BytesBuilder(copy: false);
    await for (final chunk in req) {
      builder.add(chunk);
    }
    return builder.takeBytes();
  }

  Future<void> _handleRequest(HttpRequest req) async {
    try {
      final path = req.uri.path;

      if (path == '/api/ping') {
        _json(req, 200, {
          'status': 'online',
          'paired': _authorize(req) != null,
          'device_id': store.settings.deviceId,
          'device_name': store.settings.deviceName,
          'device_type': 'phone',
        });
        return;
      }


      if (path == '/api/files/list' && req.method == 'GET') {
        final dev = _authorize(req);
        if (dev == null) {
          _json(req, 401, {'error': 'Device not paired.'});
          return;
        }
        const rootDir = '/storage/emulated/0';
        var rel = (req.uri.queryParameters['path'] ?? '').replaceAll('\\', '/').trim();
        while (rel.startsWith('/')) { rel = rel.substring(1); }
        if (rel.contains('..')) {
          _json(req, 400, {'error': 'Invalid path.'});
          return;
        }
        final targetPath = rel.isEmpty ? rootDir : '$rootDir/$rel';
        final dir = Directory(targetPath);
        if (!await dir.exists()) {
          _json(req, 404, {'error': 'Folder not found: /$rel'});
          return;
        }
        final entries = <Map<String, dynamic>>[];
        try {
          await for (final entity in dir.list(followLinks: false)) {
            final name = entity.path.split('/').last;
            if (name.startsWith('.')) continue;
            final isDir = entity is Directory;
            int sz = 0;
            if (!isDir && entity is File) {
              try { sz = await entity.length(); } catch (_) {}
            }
            final childRel = rel.isEmpty ? name : '$rel/$name';
            entries.add({'name': name, 'path': childRel, 'is_dir': isDir, 'size': sz});
          }
        } catch (e) {
          _json(req, 403, {'error': 'Storage permission required on phone.'});
          return;
        }
        entries.sort((a, b) {
          final ad = a['is_dir'] == true ? 0 : 1;
          final bd = b['is_dir'] == true ? 0 : 1;
          if (ad != bd) return ad.compareTo(bd);
          return (a['name'] as String).toLowerCase().compareTo((b['name'] as String).toLowerCase());
        });
        final parent = rel.contains('/') ? rel.substring(0, rel.lastIndexOf('/')) : '';
        _json(req, 200, {'path': rel, 'parent': parent, 'entries': entries.take(250).toList()});
        return;
      }

      if (path == '/api/files/download' && req.method == 'GET') {
        final dev = _authorize(req);
        if (dev == null) {
          _json(req, 401, {'error': 'Device not paired.'});
          return;
        }
        const rootDir = '/storage/emulated/0';
        var rel = (req.uri.queryParameters['path'] ?? '').replaceAll('\\', '/').trim();
        while (rel.startsWith('/')) { rel = rel.substring(1); }
        if (rel.isEmpty || rel.contains('..')) {
          _json(req, 400, {'error': 'Invalid file path.'});
          return;
        }
        final file = File('$rootDir/$rel');
        if (!await file.exists()) {
          _json(req, 404, {'error': 'File not found.'});
          return;
        }
        req.response.statusCode = 200;
        req.response.headers.contentType = ContentType.binary;
        req.response.headers.contentLength = await file.length();
        await req.response.addStream(file.openRead());
        await req.response.close();
        return;
      }

      if (path == '/api/clipboard-image' && req.method == 'POST') {
        final dev = _authorize(req);
        if (dev == null) {
          _json(req, 401, {'error': 'Device not paired.'});
          return;
        }
        final bytes = await _readBodyBytes(req);
        if (bytes.isEmpty) {
          _json(req, 400, {'error': 'Empty clipboard image.'});
          return;
        }
        final ts = DateTime.now().millisecondsSinceEpoch;
        final destFile = await StorageService.resolveTargetFile(
          filename: 'Clipboard_$ts.png',
          relPath: '',
          isFolder: false,
          autoOrganize: true,
          duplicatePolicy: 'auto_rename',
        );
        await destFile.writeAsBytes(bytes, flush: true);
        bool copied = false;
        if (store.settings.autoCopyText) {
          copied = await NativeBridge.setClipboardImage(destFile.path);
        }
        unawaited(NotificationService.showInfo(
          'Clipboard Image from ${dev.name}',
          copied ? 'Copied to clipboard & saved to QuickDrop/Photos.' : 'Saved to QuickDrop/Photos.',
        ));
        unawaited(store.addClipboardHistory(ClipboardHistoryItem(
          id: 'clip-img-$ts',
          type: 'image',
          imagePath: destFile.path,
          deviceName: dev.name,
          direction: 'receive',
          timestamp: DateTime.now().toIso8601String().substring(11, 19),
        )));
        _json(req, 200, {'status': 'received', 'auto_copied': copied, 'saved_path': destFile.path});
        return;
      }

      if (path == '/api/text' && req.method == 'POST') {
        final dev = _authorize(req);
        if (dev == null) {
          _json(req, 401, {'error': 'Device not paired.'});
          return;
        }
        final raw = await utf8.decoder.bind(req).join();
        final data = jsonDecode(raw);
        final text = (data['text'] ?? '').toString();
        bool copied = false;
        if (text.isNotEmpty && store.settings.autoCopyText) {
          LocalReceiver.markSyncedClipboard(text);
        await Clipboard.setData(ClipboardData(text: text));
          copied = true;
        }
        final trimmedUrl = text.trim();
        if (store.settings.autoOpenLinks &&
            !trimmedUrl.contains(RegExp(r'\s')) &&
            (trimmedUrl.startsWith('http://') || trimmedUrl.startsWith('https://'))) {
          unawaited(NativeBridge.openUrl(trimmedUrl));
        }
        if (text.isNotEmpty) {
          unawaited(store.addClipboardHistory(ClipboardHistoryItem(
            id: 'clip-${DateTime.now().millisecondsSinceEpoch}',
            type: 'text',
            text: text,
            deviceName: dev.name,
            direction: 'receive',
            timestamp: DateTime.now().toIso8601String().substring(11, 19),
          )));
        }
        final preview = text.length > 80 ? '${text.substring(0, 80)}...' : text;
        unawaited(NotificationService.showInfo(
          copied ? 'Copied to Clipboard' : 'Text Received',
          'From ${dev.name}: $preview',
        ));
        _json(req, 200, {'status': 'received', 'auto_copied': copied});
        return;
      }

      if (path == '/api/upload/init' && req.method == 'POST') {
        final dev = _authorize(req);
        if (dev == null) {
          _json(req, 401, {'error': 'Device not paired.'});
          return;
        }
        final raw = await utf8.decoder.bind(req).join();
        final data = jsonDecode(raw);
        final transferId = (data['transfer_id'] ?? '').toString();
        final fileName = (data['file_name'] ?? 'received_file').toString();
        final relPath = (data['rel_path'] ?? '').toString();
        final isFolder = data['is_folder'] == true;
        final totalSize = (data['total_size'] ?? 0) as int;
        final expectedHash = (data['expected_hash'] ?? '').toString();
        final batchId = (data['batch_id'] ?? '').toString();
        final batchCount = (data['batch_count'] is int && (data['batch_count'] as int) > 0)
            ? (data['batch_count'] as int)
            : 1;
        final batchTotalSize = (data['batch_total_size'] is int && (data['batch_total_size'] as int) > 0)
            ? (data['batch_total_size'] as int)
            : totalSize;

        final autoAccept = store.settings.globalAutoAccept && dev.trusted;
        if (!autoAccept) {
          final approvalKey = batchId.isNotEmpty ? '${dev.id}:$batchId' : transferId;
          Future<bool> decisionFuture;
          if (_batchApprovals.containsKey(approvalKey)) {
            decisionFuture = _batchApprovals[approvalKey]!;
          } else {
            final completer = Completer<bool>();
            decisionFuture = completer.future.timeout(
              const Duration(seconds: 60),
              onTimeout: () {
                store.removePendingApproval(approvalKey);
                return false;
              },
            );
            _batchApprovals[approvalKey] = decisionFuture;
            Timer(const Duration(minutes: 10), () => _batchApprovals.remove(approvalKey));

            final displayFileName = batchCount > 1 ? '$fileName (+${batchCount - 1} more files)' : fileName;
            final displaySize = batchCount > 1 ? batchTotalSize : totalSize;
            store.addPendingApproval(PendingIncomingApproval(
              transferId: approvalKey,
              deviceName: dev.name,
              fileName: displayFileName,
              totalBytes: displaySize,
              decide: (ok) {
                if (!completer.isCompleted) completer.complete(ok);
                store.removePendingApproval(approvalKey);
              },
            ));
            final sizeStr = displaySize >= 1048576
                ? '${(displaySize / 1048576).toStringAsFixed(1)} MB'
                : '${(displaySize / 1024).toStringAsFixed(0)} KB';
            unawaited(NotificationService.showIncomingApproval(
              transferId: approvalKey,
              deviceName: dev.name,
              fileName: displayFileName,
              sizeText: sizeStr,
            ));
          }
          final accepted = await decisionFuture;
          if (!accepted) {
            _json(req, 403, {'error': 'Transfer declined or timed out on phone.'});
            return;
          }
        }

        if (_sessions.containsKey(transferId)) {
          final existing = _sessions[transferId]!;
          final existingLen = await existing.partFile.exists() ? await existing.partFile.length() : 0;
          _json(req, 200, {'status': 'resumed', 'transfer_id': transferId, 'received_bytes': existingLen});
          return;
        }

        final target = await StorageService.resolveTargetFile(
          filename: fileName,
          relPath: relPath,
          isFolder: isFolder,
          autoOrganize: store.settings.autoOrganize,
          duplicatePolicy: store.settings.duplicatePolicy,
        );
        final partFile = File('${target.path}.qdrop.part');
        final existingLen = await partFile.exists() ? await partFile.length() : 0;
        final raf = await partFile.open(mode: FileMode.append);

        final uiItem = TransferItem(
          id: transferId,
          direction: 'receive',
          deviceId: dev.id,
          deviceName: dev.name,
          filePath: target.path,
          fileName: fileName,
          relPath: relPath,
          isFolder: isFolder,
          totalBytes: totalSize,
          sentBytes: existingLen,
          status: TransferStatus.inProgress,
        );
        transferService.registerIncomingItem(uiItem);

        _sessions[transferId] = _IncomingSession(
          id: transferId,
          partFile: partFile,
          finalFile: target,
          expectedHash: expectedHash,
          uiItem: uiItem,
          raf: raf,
        );

        _json(req, 200, {'status': 'ready', 'transfer_id': transferId, 'received_bytes': existingLen});
        return;
      }

      if (path == '/api/upload/chunk' && req.method == 'POST') {
        if (_authorize(req) == null) {
          _json(req, 401, {'error': 'Unauthorized.'});
          return;
        }
        final id = req.uri.queryParameters['id'] ?? '';
        final offset = int.tryParse(req.uri.queryParameters['offset'] ?? '-1') ?? -1;
        final sess = _sessions[id];
        if (sess == null || offset < 0) {
          _json(req, 400, {'error': 'Invalid transfer session or offset.'});
          return;
        }

        await transferService.acquireWakeLock();
        try {
          final bytes = await _readBodyBytes(req);
          sess.raf ??= await sess.partFile.open(mode: FileMode.append);
          final curLen = await sess.raf!.length();
          if (offset < curLen) {
            await sess.raf!.truncate(offset);
          }
          await sess.raf!.setPosition(offset);
          await sess.raf!.writeFrom(bytes);

          final newOffset = offset + bytes.length;
          sess.bytesSinceSpeed += bytes.length;
          sess.uiItem.sentBytes = newOffset;

          final nowMs = sess.sw.elapsedMilliseconds;
          if (nowMs - sess.lastSpeedMs >= 250) {
            final dtSec = (nowMs - sess.lastSpeedMs) / 1000.0;
            final instSpeed = sess.bytesSinceSpeed / dtSec;
            sess.uiItem.speedBytesPerSec = sess.uiItem.speedBytesPerSec <= 0
                ? instSpeed
                : (sess.uiItem.speedBytesPerSec * 0.65 + instSpeed * 0.35);
            sess.lastSpeedMs = nowMs;
            sess.bytesSinceSpeed = 0;
          }

          if (nowMs - sess.lastUiMs >= 100 || newOffset >= sess.uiItem.totalBytes) {
            sess.lastUiMs = nowMs;
            transferService.notifyUpdate();
          }

          if (nowMs - sess.lastNotifMs >= 350 || newOffset >= sess.uiItem.totalBytes) {
            sess.lastNotifMs = nowMs;
            final pct = (sess.uiItem.progress * 100).round();
            final sp = sess.uiItem.speedBytesPerSec;
            final speedTxt = sp >= 1024 * 1024
                ? '${(sp / (1024 * 1024)).toStringAsFixed(1)} MB/s'
                : '${(sp / 1024).toStringAsFixed(0)} KB/s';
            unawaited(NotificationService.showProgress(
              id: id.hashCode.abs().remainder(90000) + 1000,
              title: 'Receiving ${sess.uiItem.fileName}',
              body: '$pct% • $speedTxt • from ${sess.uiItem.deviceName}',
              percent: pct,
              ongoing: true,
            ));
          }

          _json(req, 200, {'status': 'chunk_saved', 'received_bytes': newOffset});
        } finally {
          await transferService.releaseWakeLock();
        }
        return;
      }

      if (path == '/api/upload/finish' && req.method == 'POST') {
        if (_authorize(req) == null) {
          _json(req, 401, {'error': 'Unauthorized.'});
          return;
        }
        final id = req.uri.queryParameters['id'] ?? '';
        final sess = _sessions.remove(id);
        if (sess == null) {
          _json(req, 404, {'error': 'Transfer session not found.'});
          return;
        }

        await sess.closeFile();

        if (sess.expectedHash.isNotEmpty) {
          final actual = await _hashFileBackground(sess.partFile.path);
          if (actual != sess.expectedHash) {
            sess.uiItem.status = TransferStatus.failed;
            sess.uiItem.errorMessage = 'Checksum mismatch. Retry transfer.';
            transferService.notifyUpdate();
            _json(req, 400, {'error': 'Checksum mismatch.'});
            return;
          }
        }

        await sess.partFile.rename(sess.finalFile.path);
        sess.uiItem.status = TransferStatus.completed;
        sess.uiItem.sentBytes = sess.uiItem.totalBytes;
        sess.uiItem.speedBytesPerSec = 0;
        transferService.notifyUpdate();

        unawaited(NotificationService.showProgress(
          id: id.hashCode.abs().remainder(90000) + 1000,
          title: 'File Received',
          body: 'Saved ${sess.uiItem.fileName} to QuickDrop',
          percent: 100,
          ongoing: false,
        ));
        _json(req, 200, {'status': 'completed', 'saved_path': sess.finalFile.path});
        return;
      }

      _json(req, 404, {'error': 'Endpoint not found.'});
    } catch (e) {
      _json(req, 500, {'error': e.toString()});
    }
  }

  void _json(HttpRequest req, int code, Map<String, dynamic> body) {
    req.response.statusCode = code;
    req.response.headers.contentType = ContentType.json;
    req.response.write(jsonEncode(body));
    req.response.close();
  }

  Future<void> stop() async {
    for (final s in _sessions.values) {
      await s.closeFile();
    }
    _sessions.clear();
    _beaconTimer?.cancel();
    _discoveryListener?.close();
    _discoveryListener = null;
    await _server?.close(force: true);
  }
}
