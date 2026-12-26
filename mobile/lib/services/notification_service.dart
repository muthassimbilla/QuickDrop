import 'package:flutter_local_notifications/flutter_local_notifications.dart';

class NotificationService {
  static final FlutterLocalNotificationsPlugin _plugin = FlutterLocalNotificationsPlugin();
  static bool _initialized = false;
  static void Function(String transferId, bool accept)? _onApprovalAction;

  static Future<void> init({void Function(String transferId, bool accept)? onApprovalAction}) async {
    _onApprovalAction = onApprovalAction;
    if (_initialized) return;
    const androidInit = AndroidInitializationSettings('@mipmap/ic_launcher');
    const iosInit = DarwinInitializationSettings();
    const initSettings = InitializationSettings(android: androidInit, iOS: iosInit);
    await _plugin.initialize(
      initSettings,
      onDidReceiveNotificationResponse: (resp) {
        final actionId = resp.actionId ?? '';
        final payload = resp.payload ?? '';
        if (payload.isEmpty) return;
        if (actionId == 'qd_accept') {
          _onApprovalAction?.call(payload, true);
        } else if (actionId == 'qd_decline') {
          _onApprovalAction?.call(payload, false);
        }
      },
    );
    _initialized = true;
  }

  static Future<void> showIncomingApproval({
    required String transferId,
    required String deviceName,
    required String fileName,
    required String sizeText,
  }) async {
    if (!_initialized) return;
    final nid = transferId.hashCode.abs().remainder(80000) + 10000;
    const androidDetails = AndroidNotificationDetails(
      'quickdrop_approvals',
      'Incoming File Approvals',
      channelDescription: 'High-priority popup notifications to Accept or Decline incoming files even when app is closed',
      importance: Importance.max,
      priority: Priority.max,
      fullScreenIntent: true,
      category: AndroidNotificationCategory.call,
      actions: <AndroidNotificationAction>[
        AndroidNotificationAction('qd_accept', 'Accept', showsUserInterface: false, cancelNotification: true),
        AndroidNotificationAction('qd_decline', 'Decline', showsUserInterface: false, cancelNotification: true),
      ],
    );
    const details = NotificationDetails(android: androidDetails, iOS: DarwinNotificationDetails());
    await _plugin.show(
      nid,
      'Incoming File from $deviceName',
      '$fileName ($sizeText) — Tap Accept or Decline',
      details,
      payload: transferId,
    );
  }

  static Future<void> showInfo(String title, String body) async {
    if (!_initialized) return;
    const androidDetails = AndroidNotificationDetails(
      'quickdrop_alerts',
      'QuickDrop Alerts',
      channelDescription: 'Notifications for received files, clipboard text, and approvals',
      importance: Importance.high,
      priority: Priority.high,
    );
    const details = NotificationDetails(android: androidDetails, iOS: DarwinNotificationDetails());
    await _plugin.show(DateTime.now().millisecondsSinceEpoch.remainder(100000), title, body, details);
  }

  static Future<void> showProgress({
    required int id,
    required String title,
    required String body,
    required int percent,
    required bool ongoing,
  }) async {
    if (!_initialized) return;
    final androidDetails = AndroidNotificationDetails(
      'quickdrop_transfers',
      'QuickDrop Transfers',
      channelDescription: 'Live transfer progress and anti-sleep indicator',
      importance: Importance.low,
      priority: Priority.low,
      ongoing: ongoing,
      category: AndroidNotificationCategory.progress,
      onlyAlertOnce: true,
      showProgress: ongoing,
      maxProgress: 100,
      progress: percent.clamp(0, 100),
    );
    final details = NotificationDetails(android: androidDetails);
    await _plugin.show(id, title, body, details);
  }

  static Future<void> cancel(int id) async {
    if (!_initialized) return;
    await _plugin.cancel(id);
  }
}
