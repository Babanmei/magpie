import 'package:flutter/material.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';

import '../models/admin.dart';
import '../providers/auth_provider.dart';
import '../widgets/dialogs.dart';

final _keys = FutureProvider.autoDispose((ref) => ref.read(gatewayProvider).keys());

/// 管理员：查看各厂商 Key 的冷却状态、录入与启停。
class AdminKeysScreen extends ConsumerWidget {
  const AdminKeysScreen({super.key});

  String _status(ProviderKeyInfo k) {
    if (k.status == 'disabled') return '已停用';
    if (k.status == 'exhausted') return '余额耗尽';
    if (k.isCooling) return '冷却中，剩余 ${k.cooldownUntil!.difference(DateTime.now()).inSeconds} 秒';
    return '可用';
  }

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final gateway = ref.read(gatewayProvider);
    Future<void> run(Future<void> Function() action) => guard(context, () async {
          await action();
          ref.invalidate(_keys);
        });

    Future<void> onMenu(String action, ProviderKeyInfo k) async {
      switch (action) {
        case 'enable':
          await run(() => gateway.patchKey(k.id, {'status': 'active'}));
        case 'disable':
          await run(() => gateway.patchKey(k.id, {'status': 'disabled'}));
        case 'delete':
          final ok = await confirm(context, '删除 Key？', '“${k.label}”将被永久删除，历史账目会保留。', action: '删除');
          if (ok && context.mounted) await run(() => gateway.deleteKey(k.id));
      }
    }

    return Scaffold(
      appBar: AppBar(title: const Text('Key 池'), actions: [
        IconButton(tooltip: '刷新', onPressed: () => ref.invalidate(_keys), icon: const Icon(Icons.refresh)),
      ]),
      floatingActionButton: FloatingActionButton.extended(
        icon: const Icon(Icons.add),
        label: const Text('添加 Key'),
        onPressed: () async {
          final saved = await showDialog<bool>(context: context, builder: (_) => const _KeyDialog());
          if (saved ?? false) ref.invalidate(_keys);
        },
      ),
      body: ref.watch(_keys).when(
            loading: () => const Center(child: CircularProgressIndicator()),
            error: (e, _) => Center(child: Text('$e')),
            data: (list) => list.isEmpty
                ? const Center(child: Text('还没有 Key，添加后即可开始对话'))
                : ListView(padding: const EdgeInsets.only(bottom: 88), children: [
                    for (final k in list)
                      ListTile(
                        title: Text('${k.provider} / ${k.label}  …${k.hint}'),
                        subtitle: Text([
                          '${_status(k)}  ·  优先级 ${k.priority}  ·  权重 ${k.weight}',
                          if (k.ownerEmail.isNotEmpty) '贡献者：${k.ownerEmail}',
                          if (k.monthlyTokenLimit != null) '本月 ${k.tokensUsed} / ${k.monthlyTokenLimit} Token，分成 ${(k.revenueShareBp / 100).toStringAsFixed(2)}%，扣款 ¥${(k.chargeCnyFen / 100).toStringAsFixed(2)}',
                          if (k.lastError != null) k.lastError!,
                        ].join('\n')),
                        trailing: PopupMenuButton<String>(
                          onSelected: (a) => onMenu(a, k),
                          itemBuilder: (_) => [
                            if (k.status != 'active' || k.isCooling)
                              const PopupMenuItem(value: 'enable', child: Text('恢复使用')),
                            if (k.status == 'active') const PopupMenuItem(value: 'disable', child: Text('停用')),
                            const PopupMenuItem(value: 'delete', child: Text('删除')),
                          ],
                        ),
                      ),
                  ]),
          ),
    );
  }
}

class _KeyDialog extends ConsumerStatefulWidget {
  const _KeyDialog();

  @override
  ConsumerState<_KeyDialog> createState() => _KeyDialogState();
}

class _KeyDialogState extends ConsumerState<_KeyDialog> {
  final _form = GlobalKey<FormState>();
  final _values = <String, String>{};
  String _provider = 'anthropic';
  bool _chatApi = false;
  bool _busy = false;
  String? _error;

  Widget _field(String key, String label, {bool required = false, bool secret = false}) => TextFormField(
        obscureText: secret,
        decoration: InputDecoration(labelText: label),
        validator: (v) => required && (v ?? '').trim().isEmpty ? '必填' : null,
        onSaved: (v) => _values[key] = (v ?? '').trim(),
      );

  Widget _number(String key, String label, int initial) => TextFormField(
        initialValue: '$initial',
        keyboardType: TextInputType.number,
        decoration: InputDecoration(labelText: label),
        validator: (v) => (int.tryParse(v ?? '') ?? 0) < 1 ? '请输入正整数' : null,
        onSaved: (v) => _values[key] = v!,
      );

  Future<void> _save() async {
    if (!_form.currentState!.validate()) return;
    _form.currentState!.save();
    setState(() => _busy = true);
    try {
      await ref.read(gatewayProvider).createKey({
        'provider': _provider,
        'label': _values['label'],
        'api_key': _values['api_key'],
        'base_url': _values['base_url'],
        'proxy_url': _values['proxy_url'],
        'priority': int.parse(_values['priority']!),
        'weight': int.parse(_values['weight']!),
        if (_provider == 'openai') 'openai_api': _chatApi ? 'chat_completions' : 'responses',
      });
      if (mounted) Navigator.pop(context, true);
    } catch (e) {
      if (mounted) {
        setState(() {
          _busy = false;
          _error = '$e';
        });
      }
    }
  }

  @override
  Widget build(BuildContext context) => AlertDialog(
        title: const Text('添加 Key'),
        content: SizedBox(
          width: 420,
          child: Form(
            key: _form,
            child: SingleChildScrollView(
              child: Column(mainAxisSize: MainAxisSize.min, children: [
                DropdownButton<String>(
                  value: _provider,
                  isExpanded: true,
                  items: [
                    for (final p in const ['anthropic', 'openai', 'google'])
                      DropdownMenuItem(value: p, child: Text(p)),
                  ],
                  onChanged: (v) => setState(() => _provider = v!),
                ),
                _field('label', '名称', required: true),
                _field('api_key', 'API Key', required: true, secret: true),
                _field('base_url', '自定义地址（可选，https）'),
                _field('proxy_url', '出口代理（可选）'),
                _number('priority', '优先级（越小越先用）', 10),
                _number('weight', '权重', 1),
                if (_provider == 'openai')
                  SwitchListTile(
                    contentPadding: EdgeInsets.zero,
                    title: const Text('使用 Chat Completions 接口'),
                    subtitle: const Text('中转服务通常只支持此接口'),
                    value: _chatApi,
                    onChanged: (v) => setState(() => _chatApi = v),
                  ),
                if (_error != null) Text(_error!, style: TextStyle(color: Theme.of(context).colorScheme.error)),
              ]),
            ),
          ),
        ),
        actions: [
          TextButton(onPressed: () => Navigator.pop(context), child: const Text('取消')),
          FilledButton(onPressed: _busy ? null : _save, child: const Text('保存')),
        ],
      );
}
