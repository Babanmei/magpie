import 'package:flutter/material.dart';
import 'package:flutter_markdown_plus/flutter_markdown_plus.dart';

import '../models/chat_message.dart';

const _toolLabels = {'list_local_dir': '列出目录', 'read_local_file': '读取文件', 'write_local_file': '写入文件'};

class MessageView extends StatelessWidget {
  const MessageView(this.message, {super.key});
  final ChatMessage message;

  @override
  Widget build(BuildContext context) {
    final colors = Theme.of(context).colorScheme;
    final small = Theme.of(context).textTheme.bodySmall?.copyWith(color: colors.onSurfaceVariant);
    final isUser = message.role == 'user';
    final children = <Widget>[
      if (message.role == 'assistant' && message.model != null) Text(message.model!, style: small),
      for (final a in message.attachments)
        Row(mainAxisSize: MainAxisSize.min, children: [
          Icon(a.kind == 'pdf' ? Icons.picture_as_pdf : Icons.image, size: 18),
          const SizedBox(width: 6),
          Flexible(child: Text(a.name, overflow: TextOverflow.ellipsis)),
        ]),
      if (message.text.isNotEmpty) isUser ? SelectableText(message.text) : AssistantText(message.text),
      for (final c in message.toolCalls) Text('${_toolLabels[c.name] ?? c.name} ${c.path}', style: small),
      for (final r in message.toolResults)
        ExpansionTile(
          tilePadding: EdgeInsets.zero,
          dense: true,
          title: Text('${_toolLabels[r.name] ?? r.name}：${r.isError ? '失败' : '完成'}', style: small),
          children: [
            SelectableText(r.content.length > 4000 ? '${r.content.substring(0, 4000)}…' : r.content),
          ],
        ),
      if (message.status == 'cancelled') Text('已停止', style: small),
      if (message.status == 'interrupted') Text('生成中断，内容不完整', style: small?.copyWith(color: colors.error)),
    ];
    return Align(
      alignment: isUser ? Alignment.centerRight : Alignment.centerLeft,
      child: Container(
        constraints: BoxConstraints(maxWidth: isUser ? 560 : 760),
        margin: const EdgeInsets.symmetric(vertical: 8),
        padding: isUser ? const EdgeInsets.symmetric(horizontal: 14, vertical: 10) : EdgeInsets.zero,
        decoration: isUser
            ? BoxDecoration(color: colors.secondaryContainer, borderRadius: BorderRadius.circular(12))
            : null,
        child: Column(crossAxisAlignment: CrossAxisAlignment.start, children: children),
      ),
    );
  }
}

class AssistantText extends StatelessWidget {
  const AssistantText(this.text, {super.key});
  final String text;

  @override
  Widget build(BuildContext context) => MarkdownBody(
        data: text,
        selectable: true,
        // 不加载模型输出里的远程图片：被注入的提示词可借图片 URL 外泄本地文件内容
        sizedImageBuilder: (config) => Text('[图片 ${config.alt ?? config.uri}]'),
      );
}
