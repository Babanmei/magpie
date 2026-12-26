import 'package:flutter/material.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';

import '../models/admin.dart';
import '../models/wallet.dart';
import '../providers/auth_provider.dart';

final walletProvider = FutureProvider.autoDispose<WalletInfo>((ref) async {
  final j = await ref.read(gatewayProvider).wallet();
  return WalletInfo.fromJson(j['wallet'] as Map<String, dynamic>);
});
final walletTransactionsProvider = FutureProvider.autoDispose<List<WalletTransaction>>((ref) async {
  final j = await ref.read(gatewayProvider).wallet();
  return [for (final t in (j['transactions'] as List? ?? const [])) WalletTransaction.fromJson((t as Map).cast<String, dynamic>())];
});
final myContributionsProvider = FutureProvider.autoDispose<Contributions>((ref) async =>
    Contributions.fromJson(await ref.read(gatewayProvider).myContributions()));
final adminContributionsProvider = FutureProvider.autoDispose<Contributions>((ref) async =>
    Contributions.fromJson(await ref.read(gatewayProvider).adminContributions()));
final revenueProvider = FutureProvider.autoDispose<List<RevenueSummary>>((ref) async => [
      for (final r in (await ref.read(gatewayProvider).adminRevenue())['revenue'] as List? ?? const [])
        RevenueSummary.fromJson((r as Map).cast<String, dynamic>()),
    ]);
final paymentsProvider = FutureProvider.autoDispose<List<PaymentOrder>>((ref) async => [
      for (final o in (await ref.read(gatewayProvider).payments())['orders'] as List? ?? const [])
        PaymentOrder.fromJson((o as Map).cast<String, dynamic>()),
    ]);
final paymentUsersProvider = FutureProvider.autoDispose<List<Profile>>((ref) => ref.read(gatewayProvider).users());

class WalletScreen extends ConsumerWidget {
  const WalletScreen({super.key});

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final wallet = ref.watch(walletProvider);
    final transactions = ref.watch(walletTransactionsProvider);
    final contributions = ref.watch(myContributionsProvider);
    return Scaffold(
      appBar: AppBar(title: const Text('钱包与贡献')),
      body: wallet.when(
        loading: () => const Center(child: CircularProgressIndicator()),
        error: (e, _) => Center(child: Text('$e')),
        data: (w) => transactions.when(
          loading: () => const Center(child: CircularProgressIndicator()),
          error: (e, _) => Center(child: Text('$e')),
          data: (items) => contributions.when(
            loading: () => const Center(child: CircularProgressIndicator()),
            error: (e, _) => Center(child: Text('$e')),
            data: (c) => ListView(padding: const EdgeInsets.all(20), children: [
              Text('可用余额 ${cny(w.available)}', style: Theme.of(context).textTheme.headlineSmall),
              Text('已结算 ${cny(w.balance)}，进行中预占 ${cny(w.reserved)}；不允许透支。'),
              const SizedBox(height: 20),
              Text('钱包流水', style: Theme.of(context).textTheme.titleLarge),
              for (final t in items)
                ListTile(
                  title: Text('${t.kind}  ${t.amount > 0 ? '+' : ''}${cny(t.amount)}'),
                  subtitle: Text('${t.createdAt.toLocal()}  余额后 ${cny(t.balanceAfter)}'),
                  trailing: SizedBox(width: 180, child: Text(t.note, textAlign: TextAlign.right, overflow: TextOverflow.ellipsis)),
                ),
              const Divider(height: 32),
              ContributionView(data: c),
            ]),
          ),
        ),
      ),
    );
  }
}

class ContributionView extends StatelessWidget {
  const ContributionView({super.key, required this.data, this.admin = false});
  final Contributions data;
  final bool admin;

  @override
  Widget build(BuildContext context) => Column(crossAxisAlignment: CrossAxisAlignment.start, children: [
        Text(admin ? '贡献者 Key' : '我贡献的 Key', style: Theme.of(context).textTheme.titleLarge),
        for (final k in data.keys)
          Card(child: ListTile(
            title: Text('${k.provider} / ${k.label}'),
            subtitle: Text('${admin ? k.ownerEmail : '我'}  模型：${k.models.join('、')}\n本月 ${k.used}${k.limit == null ? '' : ' / ${k.limit}'} Token，分成 ${(k.shareBp / 100).toStringAsFixed(2)}%'),
            trailing: Text('待结算 ${cny(k.pending)}\n已结算 ${cny(k.paid)}', textAlign: TextAlign.right),
          )),
        if (data.keys.isEmpty) const Text('还没有贡献者 Key'),
        const SizedBox(height: 16),
        Text('成员贡献汇总', style: Theme.of(context).textTheme.titleLarge),
        for (final u in data.users)
          ListTile(title: Text(admin ? u.email : '我'), subtitle: Text('${u.requests} 次，${u.charged} Token，扣款 ${cny(u.charge)}，应得分成 ${cny(u.share)}')),
        if (data.users.isEmpty) const Text('本月还没有贡献用量'),
      ]);
}

class AdminContributionsScreen extends ConsumerStatefulWidget {
  const AdminContributionsScreen({super.key, required this.isOwner});
  final bool isOwner;

  @override
  ConsumerState<AdminContributionsScreen> createState() => _AdminContributionsScreenState();
}

class _AdminContributionsScreenState extends ConsumerState<AdminContributionsScreen> {
  String? _busy;
  String? _error;

  Future<void> _settle(RevenueSummary r) async {
    setState(() => _busy = r.ownerId + r.month);
    setState(() => _error = null);
    try {
      await ref.read(gatewayProvider).settleRevenue(r.ownerId, r.month);
      ref.invalidate(adminContributionsProvider);
      ref.invalidate(revenueProvider);
    } catch (e) {
      setState(() => _error = e.toString());
    }
    if (mounted) setState(() => _busy = null);
  }

  @override
  Widget build(BuildContext context) {
    final contributions = ref.watch(adminContributionsProvider);
    final revenue = ref.watch(revenueProvider);
    return Scaffold(
      appBar: AppBar(title: const Text('贡献与月末分成')),
      body: contributions.when(
        loading: () => const Center(child: CircularProgressIndicator()),
        error: (e, _) => Center(child: Text('$e')),
        data: (c) => revenue.when(
          loading: () => const Center(child: CircularProgressIndicator()),
          error: (e, _) => Center(child: Text('$e')),
          data: (rows) => ListView(padding: const EdgeInsets.all(20), children: [
            if (_error != null) Text(_error!, style: const TextStyle(color: Colors.red)),
            ContributionView(data: c, admin: true),
            const Divider(height: 32),
            Text('月末分成（UTC 自然月）', style: Theme.of(context).textTheme.titleLarge),
            for (final r in rows)
              ListTile(
                title: Text('${r.email}  ${r.month}'),
                subtitle: Text('待结算 ${cny(r.pending)}，已结算 ${cny(r.paid)}'),
                trailing: widget.isOwner && r.pending > 0 && r.month.compareTo(DateTime.now().toUtc().toIso8601String().substring(0, 7)) < 0
                    ? TextButton(onPressed: _busy == null ? () => _settle(r) : null, child: Text(_busy == r.ownerId + r.month ? '结算中…' : '记录已结算'))
                    : null,
              ),
          ]),
        ),
      ),
    );
  }
}

class PaymentsScreen extends ConsumerStatefulWidget {
  const PaymentsScreen({super.key});

  @override
  ConsumerState<PaymentsScreen> createState() => _PaymentsScreenState();
}

class _PaymentsScreenState extends ConsumerState<PaymentsScreen> {
  String? _busy;
  String? _error;

  Future<void> _act(PaymentOrder order, bool complete) async {
    setState(() => _busy = order.id);
    setState(() => _error = null);
    try {
      final gateway = ref.read(gatewayProvider);
      if (complete) {
        await gateway.completePayment(order.id);
      } else {
        await gateway.cancelPayment(order.id);
      }
      ref.invalidate(paymentsProvider);
    } catch (e) {
      setState(() => _error = e.toString());
    }
    if (mounted) setState(() => _busy = null);
  }

  Future<void> _create(List<Profile> users) async {
    final result = await showDialog<Map<String, String>>(
      context: context,
      builder: (_) => _PaymentDialog(users: users),
    );
    if (result == null) return;
    setState(() => _error = null);
    try {
      await ref.read(gatewayProvider).createPayment(result['user']!, int.parse(result['amount']!));
      ref.invalidate(paymentsProvider);
    } catch (e) {
      setState(() => _error = e.toString());
    }
  }

  @override
  Widget build(BuildContext context) {
    final orders = ref.watch(paymentsProvider);
    final users = ref.watch(paymentUsersProvider);
    return Scaffold(
      appBar: AppBar(title: const Text('微信 RMB mock 充值')),
      floatingActionButton: users.when(
        data: (u) => FloatingActionButton(onPressed: () => _create(u), child: const Icon(Icons.add), tooltip: '新建 mock 订单'),
        loading: () => null,
        error: (_, __) => null,
      ),
      body: orders.when(
        loading: () => const Center(child: CircularProgressIndicator()),
        error: (e, _) => Center(child: Text('$e')),
        data: (items) => ListView(padding: const EdgeInsets.all(20), children: [
          const Text('仅总管理员可手动 mock 充值；不调用真实微信支付，也不实现回调。'),
          if (_error != null) Text(_error!, style: const TextStyle(color: Colors.red)),
          for (final o in items)
            ListTile(
              title: Text('${o.email}  ${cny(o.amount)}'),
              subtitle: Text('${o.status}  ${o.createdAt.toLocal()}'),
              trailing: o.status == 'pending'
                  ? Row(mainAxisSize: MainAxisSize.min, children: [
                      TextButton(onPressed: _busy == null ? () => _act(o, true) : null, child: const Text('完成并入账')),
                      TextButton(onPressed: _busy == null ? () => _act(o, false) : null, child: const Text('取消')),
                    ])
                  : null,
            ),
        ]),
      ),
    );
  }
}

class _PaymentDialog extends StatefulWidget {
  const _PaymentDialog({required this.users});
  final List<Profile> users;

  @override
  State<_PaymentDialog> createState() => _PaymentDialogState();
}

class _PaymentDialogState extends State<_PaymentDialog> {
  String? _user;
  final _amount = TextEditingController();

  @override
  void dispose() {
    _amount.dispose();
    super.dispose();
  }

  @override
  Widget build(BuildContext context) => AlertDialog(
        title: const Text('新建微信 RMB mock 订单'),
        content: Column(mainAxisSize: MainAxisSize.min, children: [
          DropdownButtonFormField<String>(
            value: _user,
            decoration: const InputDecoration(labelText: '成员'),
            items: [for (final u in widget.users) DropdownMenuItem(value: u.id, child: Text(u.email))],
            onChanged: (v) => setState(() => _user = v),
          ),
          TextField(controller: _amount, keyboardType: const TextInputType.numberWithOptions(decimal: true), decoration: const InputDecoration(labelText: '人民币金额（元）')),
        ]),
        actions: [
          TextButton(onPressed: () => Navigator.pop(context), child: const Text('取消')),
          FilledButton(onPressed: () {
            final yuan = double.tryParse(_amount.text);
            final amount = yuan == null ? null : (yuan * 100).round();
            if (_user != null && amount != null && amount > 0) {
              Navigator.pop(context, {'user': _user!, 'amount': amount.toString()});
            }
          }, child: const Text('创建订单')),
        ],
      );
}
