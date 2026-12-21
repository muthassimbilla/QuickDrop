import 'package:flutter/material.dart';

class AppDialog {
  static Future<void> success(
    BuildContext context, {
    required String title,
    required String message,
  }) {
    return _show(
      context,
      icon: Icons.check_circle_rounded,
      iconColor: Colors.green,
      title: title,
      message: message,
    );
  }

  static Future<void> warning(
    BuildContext context, {
    required String title,
    required String message,
  }) {
    return _show(
      context,
      icon: Icons.warning_amber_rounded,
      iconColor: Colors.amber.shade700,
      title: title,
      message: message,
    );
  }

  static Future<void> error(
    BuildContext context, {
    required String title,
    required String message,
  }) {
    return _show(
      context,
      icon: Icons.error_rounded,
      iconColor: Colors.redAccent,
      title: title,
      message: message,
    );
  }

  static Future<bool> confirm(
    BuildContext context, {
    required String title,
    required String message,
    String confirmLabel = 'Confirm',
    bool destructive = false,
  }) async {
    if (!context.mounted) return false;
    final cs = Theme.of(context).colorScheme;
    final result = await showDialog<bool>(
      context: context,
      barrierDismissible: false,
      builder: (ctx) => AlertDialog(
        shape: RoundedRectangleBorder(borderRadius: BorderRadius.circular(20)),
        icon: Icon(
          destructive ? Icons.delete_outline_rounded : Icons.help_outline_rounded,
          size: 36,
          color: destructive ? Colors.redAccent : cs.primary,
        ),
        title: Text(title, textAlign: TextAlign.center, style: const TextStyle(fontWeight: FontWeight.w700)),
        content: Text(message, textAlign: TextAlign.center),
        actionsAlignment: MainAxisAlignment.center,
        actions: [
          OutlinedButton(
            onPressed: () => Navigator.of(ctx).pop(false),
            child: const Text('Cancel'),
          ),
          const SizedBox(width: 8),
          FilledButton(
            style: destructive
                ? FilledButton.styleFrom(backgroundColor: Colors.redAccent, foregroundColor: Colors.white)
                : null,
            onPressed: () => Navigator.of(ctx).pop(true),
            child: Text(confirmLabel),
          ),
        ],
      ),
    );
    return result == true;
  }

  static Future<void> _show(
    BuildContext context, {
    required IconData icon,
    required Color iconColor,
    required String title,
    required String message,
  }) async {
    if (!context.mounted) return;
    await showDialog<void>(
      context: context,
      barrierDismissible: false,
      builder: (ctx) => AlertDialog(
        shape: RoundedRectangleBorder(borderRadius: BorderRadius.circular(20)),
        icon: Container(
          padding: const EdgeInsets.all(12),
          decoration: BoxDecoration(
            color: iconColor.withValues(alpha: 0.14),
            shape: BoxShape.circle,
          ),
          child: Icon(icon, size: 34, color: iconColor),
        ),
        title: Text(title, textAlign: TextAlign.center, style: const TextStyle(fontWeight: FontWeight.w700)),
        content: Text(message, textAlign: TextAlign.center, style: const TextStyle(height: 1.4)),
        actionsAlignment: MainAxisAlignment.center,
        actions: [
          SizedBox(
            width: 120,
            child: FilledButton(
              onPressed: () => Navigator.of(ctx).pop(),
              child: const Text('OK'),
            ),
          ),
        ],
      ),
    );
  }
}
