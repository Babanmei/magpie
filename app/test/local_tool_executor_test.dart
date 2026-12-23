import 'dart:io';

import 'package:flutter_test/flutter_test.dart';
import 'package:magpie/services/local_tool_executor_io.dart';
import 'package:path/path.dart' as p;

void main() {
  late Directory tmp;
  late String root;
  late LocalToolExecutor tools;

  setUp(() async {
    tmp = await Directory.systemTemp.createTemp('magpie');
    root = p.join(tmp.path, 'work');
    await Directory(root).create();
    await Directory(p.join(tmp.path, 'work-evil')).create();
    await File(p.join(tmp.path, 'work-evil', 'secret.txt')).writeAsString('secret');
    tools = LocalToolExecutor(root);
  });
  tearDown(() => tmp.delete(recursive: true));

  test('写入、读取、列目录', () async {
    await tools.execute('write_local_file', {'path': 'a/b.txt', 'content': '内容'});
    expect(await tools.execute('read_local_file', {'path': 'a/b.txt'}), '内容');
    expect(await tools.execute('list_local_dir', {'path': '.'}), 'a/');
  });

  test('拒绝越界路径与符号链接逃逸', () async {
    await Link(p.join(root, 'link')).create(p.join(tmp.path, 'work-evil'));
    await Link(p.join(root, 'dangling')).create(p.join(tmp.path, 'nope'));
    for (final path in [
      '../work-evil/secret.txt',
      p.join(tmp.path, 'work-evil', 'secret.txt'),
      'link/secret.txt',
      '/etc/passwd',
      '',
    ]) {
      await expectLater(tools.execute('read_local_file', {'path': path}), throwsA(isA<ToolException>()), reason: path);
    }
    for (final path in ['link/new.txt', 'dangling']) {
      await expectLater(
          tools.execute('write_local_file', {'path': path, 'content': 'x'}), throwsA(isA<ToolException>()),
          reason: path);
    }
    expect(await File(p.join(tmp.path, 'work-evil', 'new.txt')).exists(), isFalse);
  }, skip: Platform.isWindows);
}
