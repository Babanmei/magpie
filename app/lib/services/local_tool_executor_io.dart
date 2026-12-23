import 'dart:convert';
import 'dart:io';

import 'package:path/path.dart' as p;

class ToolException implements Exception {
  const ToolException(this.message);
  final String message;

  @override
  String toString() => message;
}

/// 只在用户授权的工作区内读写文件。
class LocalToolExecutor {
  LocalToolExecutor(this.root);
  final String root;

  static bool get isSupported => Platform.isMacOS || Platform.isWindows || Platform.isLinux;
  static const toolNames = ['list_local_dir', 'read_local_file', 'write_local_file'];
  static const maxFileBytes = 200 * 1024;
  static const _maxEntries = 500;

  Future<String> execute(String name, Map<String, dynamic> args) async {
    final target = await _resolve(args['path']);
    switch (name) {
      case 'list_local_dir':
        final dir = Directory(target);
        if (!await dir.exists()) throw const ToolException('目录不存在');
        final names = <String>[];
        await for (final e in dir.list(followLinks: false)) {
          names.add(e is Directory ? '${p.basename(e.path)}/' : p.basename(e.path));
          if (names.length >= _maxEntries) {
            names.add('…（仅显示前 $_maxEntries 项）');
            break;
          }
        }
        return names.isEmpty ? '（空目录）' : names.join('\n');
      case 'read_local_file':
        final file = File(target);
        if (!await file.exists()) throw const ToolException('文件不存在');
        if (await file.length() > maxFileBytes) throw const ToolException('文件超过 200KB');
        try {
          return utf8.decode(await file.readAsBytes());
        } on FormatException {
          throw const ToolException('不是 UTF-8 文本文件');
        }
      case 'write_local_file':
        final content = args['content'];
        if (content is! String) throw const ToolException('缺少 content');
        await File(target).parent.create(recursive: true);
        await File(target).writeAsString(content, flush: true);
        return '已写入 ${utf8.encode(content).length} 字节';
      default:
        throw ToolException('未知工具: $name');
    }
  }

  /// 仅做 normalize + 前缀比较不够：`/work-evil` 会匹配 `/work`，符号链接也能逃逸。
  /// 因此解析真实路径后，用 [p.isWithin] 按路径段判断。
  Future<String> _resolve(Object? raw) async {
    if (raw is! String || raw.isEmpty) throw const ToolException('缺少 path');
    final base = await Directory(root).resolveSymbolicLinks();
    final target = p.normalize(p.join(base, raw));
    if (!_inside(base, target)) throw const ToolException('路径超出授权的工作区');

    // 目标可能尚不存在：解析最近的已存在上级目录
    var existing = target;
    while (await FileSystemEntity.type(existing, followLinks: false) == FileSystemEntityType.notFound) {
      existing = p.dirname(existing);
    }
    final String real;
    try {
      real = await File(existing).resolveSymbolicLinks();
    } on FileSystemException {
      throw const ToolException('路径无法访问'); // 例如断开的符号链接
    }
    if (!_inside(base, real)) throw const ToolException('路径超出授权的工作区');
    return p.normalize(p.join(real, p.relative(target, from: existing)));
  }

  static bool _inside(String base, String path) => p.equals(base, path) || p.isWithin(base, path);
}
