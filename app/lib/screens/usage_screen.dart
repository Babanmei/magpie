import 'package:flutter/material.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';

import '../models/usage_summary.dart';
import '../providers/auth_provider.dart';

final _myUsage = FutureProvider.autoDispose((ref) => ref.read(gatewayProvider).myUsage());
final _teamUsage =
    FutureProvider.autoDispose.family<TeamUsage, String>((ref, month) => ref.read(gatewayProvider).teamUsage(month));

class UsageScreen extends StatelessWidget {
  const UsageScreen({super.key, required this.isAdmin});
  final bool isAdmin;

  @override
  Widget build(BuildContext context) => DefaultTabController(
        length: isAdmin ? 2 : 1,
        child: Scaffold(
          appBar: AppBar(
            title: const Text('用量'),
            bottom: isAdmin ? const TabBar(tabs: [Tab(text: '我的'), Tab(text: '全队')]) : null,
          ),
          body: TabBarView(children: [const _Mine(), if (isAdmin) const _Team()]),
        ),
      );
}

class _Mine extends ConsumerWidget {
  const _Mine();

  @override
  Widget build(BuildContext context, WidgetRef ref) => ref.watch(_myUsage).when(
        loading: () => const Center(child: CircularProgressIndicator()),
        error: (e, _) => Center(child: Text('$e')),
        data: (u) => ListView(padding: const EdgeInsets.all(20), children: [
          Text('本月已用 ${u.used} / ${u.limit}', style: Theme.of(context).textTheme.titleMedium),
          const SizedBox(height: 8),
          LinearProgressIndicator(value: u.ratio),
          if (u.reserved > 0)
            Padding(padding: const EdgeInsets.only(top: 8), child: Text('生成中预占 ${u.reserved}')),
          const SizedBox(height: 20),
          UsageTable('按模型', u.byModel),
        ]),
      );
}

class _Team extends ConsumerStatefulWidget {
  const _Team();

  @override
  ConsumerState<_Team> createState() => _TeamState();
}

class _TeamState extends ConsumerState<_Team> {
  // 账期按 UTC 划分，与服务端一致
  DateTime _month = DateTime.utc(DateTime.now().toUtc().year, DateTime.now().toUtc().month);

  void _shift(int n) => setState(() => _month = DateTime.utc(_month.year, _month.month + n));

  @override
  Widget build(BuildContext context) {
    final month = '${_month.year}-${_month.month.toString().padLeft(2, '0')}';
    return Column(children: [
      Row(mainAxisAlignment: MainAxisAlignment.center, children: [
        IconButton(tooltip: '上个月', onPressed: () => _shift(-1), icon: const Icon(Icons.chevron_left)),
        Text(month),
        IconButton(tooltip: '下个月', onPressed: () => _shift(1), icon: const Icon(Icons.chevron_right)),
      ]),
      Expanded(
        child: ref.watch(_teamUsage(month)).when(
              loading: () => const Center(child: CircularProgressIndicator()),
              error: (e, _) => Center(child: Text('$e')),
              data: (u) => ListView(padding: const EdgeInsets.all(20), children: [
                Text(
                  u.total == null ? '本月没有用量' : '合计 ${u.total!.requests} 次，${u.total!.charged} Token，${u.total!.cost}',
                  style: Theme.of(context).textTheme.titleMedium,
                ),
                for (final s in u.sections.entries)
                  Padding(padding: const EdgeInsets.only(top: 20), child: UsageTable(s.key, s.value)),
              ]),
            ),
      ),
    ]);
  }
}

class UsageTable extends StatelessWidget {
  const UsageTable(this.title, this.rows, {super.key});
  final String title;
  final List<UsageRow> rows;

  @override
  Widget build(BuildContext context) => SingleChildScrollView(
        scrollDirection: Axis.horizontal,
        child: DataTable(
          columns: [
            DataColumn(label: Text(title)),
            const DataColumn(label: Text('次数'), numeric: true),
            const DataColumn(label: Text('计费 Token'), numeric: true),
            const DataColumn(label: Text('成本'), numeric: true),
          ],
          rows: [
            for (final r in rows)
              DataRow(cells: [
                DataCell(Text(r.key)),
                DataCell(Text('${r.requests}')),
                DataCell(Text('${r.charged}')),
                DataCell(Text(r.cost)),
              ]),
          ],
        ),
      );
}
