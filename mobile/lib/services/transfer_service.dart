import 'dart:typed_data';
import 'dart:async';
import 'dart:convert';
import 'dart:io';
import 'package:crypto/crypto.dart';
import 'package:flutter/foundation.dart';
import 'package:http/http.dart' as http;
import 'package:path/path.dart' as p;
import 'package:wakelock_plus/wakelock_plus.dart';
import '../models/models.dart';
import 'device_store.dart';
import 'notification_service.dart';

class TransferService extends ChangeNotifier {
  static const int chunkSizeBytes = 2 * 1024 * 1024; // 2 MB chunks

  final DeviceStore store;
  final List<TransferItem> queue = [];
  int _activeCount = 0;

  TransferService(this.store);

  Future<void> acquireWakeLock() async {
    _activeCount++;
    if (_activeCount == 1 && store.settings.keepAwake) {
      try {
        await WakelockPlus.enable();
      } catch (_) {}
    }
  }

  Future<void> releaseWakeLock() async {
    _activeCount--;
    if (_activeCount <= 0) {
      _activeCount = 0;
      try {
        await WakelockPlus.disable();
      } catch (_) {}
    }
  }

  void registerIncomingItem(TransferItem item) {
    final idx = queue.indexWhere((e) => e.id == item.id);
    if (idx >= 0) {
      queue[idx] = item;
    } else {
      queue.insert(0, item);
    }
    notifyListeners();
  }

  void notifyUpdate() => notifyListeners();

  Future<void> refreshOnlineStatuses() async {
    for (final dev in List<SavedDevice>.from(store.devices)) {
      try {
        final res = await http
            .get(
              Uri.parse('${dev.baseUrl}/api/ping'),
              headers: {
                'X-Device-ID': store.settings.deviceId,
                'X-Auth-Token': dev.authToken,
              },
            )
            .timeout(const Duration(seconds: 2));
        if (res.statusCode == 200) {
          final body = jsonDecode(res.body);
          final bool paired = body is Map && body['paired'] != false;
          store.setOnlineStatus(dev.id, paired, needsRepair: !paired);
        } else {
          store.setOnlineStatus(dev.id, false, needsRepair: false);
        }
      } catch (_) {
        store.setOnlineStatus(dev.id, false, needsRepair: false);
      }
    }
  }

  Future<SavedDevice> pairFromQrPayload(String rawQr) async {
    final Map<String, dynamic> payload = jsonDecode(rawQr);
    if (payload['app'] != 'QuickDropLAN') {
      throw Exception('Invalid QR code. Please scan the QuickDrop PC QR code.');
    }

    final List<String> ips = (payload['ips'] as List).map((e) => e.toString()).toList();
    final int port = payload['port'] ?? 53317;
    final String pairToken = payload['pair_token'] ?? '';

    String? reachableIp;
    for (final ip in ips) {
      try {
        final ping = await http
            .get(Uri.parse('http://$ip:$port/api/ping'))
            .timeout(const Duration(seconds: 2));
        if (ping.statusCode == 200) {
          reachableIp = ip;
          break;
        }
      } catch (_) {}
    }

    if (reachableIp == null) {
      throw Exception(
        'Cannot reach PC. Make sure both devices share the same Wi-Fi, Mobile Hotspot, or USB connection.',
      );
    }

    return pairManually(ip: reachableIp, port: port, pairToken: pairToken);
  }

  Future<SavedDevice> pairManually({
    required String ip,
    required int port,
    required String pairToken,
  }) async {
    final res = await http.post(
      Uri.parse('http://$ip:$port/api/pair'),
      headers: {'Content-Type': 'application/json'},
      body: jsonEncode({
        'pair_token': pairToken,
        'device_id': store.settings.deviceId,
        'device_name': store.settings.deviceName,
        'device_type': 'phone',
        'port': 53317,
      }),
    ).timeout(const Duration(seconds: 5));

    if (res.statusCode != 200) {
      throw Exception(_extractError(res.body, 'Pairing failed.'));
    }

    final body = jsonDecode(res.body);
    final dev = SavedDevice(
      id: body['device_id'],
      name: body['device_name'] ?? 'QuickDrop PC',
      deviceType: 'pc',
      ip: ip,
      port: port,
      authToken: body['auth_token'],
      trusted: true,
      isOnline: true,
    );
    await store.upsertDevice(dev);
    return dev;
  }

  Future<bool> sendText(SavedDevice dev, String text) async {
    final res = await http.post(
      Uri.parse('${dev.baseUrl}/api/text'),
      headers: {
        'Content-Type': 'application/json',
        'X-Device-ID': store.settings.deviceId,
        'X-Auth-Token': dev.authToken,
      },
      body: jsonEncode({'text': text}),
    ).timeout(const Duration(seconds: 6));

    if (res.statusCode != 200) {
      throw Exception(_extractError(res.body, 'Failed to send text.'));
    }
    final data = jsonDecode(res.body);
    return data['auto_copied'] == true;
  }

  Future<bool> sendClipboardImage(SavedDevice dev, Uint8List pngBytes) async {
    final res = await http.post(
      Uri.parse('${dev.baseUrl}/api/clipboard-image'),
      headers: {
        'Content-Type': 'image/png',
        'X-Device-ID': store.settings.deviceId,
        'X-Auth-Token': dev.authToken,
      },
      body: pngBytes,
    ).timeout(const Duration(seconds: 15));

    if (res.statusCode != 200) {
      throw Exception(_extractError(res.body, 'Failed to send clipboard image.'));
    }
    final data = jsonDecode(res.body);
    return data['auto_copied'] == true;
  }

  Future<void> enqueueFiles(SavedDevice dev, List<File> files, {String? rootFolderPath}) async {
    final bool isFolder = rootFolderPath != null;
    final String rootBaseName = isFolder ? p.basename(rootFolderPath) : '';

    for (final file in files) {
      if (!await file.exists()) continue;
      final size = await file.length();
      final name = p.basename(file.path);
      String relPath = '';
      if (isFolder) {
        final relative = p.relative(file.path, from: rootFolderPath);
        relPath = p.join(rootBaseName, relative).replaceAll('\\', '/');
      }

      final transferId = '${store.settings.deviceId}-${file.path.hashCode.abs()}-$size';
      final item = TransferItem(
        id: transferId,
        direction: 'send',
        deviceId: dev.id,
        deviceName: dev.name,
        filePath: file.path,
        fileName: name,
        relPath: relPath,
        isFolder: isFolder,
        totalBytes: size,
      );
      queue.insert(0, item);
      notifyListeners();
      unawaited(_runTransfer(dev, item));
    }
  }

  Future<void> resumeTransfer(TransferItem item) async {
    final dev = store.devices.firstWhere(
      (d) => d.id == item.deviceId,
      orElse: () => throw Exception('Target device not found.'),
    );
    item.cancelRequested = false;
    item.errorMessage = null;
    await _runTransfer(dev, item);
  }

  void pauseTransfer(TransferItem item) {
    item.cancelRequested = true;
    item.status = TransferStatus.paused;
    notifyListeners();
  }

  Future<void> _runTransfer(SavedDevice dev, TransferItem item) async {
    await acquireWakeLock();
    item.status = TransferStatus.inProgress;
    item.errorMessage = null;
    notifyListeners();

    final notifId = item.id.hashCode.abs().remainder(90000) + 1000;
    final file = File(item.filePath);
    RandomAccessFile? raf;

    try {
      if (!await file.exists()) {
        throw Exception('Source file was moved or deleted.');
      }

      String expectedHash = '';
      if (item.totalBytes <= 200 * 1024 * 1024) {
        expectedHash = (await sha256.bind(file.openRead()).first).toString();
      }

      final initRes = await http.post(
        Uri.parse('${dev.baseUrl}/api/upload/init'),
        headers: {
          'Content-Type': 'application/json',
          'X-Device-ID': store.settings.deviceId,
          'X-Auth-Token': dev.authToken,
        },
        body: jsonEncode({
          'transfer_id': item.id,
          'file_name': item.fileName,
          'rel_path': item.relPath,
          'is_folder': item.isFolder,
          'total_size': item.totalBytes,
          'expected_hash': expectedHash,
        }),
      ).timeout(const Duration(seconds: 65));

      if (initRes.statusCode != 200) {
        throw Exception(_extractError(initRes.body, 'Transfer rejected by receiver.'));
      }

      final initBody = jsonDecode(initRes.body);
      int offset = (initBody['received_bytes'] ?? 0) as int;
      item.sentBytes = offset;
      notifyListeners();

      raf = await file.open(mode: FileMode.read);
      await raf.setPosition(offset);

      final sw = Stopwatch()..start();
      int sessionSent = 0;

      while (offset < item.totalBytes) {
        if (item.cancelRequested) {
          item.status = TransferStatus.paused;
          item.speedBytesPerSec = 0;
          await NotificationService.cancel(notifId);
          notifyListeners();
          return;
        }

        final toRead = (item.totalBytes - offset) < chunkSizeBytes
            ? (item.totalBytes - offset)
            : chunkSizeBytes;
        final chunk = await raf.read(toRead);
        if (chunk.isEmpty) break;

        final chunkRes = await http.post(
          Uri.parse('${dev.baseUrl}/api/upload/chunk?id=${Uri.encodeComponent(item.id)}&offset=$offset'),
          headers: {
            'Content-Type': 'application/octet-stream',
            'X-Device-ID': store.settings.deviceId,
            'X-Auth-Token': dev.authToken,
          },
          body: chunk,
        ).timeout(const Duration(seconds: 30));

        if (chunkRes.statusCode != 200) {
          throw Exception(_extractError(chunkRes.body, 'Connection lost during upload.'));
        }

        offset += chunk.length;
        sessionSent += chunk.length;
        item.sentBytes = offset;
        final elapsedSec = sw.elapsedMilliseconds / 1000.0;
        if (elapsedSec > 0.1) {
          item.speedBytesPerSec = sessionSent / elapsedSec;
        }
        final pct = (item.progress * 100).round();
        await NotificationService.showProgress(
          id: notifId,
          title: 'Sending ${item.fileName}',
          body: '$pct% • ${(item.speedBytesPerSec / (1024 * 1024)).toStringAsFixed(1)} MB/s • ETA ${item.etaText}',
          percent: pct,
          ongoing: true,
        );
        notifyListeners();
      }

      final finRes = await http.post(
        Uri.parse('${dev.baseUrl}/api/upload/finish?id=${Uri.encodeComponent(item.id)}'),
        headers: {
          'X-Device-ID': store.settings.deviceId,
          'X-Auth-Token': dev.authToken,
        },
      ).timeout(const Duration(seconds: 20));

      if (finRes.statusCode != 200) {
        throw Exception(_extractError(finRes.body, 'Verification failed. Tap Resume to retry.'));
      }

      item.status = TransferStatus.completed;
      item.sentBytes = item.totalBytes;
      item.speedBytesPerSec = 0;
      await NotificationService.showProgress(
        id: notifId,
        title: 'Sent ${item.fileName}',
        body: 'Completed to ${dev.name}',
        percent: 100,
        ongoing: false,
      );
      notifyListeners();
    } catch (e) {
      item.status = item.sentBytes > 0 ? TransferStatus.paused : TransferStatus.failed;
      item.speedBytesPerSec = 0;
      item.errorMessage = e.toString().replaceFirst('Exception: ', '');
      await NotificationService.showInfo('Transfer Paused', '${item.fileName}: ${item.errorMessage}');
      notifyListeners();
    } finally {
      await raf?.close();
      await releaseWakeLock();
    }
  }

  String _extractError(String body, String fallback) {
    try {
      final m = jsonDecode(body);
      if (m is Map && m['error'] != null) return m['error'].toString();
    } catch (_) {}
    return fallback;
  }
}
