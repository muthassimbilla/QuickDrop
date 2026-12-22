import 'dart:convert';
import 'package:flutter/material.dart';
import 'package:mobile_scanner/mobile_scanner.dart';
import '../services/transfer_service.dart';
import '../widgets/app_dialog.dart';

class QrScanScreen extends StatefulWidget {
  final TransferService transferService;
  const QrScanScreen({super.key, required this.transferService});

  @override
  State<QrScanScreen> createState() => _QrScanScreenState();
}

class _QrScanScreenState extends State<QrScanScreen> {
  late final MobileScannerController _controller;
  bool _busy = false;
  bool _torchOn = false;

  @override
  void initState() {
    super.initState();
    _controller = MobileScannerController(
      detectionSpeed: DetectionSpeed.noDuplicates,
      facing: CameraFacing.back,
      formats: const [BarcodeFormat.qrCode],
    );
  }

  @override
  void dispose() {
    _controller.dispose();
    super.dispose();
  }

  Future<void> _onDetect(BarcodeCapture capture) async {
    if (_busy) return;
    final code = capture.barcodes.firstOrNull?.rawValue;
    if (code == null || code.isEmpty) return;

    setState(() => _busy = true);
    try {
      final dev = await widget.transferService.pairFromQrPayload(code);
      if (!mounted) return;
      await AppDialog.success(
        context,
        title: 'PC Paired Successfully',
        message: 'Connected to ${dev.name} (${dev.ip}). You can now select it in the Devices tab.',
      );
      if (!mounted) return;
      Navigator.of(context).pop(dev);
    } catch (e) {
      if (!mounted) return;
      await AppDialog.error(
        context,
        title: 'Pairing Failed',
        message: e.toString().replaceFirst('Exception: ', ''),
      );
      if (mounted) setState(() => _busy = false);
    }
  }

  Future<void> _manualPairDialog() async {
    final ipCtrl = TextEditingController();
    final portCtrl = TextEditingController(text: '53317');
    final tokenCtrl = TextEditingController();

    final submitted = await showDialog<bool>(
      context: context,
      barrierDismissible: false,
      builder: (ctx) => AlertDialog(
        shape: RoundedRectangleBorder(borderRadius: BorderRadius.circular(20)),
        title: const Text('Manual PC Pairing', style: TextStyle(fontWeight: FontWeight.w700)),
        content: SingleChildScrollView(
          child: Column(
            mainAxisSize: MainAxisSize.min,
            children: [
              TextField(
                controller: ipCtrl,
                decoration: const InputDecoration(
                  labelText: 'PC IP Address',
                  hintText: 'e.g. 192.168.1.5',
                  border: OutlineInputBorder(),
                ),
                keyboardType: TextInputType.number,
              ),
              const SizedBox(height: 12),
              TextField(
                controller: portCtrl,
                decoration: const InputDecoration(
                  labelText: 'Port',
                  border: OutlineInputBorder(),
                ),
                keyboardType: TextInputType.number,
              ),
              const SizedBox(height: 12),
              TextField(
                controller: tokenCtrl,
                decoration: const InputDecoration(
                  labelText: 'Pair Token',
                  border: OutlineInputBorder(),
                ),
              ),
            ],
          ),
        ),
        actions: [
          OutlinedButton(onPressed: () => Navigator.pop(ctx, false), child: const Text('Cancel')),
          FilledButton(onPressed: () => Navigator.pop(ctx, true), child: const Text('Pair')),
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
        message: 'Please enter both the PC IP Address and Pair Token.',
      );
      return;
    }

    setState(() => _busy = true);
    try {
      final payload = jsonEncode({'app': 'QuickDropLAN', 'ips': [ip], 'port': port, 'pair_token': token});
      final dev = await widget.transferService.pairFromQrPayload(payload);
      if (!mounted) return;
      await AppDialog.success(
        context,
        title: 'PC Paired Successfully',
        message: 'Connected to ${dev.name} (${dev.ip}).',
      );
      if (!mounted) return;
      Navigator.of(context).pop(dev);
    } catch (e) {
      if (!mounted) return;
      await AppDialog.error(
        context,
        title: 'Pairing Failed',
        message: e.toString().replaceFirst('Exception: ', ''),
      );
      if (mounted) setState(() => _busy = false);
    }
  }

  @override
  Widget build(BuildContext context) {
    return Scaffold(
      appBar: AppBar(
        title: const Text('Scan PC QR Code'),
        actions: [
          IconButton(
            icon: Icon(_torchOn ? Icons.flash_on_rounded : Icons.flash_off_rounded),
            tooltip: 'Toggle Flash',
            onPressed: () async {
              await _controller.toggleTorch();
              if (mounted) setState(() => _torchOn = !_torchOn);
            },
          ),
          TextButton(
            onPressed: _busy ? null : _manualPairDialog,
            child: const Text('Manual IP'),
          ),
        ],
      ),
      body: Stack(
        children: [
          MobileScanner(
            controller: _controller,
            onDetect: _onDetect,
            errorBuilder: (context, error) {
              final detail = error.errorDetails?.message ?? error.errorCode.name;
              return Center(
                child: Padding(
                  padding: const EdgeInsets.all(24),
                  child: Column(
                    mainAxisSize: MainAxisSize.min,
                    children: [
                      const Icon(Icons.error_outline_rounded, size: 48, color: Colors.redAccent),
                      const SizedBox(height: 12),
                      Text(
                        'Camera Error: $detail',
                        textAlign: TextAlign.center,
                        style: const TextStyle(fontWeight: FontWeight.w600),
                      ),
                      const SizedBox(height: 16),
                      Wrap(
                        spacing: 10,
                        children: [
                          FilledButton(
                            onPressed: () => _controller.start(),
                            child: const Text('Retry Camera'),
                          ),
                          OutlinedButton(
                            onPressed: _manualPairDialog,
                            child: const Text('Manual IP Pair'),
                          ),
                        ],
                      ),
                    ],
                  ),
                ),
              );
            },
          ),
          Center(
            child: Container(
              width: 240,
              height: 240,
              decoration: BoxDecoration(
                border: Border.all(
                  color: Theme.of(context).colorScheme.primary,
                  width: 3,
                ),
                borderRadius: BorderRadius.circular(20),
              ),
            ),
          ),
          Align(
            alignment: Alignment.bottomCenter,
            child: Container(
              width: double.infinity,
              padding: const EdgeInsets.fromLTRB(20, 18, 20, 28),
              decoration: const BoxDecoration(
                color: Colors.black87,
                borderRadius: BorderRadius.vertical(top: Radius.circular(20)),
              ),
              child: _busy
                  ? const Row(
                      mainAxisAlignment: MainAxisAlignment.center,
                      children: [
                        SizedBox(width: 18, height: 18, child: CircularProgressIndicator(strokeWidth: 2)),
                        SizedBox(width: 12),
                        Text('Connecting to PC...', style: TextStyle(color: Colors.white)),
                      ],
                    )
                  : const Text(
                      'Point your camera at the QuickDrop PC Tray QR code',
                      style: TextStyle(color: Colors.white70, fontSize: 13),
                      textAlign: TextAlign.center,
                    ),
            ),
          ),
        ],
      ),
    );
  }
}
