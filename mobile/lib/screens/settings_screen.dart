import 'dart:io';
import 'package:flutter/material.dart';
import 'package:permission_handler/permission_handler.dart';
import '../services/device_store.dart';
import '../services/native_bridge.dart';
import '../services/transfer_service.dart';
import '../widgets/app_dialog.dart';

class SettingsScreen extends StatefulWidget {
  final DeviceStore store;
  final TransferService transferService;
  const SettingsScreen({super.key, required this.store, required this.transferService});

  @override
  State<SettingsScreen> createState() => _SettingsScreenState();
}

class _SettingsScreenState extends State<SettingsScreen> with WidgetsBindingObserver {
  bool _batteryExempt = true;

  @override
  void initState() {
    super.initState();
    WidgetsBinding.instance.addObserver(this);
    _checkBatteryStatus();
  }

  @override
  void dispose() {
    WidgetsBinding.instance.removeObserver(this);
    super.dispose();
  }

  @override
  void didChangeAppLifecycleState(AppLifecycleState state) {
    if (state == AppLifecycleState.resumed) {
      _checkBatteryStatus();
    }
  }

  Future<void> _checkBatteryStatus() async {
    if (!Platform.isAndroid) return;
    final granted = await Permission.ignoreBatteryOptimizations.isGranted;
    if (mounted) {
      setState(() {
        _batteryExempt = granted;
      });
    }
  }

  Future<void> _editDeviceName() async {
    final ctrl = TextEditingController(text: widget.store.settings.deviceName);
    final saved = await showDialog<bool>(
      context: context,
      barrierDismissible: false,
      builder: (ctx) => AlertDialog(
        shape: RoundedRectangleBorder(borderRadius: BorderRadius.circular(24)),
        icon: Icon(Icons.badge_rounded, size: 32, color: Theme.of(ctx).colorScheme.primary),
        title: const Text('Device Display Name', textAlign: TextAlign.center, style: TextStyle(fontWeight: FontWeight.w700)),
        content: TextField(
          controller: ctrl,
          autofocus: true,
          decoration: const InputDecoration(
            labelText: 'Phone Name',
            hintText: 'e.g. My Android Phone',
            border: OutlineInputBorder(),
          ),
        ),
        actionsAlignment: MainAxisAlignment.center,
        actions: [
          OutlinedButton(onPressed: () => Navigator.pop(ctx, false), child: const Text('Cancel')),
          const SizedBox(width: 8),
          FilledButton(onPressed: () => Navigator.pop(ctx, true), child: const Text('Save')),
        ],
      ),
    );
    if (saved == true && ctrl.text.trim().isNotEmpty) {
      widget.store.settings.deviceName = ctrl.text.trim();
      await widget.store.saveSettings();
      if (mounted) {
        await AppDialog.success(
          context,
          title: 'Device Name Updated',
          message: 'Your phone will now appear as "${widget.store.settings.deviceName}".',
        );
      }
    }
  }

  Future<void> _requestBatteryExemption() async {
    final status = await Permission.ignoreBatteryOptimizations.request();
    await _checkBatteryStatus();
    if (!mounted) return;
    if (status.isGranted || _batteryExempt) {
      await AppDialog.success(
        context,
        title: 'Battery Optimization Disabled',
        message: 'Unrestricted background mode is enabled for uninterrupted multi-hour transfers.',
      );
    } else {
      await AppDialog.warning(
        context,
        title: 'Battery Exemption Needed',
        message: 'Allow unrestricted battery usage in Android Settings for long background transfers.',
      );
    }
  }

  Future<void> _checkUpdates() async {
    bool started = false;
    bool checking = true;
    Map<String, dynamic>? info;
    String? errMsg;

    await showDialog<void>(
      context: context,
      barrierDismissible: false,
      builder: (ctx) {
        return StatefulBuilder(
          builder: (ctx, setDlgState) {
            Future<void> runCheck() async {
              setDlgState(() {
                checking = true;
                info = null;
                errMsg = null;
              });
              try {
                final res = await widget.transferService.checkGitHubUpdate();
                if (!ctx.mounted) return;
                setDlgState(() {
                  checking = false;
                  info = res;
                });
              } catch (e) {
                if (!ctx.mounted) return;
                setDlgState(() {
                  checking = false;
                  errMsg = e.toString().replaceFirst('Exception: ', '');
                });
              }
            }

            if (!started) {
              started = true;
              Future.microtask(runCheck);
            }

            final cs = Theme.of(ctx).colorScheme;
            final avail = info?['update_available'] == true;
            final url = (info?['url'] ?? '').toString();
            final latest = (info?['latest'] ?? '').toString();
            final msg = (info?['message'] ?? 'You are running the latest version.').toString();

            return AlertDialog(
              shape: RoundedRectangleBorder(borderRadius: BorderRadius.circular(22)),
              contentPadding: const EdgeInsets.fromLTRB(22, 22, 22, 16),
              content: Column(
                mainAxisSize: MainAxisSize.min,
                children: [
                  ClipRRect(
                    borderRadius: BorderRadius.circular(14),
                    child: Image.asset('assets/logo.png', width: 54, height: 54, fit: BoxFit.cover),
                  ),
                  const SizedBox(height: 14),
                  if (checking) ...[
                    SizedBox(
                      width: 26,
                      height: 26,
                      child: CircularProgressIndicator(strokeWidth: 2.8, color: cs.primary),
                    ),
                    const SizedBox(height: 12),
                    const Text(
                      'Checking for Updates...',
                      textAlign: TextAlign.center,
                      style: TextStyle(fontSize: 16, fontWeight: FontWeight.w800),
                    ),
                    const SizedBox(height: 6),
                    Text(
                      'Checking GitHub Releases for the latest QuickDrop LAN APK.',
                      textAlign: TextAlign.center,
                      style: TextStyle(fontSize: 12.5, color: cs.onSurfaceVariant),
                    ),
                  ] else if (errMsg != null) ...[
                    Container(
                      padding: const EdgeInsets.all(8),
                      decoration: BoxDecoration(
                        color: Colors.redAccent.withValues(alpha: 0.14),
                        shape: BoxShape.circle,
                      ),
                      child: const Icon(Icons.error_outline_rounded, color: Colors.redAccent, size: 24),
                    ),
                    const SizedBox(height: 10),
                    const Text('Update Check Failed', style: TextStyle(fontSize: 16, fontWeight: FontWeight.w800)),
                    const SizedBox(height: 6),
                    Text(errMsg!, textAlign: TextAlign.center, style: TextStyle(fontSize: 12.5, color: cs.onSurfaceVariant)),
                  ] else if (avail && url.isNotEmpty) ...[
                    Container(
                      padding: const EdgeInsets.symmetric(horizontal: 10, vertical: 4),
                      decoration: BoxDecoration(
                        color: cs.primary.withValues(alpha: 0.14),
                        borderRadius: BorderRadius.circular(99),
                      ),
                      child: Text(
                        'NEW $latest',
                        style: TextStyle(fontSize: 11.5, fontWeight: FontWeight.w800, color: cs.primary),
                      ),
                    ),
                    const SizedBox(height: 10),
                    const Text('Update Available', style: TextStyle(fontSize: 16, fontWeight: FontWeight.w800)),
                    const SizedBox(height: 6),
                    Text(msg, textAlign: TextAlign.center, style: TextStyle(fontSize: 12.5, color: cs.onSurfaceVariant)),
                  ] else ...[
                    Container(
                      padding: const EdgeInsets.all(8),
                      decoration: BoxDecoration(
                        color: const Color(0xFF30D158).withValues(alpha: 0.15),
                        shape: BoxShape.circle,
                      ),
                      child: const Icon(Icons.check_rounded, color: Color(0xFF30D158), size: 24),
                    ),
                    const SizedBox(height: 10),
                    const Text('QuickDrop is Up to Date', style: TextStyle(fontSize: 16, fontWeight: FontWeight.w800)),
                    const SizedBox(height: 6),
                    Text(msg, textAlign: TextAlign.center, style: TextStyle(fontSize: 12.5, color: cs.onSurfaceVariant)),
                  ],
                ],
              ),
              actionsAlignment: MainAxisAlignment.center,
              actions: [
                if (checking)
                  OutlinedButton(onPressed: () => Navigator.pop(ctx), child: const Text('Cancel'))
                else if (errMsg != null) ...[
                  OutlinedButton(onPressed: () => Navigator.pop(ctx), child: const Text('Close')),
                  const SizedBox(width: 8),
                  FilledButton(onPressed: runCheck, child: const Text('Retry')),
                ] else if (avail && url.isNotEmpty) ...[
                  OutlinedButton(onPressed: () => Navigator.pop(ctx), child: const Text('Later')),
                  const SizedBox(width: 8),
                  FilledButton(
                    onPressed: () async {
                      Navigator.pop(ctx);
                      await NativeBridge.openUrl(url);
                    },
                    child: const Text('Download APK'),
                  ),
                ] else
                  FilledButton(onPressed: () => Navigator.pop(ctx), child: const Text('Done')),
              ],
            );
          },
        );
      },
    );
  }

  Widget _themePillOption(ColorScheme cs, String value, String label, String current, VoidCallback onTap) {
    final active = value == current;
    return Expanded(
      child: GestureDetector(
        onTap: onTap,
        behavior: HitTestBehavior.opaque,
        child: AnimatedContainer(
          duration: const Duration(milliseconds: 180),
          height: 32,
          alignment: Alignment.center,
          decoration: BoxDecoration(
            color: active ? cs.primary : Colors.transparent,
            borderRadius: BorderRadius.circular(9),
          ),
          child: Text(
            label,
            maxLines: 1,
            softWrap: false,
            overflow: TextOverflow.fade,
            style: TextStyle(
              fontSize: 12.5,
              fontWeight: active ? FontWeight.w700 : FontWeight.w600,
              color: active ? Colors.white : cs.onSurfaceVariant,
            ),
          ),
        ),
      ),
    );
  }

  Widget _sectionHeader(ColorScheme cs, String title) {
    return Padding(
      padding: const EdgeInsets.only(left: 4, bottom: 8),
      child: Text(
        title,
        style: TextStyle(fontSize: 11.5, fontWeight: FontWeight.w800, letterSpacing: 1.1, color: cs.primary),
      ),
    );
  }

  Widget _card(ColorScheme cs, List<Widget> children) {
    return Container(
      decoration: BoxDecoration(
        color: cs.surfaceContainerLow,
        borderRadius: BorderRadius.circular(18),
        border: Border.all(color: cs.outlineVariant.withValues(alpha: 0.7)),
      ),
      child: Column(children: children),
    );
  }

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    const appVer = String.fromEnvironment('APP_VERSION', defaultValue: 'v1.6.10');
    return AnimatedBuilder(
      animation: widget.store,
      builder: (context, _) {
        final s = widget.store.settings;
        return ListView(
          padding: const EdgeInsets.fromLTRB(16, 12, 16, 100),
          children: [
            _sectionHeader(cs, 'DEVICE IDENTITY'),
            _card(cs, [
              ListTile(
                contentPadding: const EdgeInsets.symmetric(horizontal: 16, vertical: 6),
                leading: Container(
                  padding: const EdgeInsets.all(10),
                  decoration: BoxDecoration(
                    color: cs.primaryContainer,
                    borderRadius: BorderRadius.circular(14),
                  ),
                  child: Icon(Icons.smartphone_rounded, color: cs.onPrimaryContainer),
                ),
                title: const Text('Device Display Name', style: TextStyle(fontWeight: FontWeight.w700, fontSize: 14.5)),
                subtitle: Text(s.deviceName, style: TextStyle(color: cs.primary, fontWeight: FontWeight.w600)),
                trailing: FilledButton.tonal(
                  onPressed: _editDeviceName,
                  child: const Text('Edit'),
                ),
              ),
            ]),
            const SizedBox(height: 18),

            _sectionHeader(cs, 'APPEARANCE'),
            Container(
              decoration: BoxDecoration(
                color: cs.surfaceContainerLow,
                borderRadius: BorderRadius.circular(16),
                border: Border.all(color: cs.outlineVariant.withValues(alpha: 0.7)),
              ),
              padding: const EdgeInsets.symmetric(horizontal: 14, vertical: 10),
              child: Row(
                children: [
                  const Text('Theme', style: TextStyle(fontWeight: FontWeight.w700, fontSize: 14)),
                  const SizedBox(width: 14),
                  Expanded(
                    child: Container(
                      padding: const EdgeInsets.all(3),
                      decoration: BoxDecoration(
                        color: cs.surfaceContainerHigh,
                        borderRadius: BorderRadius.circular(11),
                      ),
                      child: Row(
                        children: [
                          _themePillOption(cs, 'system', 'System', s.themeMode, () {
                            s.themeMode = 'system';
                            widget.store.saveSettings();
                          }),
                          _themePillOption(cs, 'light', 'Light', s.themeMode, () {
                            s.themeMode = 'light';
                            widget.store.saveSettings();
                          }),
                          _themePillOption(cs, 'dark', 'Dark', s.themeMode, () {
                            s.themeMode = 'dark';
                            widget.store.saveSettings();
                          }),
                        ],
                      ),
                    ),
                  ),
                ],
              ),
            ),
            const SizedBox(height: 14),

            _sectionHeader(cs, 'TRANSFERS & STORAGE'),
            _card(cs, [
              SwitchListTile(
                title: const Text('Global Auto-Accept', style: TextStyle(fontWeight: FontWeight.w600, fontSize: 14)),
                subtitle: const Text('Accept files from trusted devices automatically', style: TextStyle(fontSize: 12)),
                value: s.globalAutoAccept,
                onChanged: (v) {
                  s.globalAutoAccept = v;
                  widget.store.saveSettings();
                },
              ),
              const Divider(height: 1, indent: 16, endIndent: 16),
              SwitchListTile(
                title: const Text('Auto-Organize Files', style: TextStyle(fontWeight: FontWeight.w600, fontSize: 14)),
                subtitle: const Text('Sort Photos, Videos, Documents & Programs', style: TextStyle(fontSize: 12)),
                value: s.autoOrganize,
                onChanged: (v) {
                  s.autoOrganize = v;
                  widget.store.saveSettings();
                },
              ),
              const Divider(height: 1, indent: 16, endIndent: 16),
              SwitchListTile(
                title: const Text('Always-On Background Service', style: TextStyle(fontWeight: FontWeight.w600, fontSize: 14)),
                subtitle: const Text('Optional persistent notification to receive when app is closed', style: TextStyle(fontSize: 12)),
                value: s.backgroundReceiverService,
                onChanged: (v) async {
                  s.backgroundReceiverService = v;
                  await widget.store.saveSettings();
                  if (v) {
                    await NativeBridge.startBackgroundService();
                  } else {
                    await NativeBridge.stopBackgroundService();
                  }
                },
              ),
              const Divider(height: 1, indent: 16, endIndent: 16),
              SwitchListTile(
                title: const Text('Keep Awake During Transfers', style: TextStyle(fontWeight: FontWeight.w600, fontSize: 14)),
                subtitle: const Text('Prevent sleep during large multi-GB transfers', style: TextStyle(fontSize: 12)),
                value: s.keepAwake,
                onChanged: (v) {
                  s.keepAwake = v;
                  widget.store.saveSettings();
                },
              ),
              if (!_batteryExempt) ...[
                const Divider(height: 1, indent: 16, endIndent: 16),
                ListTile(
                  leading: Icon(Icons.battery_saver_rounded, color: cs.primary),
                  title: const Text('Battery Optimization', style: TextStyle(fontWeight: FontWeight.w600, fontSize: 14)),
                  subtitle: const Text('Allow unrestricted background transfers', style: TextStyle(fontSize: 12)),
                  trailing: FilledButton.tonal(
                    onPressed: _requestBatteryExemption,
                    child: const Text('Allow'),
                  ),
                ),
              ],
            ]),
            const SizedBox(height: 18),

            _sectionHeader(cs, 'CLIPBOARD & LINKS'),
            _card(cs, [
              SwitchListTile(
                title: const Text('Auto Two-Way Clipboard Sync', style: TextStyle(fontWeight: FontWeight.w600, fontSize: 14)),
                subtitle: const Text('Automatically sync copied text with online PCs', style: TextStyle(fontSize: 12)),
                value: s.autoSyncClipboard,
                onChanged: (v) {
                  s.autoSyncClipboard = v;
                  widget.store.saveSettings();
                },
              ),
              const Divider(height: 1, indent: 16, endIndent: 16),
              SwitchListTile(
                title: const Text('Confirm Before Sending Clipboard', style: TextStyle(fontWeight: FontWeight.w600, fontSize: 14)),
                subtitle: const Text('Show preview popup before manual clipboard send', style: TextStyle(fontSize: 12)),
                value: s.confirmBeforeClipboardSend,
                onChanged: (v) {
                  s.confirmBeforeClipboardSend = v;
                  widget.store.saveSettings();
                },
              ),
              const Divider(height: 1, indent: 16, endIndent: 16),
              SwitchListTile(
                title: const Text('Auto-Copy Received Clipboard', style: TextStyle(fontWeight: FontWeight.w600, fontSize: 14)),
                subtitle: const Text('Copy incoming text & images directly to clipboard', style: TextStyle(fontSize: 12)),
                value: s.autoCopyText,
                onChanged: (v) {
                  s.autoCopyText = v;
                  widget.store.saveSettings();
                },
              ),
              const Divider(height: 1, indent: 16, endIndent: 16),
              SwitchListTile(
                title: const Text('Auto-Open Received Links', style: TextStyle(fontWeight: FontWeight.w600, fontSize: 14)),
                subtitle: const Text('Open incoming http/https URLs directly in browser', style: TextStyle(fontSize: 12)),
                value: s.autoOpenLinks,
                onChanged: (v) {
                  s.autoOpenLinks = v;
                  widget.store.saveSettings();
                },
              ),
              const Divider(height: 1, indent: 16, endIndent: 16),
              SwitchListTile(
                title: const Text('Save Clipboard History Vault', style: TextStyle(fontWeight: FontWeight.w600, fontSize: 14)),
                subtitle: const Text('Keep last 30 sent & received clipboard items', style: TextStyle(fontSize: 12)),
                value: s.saveClipboardHistory,
                onChanged: (v) {
                  s.saveClipboardHistory = v;
                  widget.store.saveSettings();
                },
              ),
            ]),
            const SizedBox(height: 18),

            _sectionHeader(cs, 'UPDATES & ABOUT'),
            _card(cs, [
              ListTile(
                contentPadding: const EdgeInsets.symmetric(horizontal: 16, vertical: 4),
                leading: Container(
                  padding: const EdgeInsets.all(9),
                  decoration: BoxDecoration(
                    color: cs.primaryContainer,
                    borderRadius: BorderRadius.circular(12),
                  ),
                  child: Icon(Icons.system_update_rounded, color: cs.onPrimaryContainer, size: 22),
                ),
                title: const Text('Software Updates (GitHub)', style: TextStyle(fontWeight: FontWeight.w700, fontSize: 14)),
                subtitle: Text('QuickDrop LAN Mobile $appVer', style: TextStyle(fontSize: 12, color: cs.onSurfaceVariant)),
                trailing: FilledButton.tonal(
                  onPressed: _checkUpdates,
                  child: const Text('Check'),
                ),
              ),
            ]),
          ],
        );
      },
    );
  }
}
