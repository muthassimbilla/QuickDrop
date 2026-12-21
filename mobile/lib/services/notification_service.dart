import 'package:flutter_local_notifications/flutter_local_notifications.dart';

class NotificationService {
  static final FlutterLocalNotificationsPlugin _plugin = FlutterLocalNotificationsPlugin();
  static bool _initialized = false;

  static Future<void> init() async {
    if (_initialized) return;
    const androidInit = AndroidInitializationSettings('@mipmap/ic_launcher');
    const iosInit = DarwinInitializationSettings();
    const initSettings = InitializationSettings(android: androidInit, iOS: iosInit);
    await _plugin.initialize(initSettings);
    _initialized = true;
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
