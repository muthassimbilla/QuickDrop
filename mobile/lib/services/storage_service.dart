import 'dart:io';
import 'package:path/path.dart' as p;
import 'package:path_provider/path_provider.dart';

class StorageService {
  static const List<String> _requiredSubfolders = [
    'Photos',
    'Videos',
    'Audio',
    'Archives',
    'Documents/PDF',
    'Documents/Word',
    'Documents/Excel',
    'Documents/PowerPoint',
    'Documents/Text',
    'Documents/Other',
    'Apps',
    'Update Programs',
    'Others',
    'Folders',
  ];

  static Future<Directory> ensureQuickDropFolders() async {
    Directory root;
    if (Platform.isAndroid) {
      final internalRoot = Directory('/storage/emulated/0/QuickDrop');
      try {
        if (!await internalRoot.exists()) {
          await internalRoot.create(recursive: true);
        }
        root = internalRoot;
      } catch (_) {
        final ext = await getExternalStorageDirectory();
        root = Directory(p.join(ext?.path ?? '/storage/emulated/0/Download', 'QuickDrop'));
        if (!await root.exists()) {
          await root.create(recursive: true);
        }
      }
    } else {
      final docs = await getApplicationDocumentsDirectory();
      root = Directory(p.join(docs.path, 'QuickDrop'));
      if (!await root.exists()) {
        await root.create(recursive: true);
      }
    }

    for (final sub in _requiredSubfolders) {
      final dir = Directory(p.join(root.path, sub));
      if (!await dir.exists()) {
        await dir.create(recursive: true);
      }
    }
    return root;
  }

  static String categorySubfolder(String filename) {
    final ext = p.extension(filename).toLowerCase();
    switch (ext) {
      case '.jpg':
      case '.jpeg':
      case '.png':
      case '.webp':
      case '.heic':
      case '.heif':
      case '.gif':
      case '.bmp':
      case '.svg':
      case '.raw':
        return 'Photos';
      case '.mp4':
      case '.mkv':
      case '.mov':
      case '.avi':
      case '.webm':
      case '.3gp':
      case '.m4v':
        return 'Videos';
      case '.mp3':
      case '.wav':
      case '.m4a':
      case '.flac':
      case '.ogg':
      case '.aac':
        return 'Audio';
      case '.zip':
      case '.rar':
      case '.7z':
      case '.tar':
      case '.gz':
        return 'Archives';
      case '.pdf':
        return 'Documents/PDF';
      case '.doc':
      case '.docx':
      case '.odt':
        return 'Documents/Word';
      case '.xls':
      case '.xlsx':
      case '.csv':
        return 'Documents/Excel';
      case '.ppt':
      case '.pptx':
        return 'Documents/PowerPoint';
      case '.txt':
      case '.md':
      case '.json':
      case '.xml':
      case '.rtf':
        return 'Documents/Text';
      case '.epub':
      case '.mobi':
        return 'Documents/Other';
      case '.apk':
      case '.xapk':
      case '.apks':
      case '.aab':
        return 'Apps';
      case '.exe':
      case '.msi':
      case '.msix':
      case '.appx':
      case '.bat':
      case '.cmd':
      case '.ps1':
      case '.vbs':
      case '.reg':
      case '.cab':
      case '.iso':
      case '.dmg':
      case '.pkg':
      case '.deb':
      case '.rpm':
      case '.appimage':
        return 'Update Programs';
      default:
        return 'Others';
    }
  }

  static String sanitizeName(String name) {
    final cleaned = name.replaceAll(RegExp(r'[<>:"|?*]'), '_').trim();
    return cleaned.isEmpty ? 'unnamed_file' : cleaned;
  }

  static Future<File> resolveTargetFile({
    required String filename,
    required String relPath,
    required bool isFolder,
    required bool autoOrganize,
    required String duplicatePolicy,
  }) async {
    final root = await ensureQuickDropFolders();
    String targetPath;

    if (isFolder && relPath.isNotEmpty) {
      final safeParts = relPath
          .replaceAll('\\', '/')
          .split('/')
          .where((seg) => seg.isNotEmpty && seg != '.' && seg != '..')
          .map(sanitizeName)
          .toList();
      targetPath = p.joinAll([root.path, 'Folders', ...safeParts]);
    } else {
      final safeName = sanitizeName(filename);
      if (autoOrganize) {
        targetPath = p.join(root.path, categorySubfolder(safeName), safeName);
      } else {
        targetPath = p.join(root.path, safeName);
      }
    }

    final file = File(targetPath);
    await file.parent.create(recursive: true);

    if (await file.exists()) {
      if (duplicatePolicy == 'overwrite') return file;
      if (duplicatePolicy == 'skip') {
        throw Exception('File already exists and duplicate policy is set to Skip.');
      }
      final ext = p.extension(targetPath);
      final base = targetPath.substring(0, targetPath.length - ext.length);
      for (int i = 1; i < 10000; i++) {
        final candidate = File('$base ($i)$ext');
        if (!await candidate.exists()) return candidate;
      }
    }
    return file;
  }
}
