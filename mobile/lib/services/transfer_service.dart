import 'dart:async';
import 'dart:convert';
import 'dart:io';
import 'dart:isolate';
import 'dart:typed_data';
import 'package:crypto/crypto.dart';
import 'package:flutter/foundation.dart';
import 'package:http/http.dart' as http;
import 'package:path/path.dart' as p;
import 'package:wakelock_plus/wakelock_plus.dart';
import '../models/models.dart';
import 'device_store.dart';
import 'notification_service.dart';
import 'storage_service.dart';

Future<String> _computeSha256InBackground(String filePath) async {
  return Isolate.run(() async {
    final digest = await sha256.bind(File(filePath).openRead()).first;
    return digest.toString();
  });
}

class TransferService extends ChangeNotifier {
  static const int chunkSizeBytes = 512 * 1024; // 512 KB chunks for smooth 60fps progress

  final DeviceStore store;
  final List<TransferItem> queue = [];
  final Map<String, Future<void>> _deviceQueues = {};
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


  Future<void> sendRemoteCommand(SavedDevice dev, String action) async {
    final res = await http.post(
      Uri.parse('${dev.baseUrl}/api/remote'),
      headers: {
        'Content-Type': 'application/json',
        'X-Device-ID': store.settings.deviceId,
        'X-Auth-Token': dev.authToken,
      },
      body: jsonEncode({'action': action}),
    ).timeout(const Duration(seconds: 5));
    if (res.statusCode != 200) {
      throw Exception(_extractError(res.body, 'Remote command rejected by PC.'));
    }
  }

  Future<File> requestPcScreenshot(SavedDevice dev) async {
    final res = await http.post(
      Uri.parse('${dev.baseUrl}/api/screenshot'),
      headers: {
        'X-Device-ID': store.settings.deviceId,
        'X-Auth-Token': dev.authToken,
      },
    ).timeout(const Duration(seconds: 15));
    if (res.statusCode != 200) {
      throw Exception(_extractError(res.body, 'PC screenshot request rejected.'));
    }
    final ts = DateTime.now().millisecondsSinceEpoch;
    final dest = await StorageService.resolveTargetFile(
      filename: 'PC_Screenshot_$ts.png',
      relPath: '',
      isFolder: false,
      autoOrganize: true,
      duplicatePolicy: 'auto_rename',
    );
    await dest.writeAsBytes(res.bodyBytes, flush: true);
    registerIncomingItem(TransferItem(
      id: 'scr-$ts',
      direction: 'receive',
      deviceId: dev.id,
      deviceName: dev.name,
      filePath: dest.path,
      fileName: p.basename(dest.path),
      totalBytes: res.bodyBytes.length,
      sentBytes: res.bodyBytes.length,
      status: TransferStatus.completed,
    ));
    await store.addClipboardHistory(ClipboardHistoryItem(
      id: 'clip-scr-$ts',
      type: 'image',
      imagePath: dest.path,
      deviceName: dev.name,
      direction: 'receive',
      timestamp: DateTime.now().toIso8601String().substring(11, 19),
    ));
    return dest;
  }

  Future<void> sendEdgeHover(
    SavedDevice dev, {
    required String state,
    String fileName = '',
    bool isImage = false,
    bool isVideo = false,
    String thumbB64 = '',
  }) async {
    try {
      await http.post(
        Uri.parse('${dev.baseUrl}/api/edge-hover'),
        headers: {
          'Content-Type': 'application/json',
          'X-Device-ID': store.settings.deviceId,
          'X-Auth-Token': dev.authToken,
        },
        body: jsonEncode({
          'state': state,
          'file_name': fileName,
          'device_name': store.settings.deviceName,
          'is_image': isImage,
          'is_video': isVideo,
          'thumb_b64': thumbB64,
        }),
      ).timeout(const Duration(seconds: 2));
    } catch (_) {}
  }

  Future<void> sendOpenLink(SavedDevice dev, String url) async {
    final res = await http.post(
      Uri.parse('${dev.baseUrl}/api/open-link'),
      headers: {
        'Content-Type': 'application/json',
        'X-Device-ID': store.settings.deviceId,
        'X-Auth-Token': dev.authToken,
      },
      body: jsonEncode({'url': url}),
    ).timeout(const Duration(seconds: 6));
    if (res.statusCode != 200) {
      throw Exception(_extractError(res.body, 'Failed to open link on PC.'));
    }
  }

  Future<void> enqueueFiles(SavedDevice dev, List<File> files, {String? rootFolderPath}) async {
    final bool isFolder = rootFolderPath != null;
    final String rootBaseName = isFolder ? p.basename(rootFolderPath) : '';

    final List<({File file, int size, String name, String relPath})> prepared = [];
    int batchTotalBytes = 0;
    for (final file in files) {
      if (!await file.exists()) continue;
      final size = await file.length();
      final name = p.basename(file.path);
      String relPath = '';
      if (isFolder) {
        final relative = p.relative(file.path, from: rootFolderPath);
        relPath = p.join(rootBaseName, relative).replaceAll('\\', '/');
      }
      batchTotalBytes += size;
      prepared.add((file: file, size: size, name: name, relPath: relPath));
    }
    if (prepared.isEmpty) return;

    final batchId = 'batch-${DateTime.now().millisecondsSinceEpoch}-${prepared.length}';
    final batchCount = prepared.length;

    final List<TransferItem> batchItems = [];
    for (final entry in prepared) {
      final transferId = '${store.settings.deviceId}-${dev.id}-${entry.file.path.hashCode.abs()}-${entry.size}';
      final item = TransferItem(
        id: transferId,
        direction: 'send',
        deviceId: dev.id,
        deviceName: dev.name,
        filePath: entry.file.path,
        fileName: entry.name,
        relPath: entry.relPath,
        isFolder: isFolder,
        totalBytes: entry.size,
        batchId: batchId,
        batchCount: batchCount,
        batchTotalBytes: batchTotalBytes,
      );
      queue.insert(0, item);
      batchItems.add(item);
    }
    notifyListeners();

    final prevChain = _deviceQueues[dev.id] ?? Future.value();
    _deviceQueues[dev.id] = prevChain.then((_) async {
      for (final item in batchItems) {
        if (item.cancelRequested) continue;
        final latestDev = store.devices.firstWhere((d) => d.id == dev.id, orElse: () => dev);
        await _runTransfer(latestDev, item);
      }
    });
  }

  Future<int> broadcastFiles(List<File> files) async {
    final online = store.devices.where((d) => d.isOnline).toList();
    if (online.isEmpty) {
      throw Exception('No paired devices are currently online.');
    }
    for (final dev in online) {
      unawaited(enqueueFiles(dev, files));
    }
    return online.length;
  }

  Future<int> broadcastText(String text) async {
    final online = store.devices.where((d) => d.isOnline).toList();
    if (online.isEmpty) {
      throw Exception('No paired devices are currently online.');
    }
    int sent = 0;
    for (final dev in online) {
      try {
        await sendText(dev, text);
        sent++;
      } catch (_) {}
    }
    if (sent == 0) {
      throw Exception('Failed to deliver text to online devices.');
    }
    return sent;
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
    final client = http.Client();
    RandomAccessFile? raf;

    try {
      if (!await file.exists()) {
        throw Exception('Source file was moved or deleted.');
      }

      // Hash in background isolate only for files <= 50 MB so huge videos start immediately
      String expectedHash = '';
      if (item.totalBytes <= 50 * 1024 * 1024) {
        expectedHash = await _computeSha256InBackground(item.filePath);
      }

      final initRes = await client.post(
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
          'batch_id': item.batchId,
          'batch_count': item.batchCount,
          'batch_total_size': item.batchTotalBytes > 0 ? item.batchTotalBytes : item.totalBytes,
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
      int lastUiMs = 0;
      int lastNotifMs = 0;
      int lastSpeedMs = 0;
      int bytesSinceSpeed = 0;

      while (offset < item.totalBytes) {
        if (item.cancelRequested) {
          if (item.status != TransferStatus.failed) {
            item.status = TransferStatus.paused;
          }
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

        http.Response? chunkRes;
        Object? chunkErr;
        for (int attempt = 0; attempt < 3; attempt++) {
          if (attempt > 0) {
            await Future.delayed(const Duration(milliseconds: 900));
            dev = store.devices.firstWhere((d) => d.id == dev.id, orElse: () => dev);
          }
          try {
            chunkRes = await client.post(
              Uri.parse('${dev.baseUrl}/api/upload/chunk?id=${Uri.encodeComponent(item.id)}&offset=$offset'),
              headers: {
                'Content-Type': 'application/octet-stream',
                'X-Device-ID': store.settings.deviceId,
                'X-Auth-Token': dev.authToken,
              },
              body: chunk,
            ).timeout(const Duration(seconds: 30));
            if (chunkRes.statusCode == 200) {
              chunkErr = null;
              break;
            }
            chunkErr = Exception(_extractError(chunkRes.body, 'Connection lost during upload.'));
          } catch (e) {
            chunkErr = e;
          }
        }
        if (chunkErr != null || chunkRes == null || chunkRes.statusCode != 200) {
          throw chunkErr ?? Exception('Connection lost during upload.');
        }

        offset += chunk.length;
        bytesSinceSpeed += chunk.length;
        item.sentBytes = offset;

        final nowMs = sw.elapsedMilliseconds;
        if (nowMs - lastSpeedMs >= 250) {
          final dtSec = (nowMs - lastSpeedMs) / 1000.0;
          final instSpeed = bytesSinceSpeed / dtSec;
          item.speedBytesPerSec = item.speedBytesPerSec <= 0
              ? instSpeed
              : (item.speedBytesPerSec * 0.65 + instSpeed * 0.35);
          lastSpeedMs = nowMs;
          bytesSinceSpeed = 0;
        }

        if (nowMs - lastUiMs >= 100 || offset >= item.totalBytes) {
          lastUiMs = nowMs;
          notifyListeners();
        }

        if (nowMs - lastNotifMs >= 350 || offset >= item.totalBytes) {
          lastNotifMs = nowMs;
          final pct = (item.progress * 100).round();
          unawaited(NotificationService.showProgress(
            id: notifId,
            title: 'Sending ${item.fileName}',
            body: '$pct% • ${(item.speedBytesPerSec / (1024 * 1024)).toStringAsFixed(1)} MB/s • ETA ${item.etaText}',
            percent: pct,
            ongoing: true,
          ));
        }
      }

      final finRes = await client.post(
        Uri.parse('${dev.baseUrl}/api/upload/finish?id=${Uri.encodeComponent(item.id)}'),
        headers: {
          'X-Device-ID': store.settings.deviceId,
          'X-Auth-Token': dev.authToken,
        },
      ).timeout(const Duration(seconds: 25));

      if (finRes.statusCode != 200) {
        throw Exception(_extractError(finRes.body, 'Verification failed. Tap Resume to retry.'));
      }

      item.status = TransferStatus.completed;
      item.sentBytes = item.totalBytes;
      item.speedBytesPerSec = 0;
      unawaited(NotificationService.showProgress(
        id: notifId,
        title: 'Sent ${item.fileName}',
        body: 'Completed to ${dev.name}',
        percent: 100,
        ongoing: false,
      ));
      notifyListeners();
    } catch (e) {
      item.status = item.sentBytes > 0 ? TransferStatus.paused : TransferStatus.failed;
      item.speedBytesPerSec = 0;
      item.errorMessage = e.toString().replaceFirst('Exception: ', '');
      unawaited(NotificationService.showInfo('Transfer Paused', '${item.fileName}: ${item.errorMessage}'));
      notifyListeners();
    } finally {
      await raf?.close();
      client.close();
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

  void cancelTransfer(TransferItem item) {
    item.cancelRequested = true;
    item.status = TransferStatus.failed;
    item.errorMessage = 'Cancelled by user.';
    item.speedBytesPerSec = 0;
    notifyListeners();
  }

  void clearHistory() {
    queue.removeWhere((t) => t.status != TransferStatus.inProgress && t.status != TransferStatus.queued);
    notifyListeners();
  }

  List<int> _parseSemverParts(String v) {
    var s = v.trim().toLowerCase();
    if (s.startsWith('mobile-')) s = s.substring(7);
    if (s.startsWith('pc-')) s = s.substring(3);
    if (s.startsWith('v')) s = s.substring(1);
    final dash = s.indexOf(RegExp(r'[-+]'));
    if (dash >= 0) s = s.substring(0, dash);
    return s.split('.').map((p) => int.tryParse(p.trim()) ?? 0).toList();
  }

  bool _isNewerVersion(String latest, String current) {
    final a = _parseSemverParts(latest);
    final b = _parseSemverParts(current);
    final maxLen = a.length > b.length ? a.length : b.length;
    for (var i = 0; i < maxLen; i++) {
      final av = i < a.length ? a[i] : 0;
      final bv = i < b.length ? b[i] : 0;
      if (av > bv) return true;
      if (av < bv) return false;
    }
    return false;
  }

  Future<Map<String, dynamic>> checkGitHubUpdate() async {
    const repo = String.fromEnvironment('GITHUB_REPO', defaultValue: '');
    const currentVer = String.fromEnvironment('APP_VERSION', defaultValue: 'v1.5.12');
    if (repo.isEmpty) {
      return {
        'current': currentVer,
        'update_available': false,
        'message': 'You are running $currentVer. GitHub repository link is injected automatically on GitHub Actions builds.',
      };
    }

    // Primary: GitHub Releases Atom feed (zero API rate limit, works on shared/CGNAT IPs)
    try {
      final atomRes = await http.get(
        Uri.parse('https://github.com/$repo/releases.atom'),
        headers: {
          'User-Agent': 'QuickDrop-LAN-Mobile',
          'Accept': 'application/atom+xml, application/xml, text/xml',
        },
      ).timeout(const Duration(seconds: 10));
      if (atomRes.statusCode == 200) {
        final matches = RegExp(r'/releases/tag/([^"\s<]+)').allMatches(atomRes.body);
        String? foundTag;
        for (final m in matches) {
          final tag = (m.group(1) ?? '').trim();
          if (tag.toLowerCase().startsWith('mobile-')) {
            foundTag = tag;
            break;
          }
        }
        if (foundTag == null) {
          return {
            'current': currentVer,
            'latest': currentVer,
            'update_available': false,
            'url': 'https://github.com/$repo/releases',
            'message': 'No Mobile GitHub Release found in $repo yet (current: $currentVer). Ensure .github/workflows/build-mobile.yml is pushed to GitHub.',
          };
        }
        final latest = foundTag.substring(7);
        final dlUrl = 'https://github.com/$repo/releases/download/$foundTag/QuickDrop-Mobile-$latest-release.apk';
        final avail = latest.isNotEmpty && _isNewerVersion(latest, currentVer);
        return {
          'current': currentVer,
          'latest': latest,
          'update_available': avail,
          'url': dlUrl,
          'message': 'Current: $currentVer • Latest Mobile: $latest',
        };
      }
    } catch (_) {}

    // Fallback: GitHub REST API
    final res = await http.get(
      Uri.parse('https://api.github.com/repos/$repo/releases?per_page=30'),
      headers: {
        'User-Agent': 'QuickDrop-LAN-Mobile',
        'Accept': 'application/vnd.github+json',
      },
    ).timeout(const Duration(seconds: 10));
    if (res.statusCode == 403) {
      throw Exception('GitHub API rate limit reached (HTTP 403). Try again in a few minutes.');
    }
    if (res.statusCode == 404) {
      throw Exception('GitHub repository $repo not found (HTTP 404). Make sure the repo is Public.');
    }
    if (res.statusCode != 200) {
      throw Exception('GitHub API returned HTTP ${res.statusCode} for $repo.');
    }
    final list = jsonDecode(res.body);
    Map<String, dynamic>? matched;
    if (list is List) {
      for (final item in list) {
        if (item is! Map<String, dynamic> || item['draft'] == true) continue;
        final tag = (item['tag_name'] ?? '').toString().toLowerCase();
        final assets = (item['assets'] as List? ?? []);
        final hasApk = assets.any((a) => (a['name'] ?? '').toString().toLowerCase().endsWith('.apk'));
        if (tag.startsWith('mobile-') || hasApk) {
          matched = item;
          break;
        }
      }
    }
    if (matched == null) {
      return {
        'current': currentVer,
        'latest': currentVer,
        'update_available': false,
        'url': 'https://github.com/$repo/releases',
        'message': 'No Mobile GitHub Release found in $repo yet (current: $currentVer). Ensure .github/workflows/build-mobile.yml is pushed to GitHub.',
      };
    }
    var latest = (matched['tag_name'] ?? '').toString().trim();
    if (latest.startsWith('mobile-')) latest = latest.substring(7);
    String url = (matched['html_url'] ?? '').toString();
    for (final a in (matched['assets'] as List? ?? [])) {
      final name = (a['name'] ?? '').toString().toLowerCase();
      final dl = (a['browser_download_url'] ?? '').toString();
      if (name.endsWith('.apk') && dl.isNotEmpty) {
        url = dl;
        break;
      }
    }
    final avail = latest.isNotEmpty && _isNewerVersion(latest, currentVer);
    return {
      'current': currentVer,
      'latest': latest,
      'update_available': avail,
      'url': url,
      'message': 'Current: $currentVer • Latest Mobile: $latest',
    };
  }
}
