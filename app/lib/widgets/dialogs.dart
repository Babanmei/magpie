import 'package:flutter/material.dart';

Future<bool> confirm(BuildContext context, String title, String body, {String action = '确定'}) async =>
    await showDialog<bool>(
      context: context,
      builder: (c) => AlertDialog(
        title: Text(title),
        content: Text(body),
        actions: [
          TextButton(onPressed: () => Navigator.pop(c, false), child: const Text('取消')),
          FilledButton(onPressed: () => Navigator.pop(c, true), child: Text(action)),
        ],
      ),
    ) ??
    false;

Future<String?> promptText(BuildContext context, String title, String initial, {TextInputType? keyboard}) {
  var value = initial;
  return showDialog<String>(
    context: context,
    builder: (c) => AlertDialog(
      title: Text(title),
      content: TextFormField(
        initialValue: initial,
        autofocus: true,
        keyboardType: keyboard,
        onChanged: (v) => value = v,
        onFieldSubmitted: (v) => Navigator.pop(c, v.trim()),
      ),
      actions: [
        TextButton(onPressed: () => Navigator.pop(c), child: const Text('取消')),
        FilledButton(onPressed: () => Navigator.pop(c, value.trim()), child: const Text('保存')),
      ],
    ),
  );
}

/// 执行操作，失败时用 SnackBar 提示。
Future<void> guard(BuildContext context, Future<void> Function() action) async {
  final messenger = ScaffoldMessenger.of(context);
  try {
    await action();
  } catch (e) {
    messenger.showSnackBar(SnackBar(content: Text('$e')));
  }
}
