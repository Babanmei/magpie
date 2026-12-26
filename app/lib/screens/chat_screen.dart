import 'package:file_picker/file_picker.dart';
import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';

import '../models/admin.dart';
import '../models/ai_model.dart';
import '../models/chat_message.dart';
import '../models/conversation.dart';
import '../providers/auth_provider.dart';
import '../providers/chat_provider.dart';
import '../providers/models_provider.dart';
import '../services/local_tool_executor.dart';
import '../widgets/dialogs.dart';
import '../widgets/message_view.dart';
import 'admin_keys_screen.dart';
import 'members_screen.dart';
import 'usage_screen.dart';
import 'wallet_screen.dart';

const _maxFileBytes = 20 * 1024 * 1024;

class ChatScreen extends ConsumerStatefulWidget {
  const ChatScreen({super.key, required this.profile});
  final Profile profile;

  @override
  ConsumerState<ChatScreen> createState() => _ChatScreenState();
}

class _ChatScreenState extends ConsumerState<ChatScreen> {
  final _input = TextEditingController();
  final _scroll = ScrollController();
  late final FocusNode _focus = FocusNode(onKeyEvent: _onKey);
  List<PendingFile> _files = [];

  @override
  void dispose() {
    _input.dispose();
    _scroll.dispose();
    _focus.dispose();
    super.dispose();
  }

  /// Enter 发送，Shift+Enter 换行；输入法组词时 Enter 交给输入法。
  KeyEventResult _onKey(FocusNode _, KeyEvent e) {
    if (e is KeyDownEvent &&
        e.logicalKey == LogicalKeyboardKey.enter &&
        !HardwareKeyboard.instance.isShiftPressed &&
        !_input.value.composing.isValid) {
      _send();
      return KeyEventResult.handled;
    }
    return KeyEventResult.ignored;
  }

  AiModel? _model() {
    final models = ref.read(modelsProvider).valueOrNull ?? const <AiModel>[];
    final id = ref.read(chatProvider).model;
    return models.where((m) => m.id == id).firstOrNull ?? models.firstOrNull;
  }

  void _toast(String text) => ScaffoldMessenger.of(context).showSnackBar(SnackBar(content: Text(text)));

  Future<void> _pick(AiModel model) async {
    final res = await FilePicker.platform.pickFiles(
      allowMultiple: true,
      withData: true,
      type: FileType.custom,
      allowedExtensions: model.allowedExtensions,
    );
    if (res == null || !mounted) return;
    final next = [..._files];
    for (final f in res.files) {
      final bytes = f.bytes;
      if (bytes == null) continue;
      if (bytes.length > _maxFileBytes) {
        _toast('${f.name} 超过 20MB');
      } else if (next.length >= 10) {
        _toast('一次最多 10 个附件');
        break;
      } else {
        next.add(PendingFile(f.name, bytes));
      }
    }
    setState(() => _files = next);
  }

  void _send() {
    final model = _model();
    final text = _input.text.trim();
    if (model == null || ref.read(chatProvider).busy || (text.isEmpty && _files.isEmpty)) return;
    final bad = _files.where((f) => !model.supports(f.kind)).firstOrNull;
    if (bad != null) {
      _toast('${model.displayName} 不支持 ${bad.name}，请移除或更换模型');
      return;
    }
    ref.read(chatProvider.notifier).send(model.id, text, _files, useTools: model.supportsTools);
    _input.clear();
    setState(() => _files = []);
    if (_scroll.hasClients) _scroll.jumpTo(0);
  }

  Future<void> _confirmTool(ToolConfirmation c) async {
    final ok = await showDialog<bool>(
      context: context,
      barrierDismissible: false,
      builder: (d) => AlertDialog(
        title: Text('允许写入 ${c.call.path}？'),
        content: SizedBox(
          width: 560,
          child: SingleChildScrollView(
            child: SelectableText(
              '${c.call.arguments['content'] ?? ''}',
              style: const TextStyle(fontFamily: 'monospace'),
            ),
          ),
        ),
        actions: [
          TextButton(onPressed: () => Navigator.pop(d, false), child: const Text('拒绝')),
          FilledButton(onPressed: () => Navigator.pop(d, true), child: const Text('写入')),
        ],
      ),
    );
    c.answer(ok ?? false);
  }

  @override
  Widget build(BuildContext context) {
    final chat = ref.watch(chatProvider);
    final models = ref.watch(modelsProvider);
    ref.listen(chatProvider.select((s) => s.notice), (_, text) {
      if (text == null) return;
      _toast(text);
      ref.read(chatProvider.notifier).clearNotice();
    });
    ref.listen(chatProvider.select((s) => s.restored), (_, draft) {
      if (draft == null) return;
      // 用户可能已经开始输入新内容，不要覆盖
      if (_input.text.isEmpty && _files.isEmpty) {
        _input.text = draft.text;
        setState(() => _files = draft.files);
      }
      ref.read(chatProvider.notifier).clearRestored();
    });
    ref.listen(chatProvider.select((s) => s.confirmation), (_, c) {
      if (c != null) _confirmTool(c);
    });

    final model = _model();
    final wide = MediaQuery.sizeOf(context).width >= 840;
    final sidebar = _Sidebar(profile: widget.profile, closeOnTap: !wide);
    return Scaffold(
      appBar: AppBar(
        title: models.when(
          loading: () => const Text('加载模型…'),
          error: (e, _) => TextButton(
            onPressed: () => ref.invalidate(modelsProvider),
            child: Text('模型加载失败，点此重试（$e）', overflow: TextOverflow.ellipsis),
          ),
          data: (list) => list.isEmpty
              ? const Text('暂无可用模型')
              : DropdownButton<String>(
                  value: model?.id,
                  isExpanded: true,
                  underline: const SizedBox.shrink(),
                  items: [
                    for (final m in list)
                      DropdownMenuItem(
                        value: m.id,
                        child: Text(
                          m.creditMultiplier == 1 ? m.displayName : '${m.displayName}  ×${m.creditMultiplier}',
                          overflow: TextOverflow.ellipsis,
                        ),
                      ),
                  ],
                  onChanged: chat.busy ? null : (v) => ref.read(chatProvider.notifier).selectModel(v!),
                ),
        ),
      ),
      drawer: wide ? null : Drawer(child: SafeArea(child: sidebar)),
      body: Row(children: [
        if (wide) ...[SizedBox(width: 280, child: sidebar), const VerticalDivider(width: 1)],
        Expanded(
          child: Column(children: [
            Expanded(child: _messages(chat)),
            _composer(chat, model),
          ]),
        ),
      ]),
    );
  }

  Widget _messages(ChatState chat) {
    final items = <Widget>[
      for (final m in chat.messages) MessageView(m),
      if (chat.streamingHere)
        chat.streamText.isEmpty
            ? const Align(
                alignment: Alignment.centerLeft,
                child: Padding(
                  padding: EdgeInsets.symmetric(vertical: 12),
                  child: SizedBox.square(dimension: 18, child: CircularProgressIndicator(strokeWidth: 2)),
                ),
              )
            : MessageView(ChatMessage(role: 'assistant', text: chat.streamText)),
    ];
    if (items.isEmpty) return const Center(child: Text('选择模型，开始对话'));
    // reverse 让列表天然贴底，流式追加时不需要手动滚动
    return ListView.builder(
      controller: _scroll,
      reverse: true,
      padding: const EdgeInsets.symmetric(horizontal: 20, vertical: 12),
      itemCount: items.length,
      itemBuilder: (_, i) => items[items.length - 1 - i],
    );
  }

  Widget _composer(ChatState chat, AiModel? model) {
    final canAttach = model != null && model.allowedExtensions.isNotEmpty;
    final controller = ref.read(chatProvider.notifier);
    return SafeArea(
      top: false,
      child: Padding(
        padding: const EdgeInsets.fromLTRB(12, 4, 12, 12),
        child: Column(crossAxisAlignment: CrossAxisAlignment.start, children: [
          if (_files.isNotEmpty || chat.workspace != null)
            Wrap(spacing: 8, children: [
              if (chat.workspace != null)
                InputChip(
                  avatar: const Icon(Icons.folder_open, size: 18),
                  label: Text(chat.workspace!, overflow: TextOverflow.ellipsis),
                  onDeleted: chat.busy ? null : () => controller.setWorkspace(null),
                ),
              for (final f in _files)
                InputChip(
                  label: Text(f.name),
                  onDeleted: () => setState(() => _files = [..._files]..remove(f)),
                ),
            ]),
          Row(crossAxisAlignment: CrossAxisAlignment.end, children: [
            IconButton(
              tooltip: canAttach ? '添加附件' : '当前模型不支持附件',
              icon: const Icon(Icons.attach_file),
              onPressed: canAttach ? () => guard(context, () => _pick(model)) : null,
            ),
            if (LocalToolExecutor.isSupported)
              IconButton(
                tooltip: '授权工作区：模型可读取其中的文件，内容会发送给模型厂商',
                icon: const Icon(Icons.folder_outlined),
                onPressed: chat.busy || !(model?.supportsTools ?? false)
                    ? null
                    : () => guard(context, () async {
                          final dir = await FilePicker.platform.getDirectoryPath();
                          if (dir != null) controller.setWorkspace(dir);
                        }),
              ),
            Expanded(
              child: TextField(
                controller: _input,
                focusNode: _focus,
                minLines: 1,
                maxLines: 8,
                decoration: const InputDecoration(hintText: '输入消息', border: OutlineInputBorder()),
              ),
            ),
            const SizedBox(width: 8),
            chat.busy
                ? IconButton.filledTonal(tooltip: '停止', icon: const Icon(Icons.stop), onPressed: controller.stop)
                : IconButton.filled(
                    tooltip: '发送', icon: const Icon(Icons.arrow_upward), onPressed: model == null ? null : _send),
          ]),
        ]),
      ),
    );
  }
}

class _Sidebar extends ConsumerWidget {
  const _Sidebar({required this.profile, required this.closeOnTap});
  final Profile profile;
  final bool closeOnTap;

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final chat = ref.watch(chatProvider);
    final controller = ref.read(chatProvider.notifier);
    void close() {
      if (closeOnTap) Navigator.pop(context);
    }

    void go(Widget screen) {
      final nav = Navigator.of(context);
      close();
      nav.push(MaterialPageRoute<void>(builder: (_) => screen));
    }

    Future<void> onMenu(String action, Conversation c) async {
      if (action == 'rename') {
        final title = await promptText(context, '重命名', c.title);
        if (title != null && title.isNotEmpty) await controller.rename(c, title);
      } else if (await confirm(context, '删除会话？', '“${c.title}”及其附件将被永久删除。', action: '删除')) {
        await controller.delete(c);
      }
    }

    return Material(
      child: Column(children: [
        ListTile(
          leading: const Icon(Icons.add),
          title: const Text('新对话'),
          onTap: () {
            controller.newConversation();
            close();
          },
        ),
        const Divider(height: 1),
        Expanded(
          child: ListView(children: [
            for (final c in chat.conversations)
              ListTile(
                dense: true,
                selected: c.id == chat.current?.id,
                title: Text(c.title, maxLines: 1, overflow: TextOverflow.ellipsis),
                onTap: () {
                  controller.open(c);
                  close();
                },
                trailing: PopupMenuButton<String>(
                  tooltip: '更多',
                  onSelected: (a) => onMenu(a, c),
                  itemBuilder: (_) => const [
                    PopupMenuItem(value: 'rename', child: Text('重命名')),
                    PopupMenuItem(value: 'delete', child: Text('删除')),
                  ],
                ),
              ),
          ]),
        ),
        const Divider(height: 1),
        ListTile(
          dense: true,
          leading: const Icon(Icons.bar_chart),
          title: const Text('用量'),
          onTap: () => go(UsageScreen(isAdmin: profile.isAdmin)),
        ),
        ListTile(
          dense: true,
          leading: const Icon(Icons.account_balance_wallet),
          title: const Text('钱包与贡献'),
          onTap: () => go(const WalletScreen()),
        ),
        if (profile.isAdmin) ...[
          ListTile(
            dense: true,
            leading: const Icon(Icons.group),
            title: const Text('成员'),
            onTap: () => go(const MembersScreen()),
          ),
          ListTile(
            dense: true,
            leading: const Icon(Icons.key),
            title: const Text('Key 池'),
            onTap: () => go(const AdminKeysScreen()),
          ),
          ListTile(
            dense: true,
            leading: const Icon(Icons.handshake),
            title: const Text('贡献与分成'),
            onTap: () => go(AdminContributionsScreen(isOwner: profile.isOwner)),
          ),
          if (profile.isOwner)
            ListTile(
              dense: true,
              leading: const Icon(Icons.payments),
              title: const Text('mock 充值'),
              onTap: () => go(const PaymentsScreen()),
            ),
        ],
        ListTile(
          dense: true,
          leading: const Icon(Icons.logout),
          title: Text('退出 ${profile.displayName}', overflow: TextOverflow.ellipsis),
          onTap: () => guard(context, ref.read(supabaseServiceProvider).signOut),
        ),
      ]),
    );
  }
}
