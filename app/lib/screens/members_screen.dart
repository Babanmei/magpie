import 'package:flutter/material.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';

import '../models/admin.dart';
import '../providers/auth_provider.dart';
import '../widgets/dialogs.dart';

final _users = FutureProvider.autoDispose((ref) => ref.read(gatewayProvider).users());

/// 管理员：开通 / 停用成员、调整额度与角色。
class MembersScreen extends ConsumerWidget {
  const MembersScreen({super.key});

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    Future<void> patch(Profile u, Map<String, dynamic> body) => guard(context, () async {
          await ref.read(gatewayProvider).patchUser(u.id, body);
          ref.invalidate(_users);
        });

    Future<void> onMenu(String action, Profile u) async {
      if (action == 'role') {
        await patch(u, {'role': u.role == 'member' ? 'contributor' : 'member'});
        return;
      }
      final v = await promptText(context, '每月 Token 额度', '${u.limit}', keyboard: TextInputType.number);
      if (v == null || !context.mounted) return;
      final n = int.tryParse(v);
      if (n == null || n < 0) {
        ScaffoldMessenger.of(context).showSnackBar(const SnackBar(content: Text('请输入非负整数')));
        return;
      }
      await patch(u, {'monthly_token_limit': n});
    }

    return Scaffold(
      appBar: AppBar(title: const Text('成员')),
      body: ref.watch(_users).when(
            loading: () => const Center(child: CircularProgressIndicator()),
            error: (e, _) => Center(child: Text('$e')),
            data: (list) => ListView(children: [
              for (final u in list)
                ListTile(
                  title: Text(u.isOwner ? '${u.email}（超级管理员）' : u.role == 'contributor' ? '${u.email}（限定贡献者）' : u.email),
                  subtitle: Text('${u.isActive ? '已开通' : '未开通'}  ·  已用 ${u.used} / ${u.limit}'),
                  trailing: Row(mainAxisSize: MainAxisSize.min, children: [
                    Switch(value: u.isActive, onChanged: (v) => patch(u, {'is_active': v})),
                    PopupMenuButton<String>(
                      onSelected: (a) => onMenu(a, u),
                      itemBuilder: (_) => [
                        const PopupMenuItem(value: 'limit', child: Text('调整额度')),
                        PopupMenuItem(
                          value: 'role',
                          enabled: !u.isOwner,
                          child: Text(u.isOwner ? '超级管理员角色由环境配置' : u.role == 'member' ? '设为限定贡献者' : '设为成员'),
                        ),
                      ],
                    ),
                  ]),
                ),
            ]),
          ),
    );
  }
}
