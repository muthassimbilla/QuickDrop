import 'dart:typed_data';
import 'package:flutter/services.dart';

class SharedPayload {
  final List<String> files;
  final String text;
  SharedPayload({required this.files, required this.text});
  bool get isEmpty => files.isEmpty && text.trim().isEmpty;
}

class NativeBridge {
  static const _ch = MethodChannel('com.quickdrop.lan/native');
  static void Function(SharedPayload payload)? _onShare;

  static void initShareListener(void Function(SharedPayload payload) callback) {
    _onShare = callback;
    _ch.setMethodCallHandler((call) async {
      if (call.method == 'onShareReceived' && call.arguments is Map) {
        final m = Map<String, dynamic>.from(call.arguments as Map);
        final payload = SharedPayload(
          files: (m['files'] as List? ?? []).map((e) => e.toString()).toList(),
          text: (m['text'] ?? '').toString(),
        );
        if (!payload.isEmpty) _onShare?.call(payload);
      }
    });
  }

  static Future<SharedPayload?> consumeInitialShare() async {
    try {
      final res = await _ch.invokeMethod('getSharedPayload');
      if (res is Map) {
        final m = Map<String, dynamic>.from(res);
        final payload = SharedPayload(
          files: (m['files'] as List? ?? []).map((e) => e.toString()).toList(),
          text: (m['text'] ?? '').toString(),
        );
        if (!payload.isEmpty) return payload;
      }
    } catch (_) {}
    return null;
  }

  static Future<Map<String, String>> getDeviceInfo() async {
    try {
      final res = await _ch.invokeMethod('getDeviceInfo');
      if (res is Map) {
        return {
          'device_id': (res['device_id'] ?? '').toString(),
          'device_name': (res['device_name'] ?? '').toString(),
        };
      }
    } catch (_) {}
    return {};
  }

  static Future<bool> openFile(String path) async {
    try {
      return await _ch.invokeMethod<bool>('openFile', {'path': path}) ?? false;
    } catch (_) {
      return false;
    }
  }

  static Future<bool> openFolder(String path) async {
    try {
      return await _ch.invokeMethod<bool>('openFolder', {'path': path}) ?? false;
    } catch (_) {
      return false;
    }
  }

  static Future<Uint8List?> getClipboardImage() async {
    try {
      return await _ch.invokeMethod<Uint8List>('getClipboardImage');
    } catch (_) {
      return null;
    }
  }

  static Future<bool> openUrl(String url) async {
    try {
      return await _ch.invokeMethod<bool>('openUrl', {'url': url}) ?? false;
    } catch (_) { return false; }
  }

  static Future<bool> startBackgroundService() async {
    try {
      return await _ch.invokeMethod<bool>('startBackgroundService') ?? false;
    } catch (_) { return false; }
  }

  static Future<bool> stopBackgroundService() async {
    try {
      return await _ch.invokeMethod<bool>('stopBackgroundService') ?? false;
    } catch (_) { return false; }
  }

  static Future<bool> setClipboardImage(String filePath) async {
    try {
      return await _ch.invokeMethod<bool>('setClipboardImage', {'path': filePath}) ?? false;
    } catch (_) {
      return false;
    }
  }

  static Future<List<Map<String, dynamic>>> queryGalleryMedia({
    required bool isVideo,
    int limit = 180,
  }) async {
    try {
      final res = await _ch.invokeMethod<List>('queryGalleryMedia', {
        'isVideo': isVideo,
        'limit': limit,
      });
      if (res != null) {
        return res.whereType<Map>().map((e) => Map<String, dynamic>.from(e)).toList();
      }
    } catch (_) {}
    return const [];
  }

  static Future<Uint8List?> getMicroThumbnail(
    String filePath, {
    bool isVideo = false,
    int mediaId = 0,
    bool hd = false,
  }) async {
    try {
      return await _ch.invokeMethod<Uint8List>('getMicroThumbnail', {
        'path': filePath,
        'isVideo': isVideo,
        'mediaId': mediaId,
        'hd': hd,
      });
    } catch (_) {
      return null;
    }
  }
}
