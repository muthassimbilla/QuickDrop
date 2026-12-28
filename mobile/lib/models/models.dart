class SavedDevice {
  final String id;
  final String name;
  final String deviceType; // "pc" or "phone"
  String ip;
  int port;
  final String authToken;
  bool trusted; // Per-device Auto-Accept toggle
  bool isOnline;
  bool needsRepair;

  SavedDevice({
    required this.id,
    required this.name,
    required this.deviceType,
    required this.ip,
    required this.port,
    required this.authToken,
    this.trusted = true,
    this.isOnline = false,
    this.needsRepair = false,
  });

  String get baseUrl => 'http://$ip:$port';

  Map<String, dynamic> toJson() => {
        'id': id,
        'name': name,
        'device_type': deviceType,
        'ip': ip,
        'port': port,
        'auth_token': authToken,
        'trusted': trusted,
      };

  factory SavedDevice.fromJson(Map<String, dynamic> j) => SavedDevice(
        id: j['id'] ?? '',
        name: j['name'] ?? 'Unknown Device',
        deviceType: j['device_type'] ?? 'pc',
        ip: j['ip'] ?? '',
        port: j['port'] ?? 53317,
        authToken: j['auth_token'] ?? '',
        trusted: j['trusted'] ?? true,
      );
}

enum TransferStatus { queued, inProgress, paused, completed, failed }

class TransferItem {
  final String id;
  final String direction; // "send" or "receive"
  final String deviceId;
  final String deviceName;
  final String filePath;
  final String fileName;
  final String relPath;
  final bool isFolder;
  final int totalBytes;
  final String batchId;
  final int batchCount;
  final int batchTotalBytes;
  int sentBytes;
  double speedBytesPerSec;
  TransferStatus status;
  String? errorMessage;
  bool cancelRequested;

  TransferItem({
    required this.id,
    this.direction = 'send',
    required this.deviceId,
    required this.deviceName,
    required this.filePath,
    required this.fileName,
    this.relPath = '',
    this.isFolder = false,
    required this.totalBytes,
    this.batchId = '',
    this.batchCount = 1,
    this.batchTotalBytes = 0,
    this.sentBytes = 0,
    this.speedBytesPerSec = 0,
    this.status = TransferStatus.queued,
    this.errorMessage,
    this.cancelRequested = false,
  });

  double get progress => totalBytes > 0 ? (sentBytes / totalBytes).clamp(0.0, 1.0) : 1.0;

  String get etaText {
    if (speedBytesPerSec <= 0 || sentBytes >= totalBytes) return '--';
    final remainingSec = ((totalBytes - sentBytes) / speedBytesPerSec).round();
    if (remainingSec < 60) return '${remainingSec}s';
    final mins = remainingSec ~/ 60;
    final secs = remainingSec % 60;
    return '${mins}m ${secs}s';
  }
}

class PendingIncomingApproval {
  final String transferId;
  final String deviceName;
  final String fileName;
  final int totalBytes;
  final void Function(bool accept) decide;

  PendingIncomingApproval({
    required this.transferId,
    required this.deviceName,
    required this.fileName,
    required this.totalBytes,
    required this.decide,
  });
}

class AppSettings {
  String deviceId;
  String deviceName;
  bool globalAutoAccept;
  bool autoCopyText;
  bool autoOrganize;
  bool keepAwake;
  bool confirmBeforeClipboardSend;
  bool autoOpenLinks;
  bool saveClipboardHistory;
  bool backgroundReceiverService;
  bool autoSyncClipboard;
  String duplicatePolicy; // "auto_rename", "overwrite", "skip"
  String themeMode; // "system", "light", "dark"
  String edgeShareSide; // "both", "left", "right"

  AppSettings({
    required this.deviceId,
    required this.deviceName,
    this.globalAutoAccept = true,
    this.autoCopyText = true,
    this.autoOrganize = true,
    this.keepAwake = true,
    this.confirmBeforeClipboardSend = true,
    this.autoOpenLinks = true,
    this.saveClipboardHistory = true,
    this.backgroundReceiverService = false,
    this.autoSyncClipboard = false,
    this.duplicatePolicy = 'auto_rename',
    this.themeMode = 'system',
    this.edgeShareSide = 'both',
  });

  Map<String, dynamic> toJson() => {
        'device_id': deviceId,
        'device_name': deviceName,
        'global_auto_accept': globalAutoAccept,
        'auto_copy_text': autoCopyText,
        'auto_organize': autoOrganize,
        'keep_awake': keepAwake,
        'confirm_before_clipboard_send': confirmBeforeClipboardSend,
        'auto_open_links': autoOpenLinks,
        'save_clipboard_history': saveClipboardHistory,
        'background_receiver_service': backgroundReceiverService,
        'auto_sync_clipboard': autoSyncClipboard,
        'duplicate_policy': duplicatePolicy,
        'theme_mode': themeMode,
        'edge_share_side': edgeShareSide,
      };

  factory AppSettings.fromJson(Map<String, dynamic> j) => AppSettings(
        deviceId: j['device_id'] ?? '',
        deviceName: j['device_name'] ?? 'My Phone',
        globalAutoAccept: j['global_auto_accept'] ?? true,
        autoCopyText: j['auto_copy_text'] ?? true,
        autoOrganize: j['auto_organize'] ?? true,
        keepAwake: j['keep_awake'] ?? true,
        confirmBeforeClipboardSend: j['confirm_before_clipboard_send'] ?? true,
        autoOpenLinks: j['auto_open_links'] ?? true,
        saveClipboardHistory: j['save_clipboard_history'] ?? true,
        backgroundReceiverService: j['background_receiver_service'] ?? false,
        autoSyncClipboard: j['auto_sync_clipboard'] ?? false,
        duplicatePolicy: j['duplicate_policy'] ?? 'auto_rename',
        themeMode: j['theme_mode'] ?? 'system',
        edgeShareSide: j['edge_share_side'] ?? 'both',
      );
}


class ClipboardHistoryItem {
  final String id;
  final String type; // "text" or "image"
  final String text;
  final String imagePath;
  final String deviceName;
  final String direction; // "receive" or "send"
  final String timestamp;

  ClipboardHistoryItem({
    required this.id,
    required this.type,
    this.text = '',
    this.imagePath = '',
    required this.deviceName,
    required this.direction,
    required this.timestamp,
  });

  Map<String, dynamic> toJson() => {
        'id': id,
        'type': type,
        'text': text,
        'image_path': imagePath,
        'device_name': deviceName,
        'direction': direction,
        'timestamp': timestamp,
      };

  factory ClipboardHistoryItem.fromJson(Map<String, dynamic> j) => ClipboardHistoryItem(
        id: j['id'] ?? '',
        type: j['type'] ?? 'text',
        text: j['text'] ?? '',
        imagePath: j['image_path'] ?? '',
        deviceName: j['device_name'] ?? 'Device',
        direction: j['direction'] ?? 'receive',
        timestamp: j['timestamp'] ?? '',
      );
}
