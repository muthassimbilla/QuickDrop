import 'package:flutter/material.dart';
import 'screens/home_screen.dart';
import 'screens/settings_screen.dart';
import 'screens/transfers_screen.dart';
import 'services/device_store.dart';
import 'services/local_receiver.dart';
import 'services/notification_service.dart';
import 'services/transfer_service.dart';

void main() async {
  WidgetsFlutterBinding.ensureInitialized();
  await NotificationService.init();

  final store = DeviceStore();
  await store.init();

  final transferService = TransferService(store);
  final receiver = LocalReceiver(store, transferService);
  await receiver.start();

  runApp(QuickDropApp(store: store, transferService: transferService));
}

class QuickDropApp extends StatelessWidget {
  final DeviceStore store;
  final TransferService transferService;

  const QuickDropApp({super.key, required this.store, required this.transferService});

  @override
  Widget build(BuildContext context) {
    return MaterialApp(
      title: 'QuickDrop LAN',
      debugShowCheckedModeBanner: false,
      themeMode: ThemeMode.system,
      theme: ThemeData(
        useMaterial3: true,
        colorSchemeSeed: const Color(0xFF0EA5E9),
        brightness: Brightness.light,
      ),
      darkTheme: ThemeData(
        useMaterial3: true,
        colorSchemeSeed: const Color(0xFF0EA5E9),
        brightness: Brightness.dark,
      ),
      home: MainShell(store: store, transferService: transferService),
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
          NavigationDestination(icon: Icon(Icons.bolt), label: 'Send'),
          NavigationDestination(icon: Icon(Icons.swap_vert), label: 'Transfers'),
          NavigationDestination(icon: Icon(Icons.settings), label: 'Settings'),
        ],
      ),
    );
  }
}
