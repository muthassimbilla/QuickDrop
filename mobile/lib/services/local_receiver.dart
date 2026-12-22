import 'dart:async';
import 'dart:convert';
import 'dart:io';
import 'package:crypto/crypto.dart';
import 'package:flutter/services.dart';
import '../models/models.dart';
import 'device_store.dart';
import 'native_bridge.dart';
import 'notification_service.dart';
import 'storage_service.dart';
import 'transfer_service.dart';

class _IncomingSession {
  final String id;
  final File partFile;
  final File finalFile;
  final String expectedHash;
  final TransferItem uiItem;
  final Stopwatch sw = Stopwatch()..start();
  int sessionBytes = 0;

  _IncomingSession({
    required this.id,
    required this.partFile,
    required this.finalFile,
    required this.expectedHash,
    required this.uiItem,
  });
}

/// Full Phase 2 LAN receiver running on the phone:
/// - Crash-proof chunked resume (/api/upload/init, /chunk, /finish)
/// - Per-device Trusted / Manual Accept-Decline approvals
/// - Auto-clipboard text sync + notifications
/// - UDP discovery beacon so PC sees live Online/Offline status
class LocalReceiver {
  final DeviceStore store;
  final TransferService transferService;
  HttpServer? _server;
  Timer? _beaconTimer;
  RawDatagramSocket? _discoveryListener;
  final Map<String, _IncomingSession> _sessions = {};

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
        socket.send(payload, InternetAddress('255.255.255.255'), 53318);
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

      if (path == '/api/clipboard-image' && req.method == 'POST') {
        final dev = _authorize(req);
        if (dev == null) {
          _json(req, 401, {'error': 'Device not paired.'});
          return;
        }
        final bytes = await req.fold<List<int>>([], (acc, c) => acc..addAll(c));
        if (bytes.isEmpty) {
          _json(req, 400, {'error': 'Empty clipboard image.'});
          return;
        }
        final ts = DateTime.now().millisecondsSinceEpoch;
        final destFile = await StorageService.resolveDestinationFile(
          fileName: 'Clipboard_$ts.png',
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
        await NotificationService.showInfo(
          'Clipboard Image from ${dev.name}',
          copied ? 'Copied to clipboard & saved to QuickDrop/Photos.' : 'Saved to QuickDrop/Photos.',
        );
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
          await Clipboard.setData(ClipboardData(text: text));
          copied = true;
        }
        final preview = text.length > 80 ? '${text.substring(0, 80)}...' : text;
        await NotificationService.showInfo(
          copied ? 'Copied to Clipboard' : 'Text Received',
          'From ${dev.name}: $preview',
        );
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

        final autoAccept = store.settings.globalAutoAccept && dev.trusted;
        if (!autoAccept) {
          final completer = Completer<bool>();
          store.addPendingApproval(PendingIncomingApproval(
            transferId: transferId,
            deviceName: dev.name,
            fileName: fileName,
            totalBytes: totalSize,
            decide: (ok) {
              if (!completer.isCompleted) completer.complete(ok);
              store.removePendingApproval(transferId);
            },
          ));
          await NotificationService.showInfo(
            'Incoming Transfer Request',
            '${dev.name} wants to send $fileName. Open QuickDrop to Accept or Decline.',
          );
          final accepted = await completer.future.timeout(
            const Duration(seconds: 60),
            onTimeout: () {
              store.removePendingApproval(transferId);
              return false;
            },
          );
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
        RandomAccessFile? raf;
        try {
          final bytes = await req.fold<List<int>>([], (acc, chunk) => acc..addAll(chunk));
          raf = await sess.partFile.open(mode: FileMode.writeOnlyAppend);
          await raf.setPosition(offset);
          await raf.writeFrom(bytes);
          await raf.flush();

          final newOffset = offset + bytes.length;
          sess.sessionBytes += bytes.length;
          sess.uiItem.sentBytes = newOffset;
          final elapsed = sess.sw.elapsedMilliseconds / 1000.0;
          if (elapsed > 0.1) {
            sess.uiItem.speedBytesPerSec = sess.sessionBytes / elapsed;
          }
          transferService.notifyUpdate();

          final pct = (sess.uiItem.progress * 100).round();
          final sp = sess.uiItem.speedBytesPerSec;
          final speedTxt = sp >= 1024 * 1024
              ? '${(sp / (1024 * 1024)).toStringAsFixed(1)} MB/s'
              : '${(sp / 1024).toStringAsFixed(0)} KB/s';
          await NotificationService.showProgress(
            id: id.hashCode.abs().remainder(90000) + 1000,
            title: 'Receiving ${sess.uiItem.fileName}',
            body: '$pct% • $speedTxt • from ${sess.uiItem.deviceName}',
            percent: pct,
            ongoing: true,
          );
          _json(req, 200, {'status': 'chunk_saved', 'received_bytes': newOffset});
        } finally {
          await raf?.close();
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

        if (sess.expectedHash.isNotEmpty) {
          final actual = (await sha256.bind(sess.partFile.openRead()).first).toString();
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
        transferService.notifyUpdate();

        await NotificationService.showProgress(
          id: id.hashCode.abs().remainder(90000) + 1000,
          title: 'File Received',
          body: 'Saved ${sess.uiItem.fileName} to QuickDrop',
          percent: 100,
          ongoing: false,
        );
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
    _beaconTimer?.cancel();
    _discoveryListener?.close();
    _discoveryListener = null;
    await _server?.close(force: true);
  }
}
