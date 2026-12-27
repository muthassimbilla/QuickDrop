import 'dart:async';
import 'dart:io';
import 'package:file_picker/file_picker.dart';
import 'package:flutter/material.dart';
import '../models/models.dart';
import '../services/device_store.dart';
import '../services/transfer_service.dart';
import '../widgets/app_dialog.dart';
import 'device_detail_screen.dart';
import 'qr_scan_screen.dart';

class DevicesScreen extends StatefulWidget {
  final DeviceStore store;
  final TransferService transferService;
  final VoidCallback onOpenTransfers;

  const DevicesScreen({
    super.key,
    required this.store,
    required this.transferService,
    required this.onOpenTransfers,
  });

  @override
  State<DevicesScreen> createState() => _DevicesScreenState();
}

class _DevicesScreenState extends State<DevicesScreen> {
  Timer? _statusTimer;

  @override
  void initState() {
    super.initState();
    widget.transferService.refreshOnlineStatuses();
    _statusTimer = Timer.periodic(
      const Duration(seconds: 5),
      (_) => widget.transferService.refreshOnlineStatuses(),
    );
  }

  @override
  void dispose() {
    _statusTimer?.cancel();
    super.dispose();
  }

  Future<void> _scanQr() async {
    final result = await Navigator.of(context).push<SavedDevice>(
      MaterialPageRoute(builder: (_) => QrScanScreen(transferService: widget.transferService)),
    );
    if (result != null && mounted) {
      _openDevice(result);
    }
  }

  Future<void> _manualConnectDialog() async {
    final ipCtrl = TextEditingController();
    final portCtrl = TextEditingController(text: '53317');
    final tokenCtrl = TextEditingController();
    try {
    final submitted = await showDialog<bool>(
      context: context,
      barrierDismissible: false,
      builder: (ctx) => AlertDialog(
        shape: RoundedRectangleBorder(borderRadius: BorderRadius.circular(24)),
        icon: Icon(Icons.link_rounded, size: 34, color: Theme.of(ctx).colorScheme.primary),
        title: const Text('Manual PC Connect', textAlign: TextAlign.center, style: TextStyle(fontWeight: FontWeight.w700)),
        content: SingleChildScrollView(
          child: Column(
            mainAxisSize: MainAxisSize.min,
            children: [
              const Text(
                'Enter the IP Address & Pair Code shown in the QuickDrop PC QR window.',
                textAlign: TextAlign.center,
                style: TextStyle(fontSize: 12.5),
              ),
              const SizedBox(height: 14),
              TextField(
                controller: ipCtrl,
                decoration: const InputDecoration(
                  labelText: 'PC IP Address',
                  hintText: 'e.g. 192.168.1.5',
                  border: OutlineInputBorder(),
                ),
                keyboardType: const TextInputType.numberWithOptions(decimal: true),
              ),
              const SizedBox(height: 10),
              TextField(
                controller: portCtrl,
                decoration: const InputDecoration(
                  labelText: 'Port',
                  border: OutlineInputBorder(),
                ),
                keyboardType: TextInputType.number,
              ),
              const SizedBox(height: 10),
              TextField(
                controller: tokenCtrl,
                decoration: const InputDecoration(
                  labelText: 'Pair Code / Token',
                  border: OutlineInputBorder(),
                ),
              ),
            ],
          ),
        ),
        actionsAlignment: MainAxisAlignment.center,
        actions: [
          OutlinedButton(onPressed: () => Navigator.pop(ctx, false), child: const Text('Cancel')),
          const SizedBox(width: 8),
          FilledButton(onPressed: () => Navigator.pop(ctx, true), child: const Text('Connect')),
        ],
      ),
    );

    if (submitted != true || !mounted) return;
    final ip = ipCtrl.text.trim();
    final port = int.tryParse(portCtrl.text.trim()) ?? 53317;
    final token = tokenCtrl.text.trim();
    if (ip.isEmpty || token.isEmpty) {
      await AppDialog.warning(
        context,
        title: 'Missing Details',
        message: 'Please enter both the PC IP Address and Pair Code.',
      );
      return;
    }

    try {
      final dev = await widget.transferService.pairManually(ip: ip, port: port, pairToken: token);
      if (!mounted) return;
      await AppDialog.success(
        context,
        title: 'PC Connected',
        message: 'Successfully connected to ${dev.name} (${dev.ip}).',
      );
      if (mounted) _openDevice(dev);
    } catch (e) {
      if (!mounted) return;
      await AppDialog.error(
        context,
        title: 'Connection Failed',
        message: e.toString().replaceFirst('Exception: ', ''),
      );
    }
    } finally {
      ipCtrl.dispose();
      portCtrl.dispose();
      tokenCtrl.dispose();
    }
  }

  Future<void> _broadcastFiles() async {
    final res = await FilePicker.platform.pickFiles(allowMultiple: true);
    if (res == null || res.files.isEmpty) return;
    final files = res.paths.whereType<String>().map((p) => File(p)).toList();
    if (files.isEmpty) return;
    try {
      final count = await widget.transferService.broadcastFiles(files);
      if (!mounted) return;
      widget.onOpenTransfers();
      await AppDialog.success(
        context,
        title: 'Broadcast Started',
        message: 'Sending ${files.length} file(s) to $count online devices in parallel.',
      );
    } catch (e) {
      if (!mounted) return;
      await AppDialog.error(context, title: 'Broadcast Failed', message: e.toString().replaceFirst('Exception: ', ''));
    }
  }

  Future<void> _broadcastText() async {
    final ctrl = TextEditingController();
    try {
      final ok = await showDialog<bool>(
        context: context,
        barrierDismissible: false,
        builder: (ctx) => AlertDialog(
          shape: RoundedRectangleBorder(borderRadius: BorderRadius.circular(20)),
          title: const Text('Broadcast Text to All Online', style: TextStyle(fontSize: 16, fontWeight: FontWeight.w700)),
          content: TextField(
            controller: ctrl,
            maxLines: 4,
            decoration: const InputDecoration(
              hintText: 'Type text or link to send to all online devices...',
              border: OutlineInputBorder(),
            ),
          ),
          actions: [
            OutlinedButton(onPressed: () => Navigator.pop(ctx, false), child: const Text('Cancel')),
            FilledButton(onPressed: () => Navigator.pop(ctx, true), child: const Text('Send All')),
          ],
        ),
      );
      if (ok != true || !mounted) return;
      final txt = ctrl.text.trim();
      if (txt.isEmpty) return;
      final count = await widget.transferService.broadcastText(txt);
      if (!mounted) return;
      await AppDialog.success(context, title: 'Text Broadcast Sent', message: 'Delivered to $count online devices.');
    } catch (e) {
      if (!mounted) return;
      await AppDialog.error(context, title: 'Broadcast Failed', message: e.toString().replaceFirst('Exception: ', ''));
    } finally {
      ctrl.dispose();
    }
  }

  void _openDevice(SavedDevice d) {
    Navigator.of(context).push(
      MaterialPageRoute(
        builder: (_) => DeviceDetailScreen(
          deviceId: d.id,
          store: widget.store,
          transferService: widget.transferService,
          onOpenTransfers: widget.onOpenTransfers,
        ),
      ),
    );
  }

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;

    return AnimatedBuilder(
      animation: widget.store,
      builder: (context, _) {
        return RefreshIndicator(
          onRefresh: widget.transferService.refreshOnlineStatuses,
          child: ListView(
            padding: const EdgeInsets.fromLTRB(16, 12, 16, 100),
            children: [
              // Pending Manual Transfer Approvals
              if (widget.store.pendingApprovals.isNotEmpty) ...[
                ...widget.store.pendingApprovals.map((a) => Card(
                      color: cs.tertiaryContainer,
                      shape: RoundedRectangleBorder(borderRadius: BorderRadius.circular(22)),
                      margin: const EdgeInsets.only(bottom: 12),
                      child: Padding(
                        padding: const EdgeInsets.all(16),
                        child: Column(
                          crossAxisAlignment: CrossAxisAlignment.start,
                          children: [
                            Text(
                              'Incoming Transfer from ${a.deviceName}',
                              style: TextStyle(fontWeight: FontWeight.w700, color: cs.onTertiaryContainer),
                            ),
                            const SizedBox(height: 4),
                            Text(a.fileName, style: TextStyle(color: cs.onTertiaryContainer)),
                            const SizedBox(height: 12),
                            Row(
                              mainAxisAlignment: MainAxisAlignment.end,
                              children: [
                                OutlinedButton(onPressed: () => a.decide(false), child: const Text('Decline')),
                                const SizedBox(width: 10),
                                FilledButton(onPressed: () => a.decide(true), child: const Text('Accept')),
                              ],
                            ),
                          ],
                        ),
                      ),
                    )),
              ],

              // Compact IDM-Style Top Action Ribbon (Scan QR / Manual IP / Refresh)
              Container(
                padding: const EdgeInsets.all(8),
                decoration: BoxDecoration(
                  color: cs.surfaceContainerLow,
                  borderRadius: BorderRadius.circular(12),
                  border: Border.all(color: cs.outlineVariant),
                ),
                child: Row(
                  children: [
                    Expanded(
                      child: FilledButton.icon(
                        onPressed: _scanQr,
                        icon: const Icon(Icons.qr_code_scanner_rounded, size: 17),
                        label: const Text('Scan QR', style: TextStyle(fontSize: 12.5, fontWeight: FontWeight.w700)),
                        style: FilledButton.styleFrom(
                          padding: const EdgeInsets.symmetric(vertical: 10),
                          shape: RoundedRectangleBorder(borderRadius: BorderRadius.circular(8)),
                        ),
                      ),
                    ),
                    const SizedBox(width: 8),
                    Expanded(
                      child: OutlinedButton.icon(
                        onPressed: _manualConnectDialog,
                        icon: const Icon(Icons.link_rounded, size: 17),
                        label: const Text('Manual IP', style: TextStyle(fontSize: 12.5, fontWeight: FontWeight.w700)),
                        style: OutlinedButton.styleFrom(
                          padding: const EdgeInsets.symmetric(vertical: 10),
                          shape: RoundedRectangleBorder(borderRadius: BorderRadius.circular(8)),
                        ),
                      ),
                    ),
                    const SizedBox(width: 8),
                    SizedBox(
                      height: 40,
                      width: 42,
                      child: OutlinedButton(
                        onPressed: widget.transferService.refreshOnlineStatuses,
                        style: OutlinedButton.styleFrom(
                          padding: EdgeInsets.zero,
                          shape: RoundedRectangleBorder(borderRadius: BorderRadius.circular(8)),
                        ),
                        child: const Icon(Icons.refresh_rounded, size: 19),
                      ),
                    ),
                  ],
                ),
              ),
              const SizedBox(height: 10),
              // Compact Live Status Bar (mirrors PC bottom status bar)
              Container(
                padding: const EdgeInsets.symmetric(horizontal: 12, vertical: 7),
                decoration: BoxDecoration(
                  color: cs.surfaceContainerLow,
                  borderRadius: BorderRadius.circular(8),
                  border: Border.all(color: cs.outlineVariant),
                ),
                child: Row(
                  children: [
                    Container(
                      width: 8,
                      height: 8,
                      decoration: BoxDecoration(
                        shape: BoxShape.circle,
                        color: widget.store.devices.any((d) => d.isOnline) ? cs.secondary : cs.onSurfaceVariant,
                      ),
                    ),
                    const SizedBox(width: 8),
                    Text(
                      'Online PCs: ${widget.store.devices.where((d) => d.isOnline).length} / ${widget.store.devices.length}',
                      style: TextStyle(fontSize: 12, fontWeight: FontWeight.w700, color: cs.onSurface),
                    ),
                    const Spacer(),
                    Text(
                      'Wi-Fi / Hotspot / USB',
                      style: TextStyle(fontSize: 11, color: cs.onSurfaceVariant),
                    ),
                  ],
                ),
              ),
              if (widget.store.devices.where((d) => d.isOnline).length >= 2) ...[
                const SizedBox(height: 8),
                Container(
                  padding: const EdgeInsets.symmetric(horizontal: 10, vertical: 7),
                  decoration: BoxDecoration(
                    color: cs.primary.withValues(alpha: 0.10),
                    borderRadius: BorderRadius.circular(10),
                    border: Border.all(color: cs.primary.withValues(alpha: 0.28)),
                  ),
                  child: Row(
                    children: [
                      Icon(Icons.campaign_rounded, size: 17, color: cs.primary),
                      const SizedBox(width: 7),
                      Expanded(
                        child: Text(
                          'Broadcast (${widget.store.devices.where((d) => d.isOnline).length} Online)',
                          style: TextStyle(fontSize: 12, fontWeight: FontWeight.w700, color: cs.primary),
                          overflow: TextOverflow.ellipsis,
                        ),
                      ),
                      SizedBox(
                        height: 28,
                        child: FilledButton(
                          onPressed: _broadcastFiles,
                          style: FilledButton.styleFrom(
                            padding: const EdgeInsets.symmetric(horizontal: 10),
                            minimumSize: Size.zero,
                            shape: RoundedRectangleBorder(borderRadius: BorderRadius.circular(7)),
                          ),
                          child: const Text('Files', style: TextStyle(fontSize: 11.5, fontWeight: FontWeight.w700)),
                        ),
                      ),
                      const SizedBox(width: 6),
                      SizedBox(
                        height: 28,
                        child: OutlinedButton(
                          onPressed: _broadcastText,
                          style: OutlinedButton.styleFrom(
                            padding: const EdgeInsets.symmetric(horizontal: 10),
                            minimumSize: Size.zero,
                            shape: RoundedRectangleBorder(borderRadius: BorderRadius.circular(7)),
                          ),
                          child: const Text('Text', style: TextStyle(fontSize: 11.5, fontWeight: FontWeight.w700)),
                        ),
                      ),
                    ],
                  ),
                ),
              ],
              const SizedBox(height: 14),

              Row(
                mainAxisAlignment: MainAxisAlignment.spaceBetween,
                children: [
                  Text(
                    'PAIRED DEVICES (${widget.store.devices.length})',
                    style: TextStyle(fontSize: 11.5, fontWeight: FontWeight.w800, letterSpacing: 1.1, color: cs.onSurfaceVariant),
                  ),
                  if (widget.store.devices.isNotEmpty)
                    Text('Tap a device to open', style: TextStyle(fontSize: 11.5, color: cs.onSurfaceVariant)),
                ],
              ),
              const SizedBox(height: 10),

              if (widget.store.devices.isEmpty)
                Container(
                  padding: const EdgeInsets.all(22),
                  decoration: BoxDecoration(
                    color: cs.surfaceContainerLow,
                    borderRadius: BorderRadius.circular(22),
                    border: Border.all(color: cs.outlineVariant.withValues(alpha: 0.55)),
                  ),
                  child: Column(
                    children: [
                      Icon(Icons.devices_other_rounded, color: cs.onSurfaceVariant, size: 36),
                      const SizedBox(height: 10),
                      const Text('No Paired Devices Yet', style: TextStyle(fontWeight: FontWeight.w700, fontSize: 15)),
                      const SizedBox(height: 4),
                      Text(
                        'Tap "Scan QR" or "Manual IP" above to connect your PC.',
                        textAlign: TextAlign.center,
                        style: TextStyle(color: cs.onSurfaceVariant, fontSize: 13),
                      ),
                    ],
                  ),
                )
              else
                ...widget.store.devices.map((d) {
                  final statusColor = d.needsRepair
                      ? Colors.amber.shade700
                      : (d.isOnline ? Colors.green : Colors.grey);
                  final statusLabel = d.needsRepair
                      ? 'Re-Pair'
                      : (d.isOnline ? 'Online' : 'Offline');

                  return Container(
                    margin: const EdgeInsets.only(bottom: 10),
                    decoration: BoxDecoration(
                      color: cs.surfaceContainerLow,
                      borderRadius: BorderRadius.circular(22),
                      border: Border.all(color: cs.outlineVariant.withValues(alpha: 0.55)),
                    ),
                    child: InkWell(
                      borderRadius: BorderRadius.circular(22),
                      onTap: () => _openDevice(d),
                      child: Padding(
                        padding: const EdgeInsets.symmetric(horizontal: 14, vertical: 14),
                        child: Row(
                          children: [
                            CircleAvatar(
                              radius: 22,
                              backgroundColor: cs.primaryContainer,
                              foregroundColor: cs.onPrimaryContainer,
                              child: Icon(d.deviceType == 'pc' ? Icons.computer_rounded : Icons.smartphone_rounded),
                            ),
                            const SizedBox(width: 13),
                            Expanded(
                              child: Column(
                                crossAxisAlignment: CrossAxisAlignment.start,
                                children: [
                                  Text(
                                    d.name,
                                    style: const TextStyle(fontWeight: FontWeight.w700, fontSize: 15.5),
                                    overflow: TextOverflow.ellipsis,
                                  ),
                                  const SizedBox(height: 2),
                                  Text('${d.ip}:${d.port}', style: TextStyle(fontSize: 12, color: cs.onSurfaceVariant)),
                                ],
                              ),
                            ),
                            Container(
                              padding: const EdgeInsets.symmetric(horizontal: 10, vertical: 5),
                              decoration: BoxDecoration(
                                color: statusColor.withValues(alpha: 0.14),
                                borderRadius: BorderRadius.circular(20),
                              ),
                              child: Row(
                                mainAxisSize: MainAxisSize.min,
                                children: [
                                  Container(width: 7, height: 7, decoration: BoxDecoration(shape: BoxShape.circle, color: statusColor)),
                                  const SizedBox(width: 5),
                                  Text(statusLabel, style: TextStyle(fontSize: 11.5, fontWeight: FontWeight.w700, color: statusColor)),
                                ],
                              ),
                            ),
                            const SizedBox(width: 6),
                            Icon(Icons.chevron_right_rounded, color: cs.onSurfaceVariant),
                          ],
                        ),
                      ),
                    ),
                  );
                }),
            ],
          ),
        );
      },
    );
  }
}
