import 'dart:convert';
import 'dart:math';
import 'package:flutter/foundation.dart';
import 'package:shared_preferences/shared_preferences.dart';
import '../models/models.dart';
import 'native_bridge.dart';

class DeviceStore extends ChangeNotifier {
  static const _kSettingsKey = 'qd_settings_v1';
  static const _kDevicesKey = 'qd_devices_v1';
  static const _kClipKey = 'qd_clip_vault_v1';

  SharedPreferences? _prefs;
  bool isInitialized = false;

  AppSettings settings = AppSettings(deviceId: 'phone-init', deviceName: 'My Phone');
  final List<SavedDevice> devices = [];
  final List<PendingIncomingApproval> pendingApprovals = [];
  final List<ClipboardHistoryItem> clipboardHistory = [];

  Future<void> init() async {
    _prefs = await SharedPreferences.getInstance();

    final nativeInfo = await NativeBridge.getDeviceInfo();
    final nativeId = nativeInfo['device_id'] ?? '';
    final nativeName = nativeInfo['device_name'] ?? '';

    final rawSettings = _prefs!.getString(_kSettingsKey);
    if (rawSettings != null) {
      try {
        settings = AppSettings.fromJson(jsonDecode(rawSettings));
      } catch (_) {}
      bool updated = false;
      if (nativeId.isNotEmpty && settings.deviceId != nativeId) {
        settings.deviceId = nativeId;
        updated = true;
      }
      if (nativeName.isNotEmpty && (settings.deviceName == 'My Phone' || settings.deviceName.isEmpty)) {
        settings.deviceName = nativeName;
        updated = true;
      }
      if (_prefs!.getBool('migrated_bg_notif_v160') != true) {
        settings.backgroundReceiverService = false;
        await _prefs!.setBool('migrated_bg_notif_v160', true);
        updated = true;
      }
      if (updated) await saveSettings();
    } else {
      final rnd = Random.secure();
      final hex = List.generate(6, (_) => rnd.nextInt(256).toRadixString(16).padLeft(2, '0')).join();
      settings = AppSettings(
        deviceId: nativeId.isNotEmpty ? nativeId : 'phone-$hex',
        deviceName: nativeName.isNotEmpty ? nativeName : 'Android Phone',
      );
      await saveSettings();
    }

    final rawDevices = _prefs!.getString(_kDevicesKey);
    if (rawDevices != null) {
      try {
        final list = (jsonDecode(rawDevices) as List).cast<Map<String, dynamic>>();
        devices
          ..clear()
          ..addAll(list.map(SavedDevice.fromJson));
      } catch (_) {}
    }
    final rawClips = _prefs!.getString(_kClipKey);
    if (rawClips != null) {
      try {
        final cl = (jsonDecode(rawClips) as List).cast<Map<String, dynamic>>();
        clipboardHistory..clear()..addAll(cl.map(ClipboardHistoryItem.fromJson));
      } catch (_) {}
    }
    isInitialized = true;
    notifyListeners();
  }

  Future<void> saveSettings() async {
    if (_prefs != null) {
      await _prefs!.setString(_kSettingsKey, jsonEncode(settings.toJson()));
    }
    notifyListeners();
  }

  Future<void> _saveDevices() async {
    if (_prefs != null) {
      await _prefs!.setString(_kDevicesKey, jsonEncode(devices.map((d) => d.toJson()).toList()));
    }
    notifyListeners();
  }

  Future<void> upsertDevice(SavedDevice dev) async {
    final idx = devices.indexWhere((d) => d.id == dev.id);
    if (idx >= 0) {
      devices[idx] = dev;
    } else {
      devices.add(dev);
    }
    await _saveDevices();
  }

  Future<void> setDeviceTrusted(String id, bool trusted) async {
    final idx = devices.indexWhere((d) => d.id == id);
    if (idx >= 0) {
      devices[idx].trusted = trusted;
      await _saveDevices();
    }
  }

  Future<void> removeDevice(String id) async {
    devices.removeWhere((d) => d.id == id);
    await _saveDevices();
  }

  Future<void> updateDeviceEndpoint(String id, String newIp, int newPort) async {
    final idx = devices.indexWhere((d) => d.id == id);
    if (idx < 0) return;
    final d = devices[idx];
    final changed = d.ip != newIp || d.port != newPort;
    final becameOnline = !d.isOnline;
    if (changed) {
      d.ip = newIp;
      d.port = newPort;
    }
    d.isOnline = true;
    if (changed) {
      await _saveDevices();
    } else if (becameOnline) {
      notifyListeners();
    }
  }

  void setOnlineStatus(String id, bool online, {bool needsRepair = false}) {
    final idx = devices.indexWhere((d) => d.id == id);
    if (idx >= 0 && (devices[idx].isOnline != online || devices[idx].needsRepair != needsRepair)) {
      devices[idx].isOnline = online;
      devices[idx].needsRepair = needsRepair;
      notifyListeners();
    }
  }

  void addPendingApproval(PendingIncomingApproval approval) {
    pendingApprovals.add(approval);
    notifyListeners();
  }

  void removePendingApproval(String transferId) {
    pendingApprovals.removeWhere((a) => a.transferId == transferId);
    notifyListeners();
  }

  void resolvePendingApproval(String transferId, bool accept) {
    final idx = pendingApprovals.indexWhere((a) => a.transferId == transferId);
    if (idx >= 0) {
      pendingApprovals[idx].decide(accept);
    }
  }

  Future<void> addClipboardHistory(ClipboardHistoryItem item) async {
    if (!settings.saveClipboardHistory) return;
    clipboardHistory.insert(0, item);
    if (clipboardHistory.length > 30) {
      clipboardHistory.removeRange(30, clipboardHistory.length);
    }
    if (_prefs != null) {
      await _prefs!.setString(_kClipKey, jsonEncode(clipboardHistory.map((e) => e.toJson()).toList()));
    }
    notifyListeners();
  }

  Future<void> clearClipboardHistory() async {
    clipboardHistory.clear();
    if (_prefs != null) await _prefs!.remove(_kClipKey);
    notifyListeners();
  }
}
