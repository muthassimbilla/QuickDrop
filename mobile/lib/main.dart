import 'dart:async';
import 'dart:io';
import 'package:flutter/material.dart';
import 'package:permission_handler/permission_handler.dart';
import 'screens/home_screen.dart';
import 'screens/settings_screen.dart';
import 'screens/transfers_screen.dart';
import 'services/device_store.dart';
import 'services/local_receiver.dart';
import 'services/notification_service.dart';
import 'services/transfer_service.dart';

void main() {
  WidgetsFlutterBinding.ensureInitialized();
  // Launch UI immediately (zero black screen delay!)
  runApp(const QuickDropRoot());
}

class QuickDropRoot extends StatefulWidget {
  const QuickDropRoot({super.key});

  @override
  State<QuickDropRoot> createState() => _QuickDropRootState();
}

class _QuickDropRootState extends State<QuickDropRoot> {
  final DeviceStore _store = DeviceStore();
  late final TransferService _transferService;
  late final LocalReceiver _receiver;

  @override
  void initState() {
    super.initState();
    _transferService = TransferService(_store);
    _receiver = LocalReceiver(_store, _transferService);
    unawaited(_bootstrapAsync());
  }

  Future<void> _bootstrapAsync() async {
    await _store.init();
    await NotificationService.init();
    await _receiver.start();
    unawaited(_transferService.refreshOnlineStatuses());

    // Prompt essential permissions cleanly on first open
    if (Platform.isAndroid) {
      await [
        Permission.notification,
        Permission.camera,
        Permission.storage,
      ].request();
    }
  }

  ThemeMode _resolveThemeMode(String mode) {
    switch (mode) {
      case 'light':
        return ThemeMode.light;
      case 'dark':
        return ThemeMode.dark;
      default:
        return ThemeMode.system;
    }
  }

  @override
  Widget build(BuildContext context) {
    return AnimatedBuilder(
      animation: _store,
      builder: (context, _) {
        return MaterialApp(
          title: 'QuickDrop LAN',
          debugShowCheckedModeBanner: false,
          themeMode: _resolveThemeMode(_store.settings.themeMode),
          theme: ThemeData(
            useMaterial3: true,
            colorScheme: ColorScheme.fromSeed(
              seedColor: const Color(0xFF0284C7),
              brightness: Brightness.light,
              surface: const Color(0xFFF8FAFC),
            ),
            scaffoldBackgroundColor: const Color(0xFFF8FAFC),
            appBarTheme: const AppBarTheme(
              backgroundColor: Color(0xFFF8FAFC),
              surfaceTintColor: Colors.transparent,
              elevation: 0,
            ),
          ),
          darkTheme: ThemeData(
            useMaterial3: true,
            colorScheme: ColorScheme.fromSeed(
              seedColor: const Color(0xFF38BDF8),
              brightness: Brightness.dark,
              surface: const Color(0xFF0B1120),
            ),
            scaffoldBackgroundColor: const Color(0xFF0B1120),
            appBarTheme: const AppBarTheme(
              backgroundColor: Color(0xFF0B1120),
              surfaceTintColor: Colors.transparent,
              elevation: 0,
            ),
          ),
          home: MainShell(store: _store, transferService: _transferService),
        );
      },
    );
  }
}

class MainShell extends StatefulWidget {
  final DeviceStore store;
  final TransferService transferService;
  const MainShell({super.key, required this.store, required this.transferService});

  @override
  State<MainShell> createState() => _MainShellState();
}

class _MainShellState extends State<MainShell> {
  int _tab = 0;

  @override
  Widget build(BuildContext context) {
    final pages = [
      HomeScreen(
        store: widget.store,
        transferService: widget.transferService,
        onOpenTransfers: () => setState(() => _tab = 1),
      ),
      TransfersScreen(transferService: widget.transferService),
      SettingsScreen(store: widget.store),
    ];

    return Scaffold(
      appBar: AppBar(
        title: const Text('QuickDrop LAN', style: TextStyle(fontWeight: FontWeight.w700)),
      ),
      body: pages[_tab],
      bottomNavigationBar: NavigationBar(
        selectedIndex: _tab,
        onDestinationSelected: (i) => setState(() => _tab = i),
        destinations: const [
          NavigationDestination(icon: Icon(Icons.bolt_rounded), label: 'Send'),
          NavigationDestination(icon: Icon(Icons.swap_vert_rounded), label: 'Transfers'),
          NavigationDestination(icon: Icon(Icons.settings_rounded), label: 'Settings'),
        ],
      ),
    );
  }
}
