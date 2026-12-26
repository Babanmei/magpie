class UsageRow {
  const UsageRow({required this.key, required this.requests, required this.charged, required this.costCnyFen, this.costMicroUsd = 0});

  factory UsageRow.fromJson(Map<String, dynamic> j) => UsageRow(
        key: j['key'] as String? ?? '',
        requests: j['requests'] as int,
        charged: j['charged_tokens'] as int,
        costCnyFen: j['cost_cny_fen'] as int? ?? 0,
        costMicroUsd: j['cost_micro_usd'] as int? ?? 0,
      );

  final String key;
  final int requests;
  final int charged;
  final int costCnyFen;
  // 旧历史 USD 字段仅作兼容；新请求的费用始终使用人民币分。
  final int costMicroUsd;

  String get cost => '¥${(costCnyFen / 100).toStringAsFixed(2)}';
}

List<UsageRow> _rows(Object? v) =>
    [for (final e in (v as List? ?? const [])) UsageRow.fromJson((e as Map).cast<String, dynamic>())];

class MyUsage {
  const MyUsage({required this.limit, required this.used, required this.reserved, required this.byModel});

  factory MyUsage.fromJson(Map<String, dynamic> j) => MyUsage(
        limit: j['monthly_token_limit'] as int,
        used: j['tokens_used_month'] as int,
        reserved: j['tokens_reserved'] as int,
        byModel: _rows(j['by_model']),
      );

  final int limit;
  final int used;
  final int reserved;
  final List<UsageRow> byModel;

  double get ratio => limit == 0 ? 1 : (used / limit).clamp(0, 1).toDouble();
}

class TeamUsage {
  const TeamUsage({required this.total, required this.sections});

  factory TeamUsage.fromJson(Map<String, dynamic> j) => TeamUsage(
        total: _rows(j['total']).firstOrNull,
        sections: {
          '按成员': _rows(j['by_user']),
          '按模型': _rows(j['by_model']),
          '按厂商': _rows(j['by_provider']),
          '按 Key': _rows(j['by_key']),
        },
      );

  final UsageRow? total;
  final Map<String, List<UsageRow>> sections;
}
