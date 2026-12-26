String cny(int fen) => '¥${(fen / 100).toStringAsFixed(2)}';

class WalletInfo {
  const WalletInfo({required this.balance, required this.available, required this.reserved});
  factory WalletInfo.fromJson(Map<String, dynamic> j) => WalletInfo(
        balance: j['balance_cny_fen'] as int? ?? 0,
        available: j['available_cny_fen'] as int? ?? 0,
        reserved: j['reserved_cny_fen'] as int? ?? 0,
      );
  final int balance;
  final int available;
  final int reserved;
}

class WalletTransaction {
  const WalletTransaction({required this.id, required this.kind, required this.amount, required this.balanceAfter, required this.note, required this.createdAt});
  factory WalletTransaction.fromJson(Map<String, dynamic> j) => WalletTransaction(
        id: j['id'] as int,
        kind: j['kind'] as String? ?? 'adjustment',
        amount: j['amount_cny_fen'] as int? ?? 0,
        balanceAfter: j['balance_after_cny_fen'] as int? ?? 0,
        note: j['note'] as String? ?? '',
        createdAt: DateTime.tryParse(j['created_at'] as String? ?? '') ?? DateTime.fromMillisecondsSinceEpoch(0),
      );
  final int id;
  final String kind;
  final int amount;
  final int balanceAfter;
  final String note;
  final DateTime createdAt;
}

class ContributionKey {
  const ContributionKey({required this.id, required this.provider, required this.label, required this.ownerEmail, required this.models, required this.limit, required this.shareBp, required this.used, required this.charge, required this.pending, required this.paid});
  factory ContributionKey.fromJson(Map<String, dynamic> j) => ContributionKey(
        id: j['id'] as String,
        provider: j['provider'] as String? ?? '',
        label: j['label'] as String? ?? '',
        ownerEmail: j['owner_email'] as String? ?? '',
        models: [for (final m in (j['allowed_models'] as List? ?? const [])) m.toString()],
        limit: j['monthly_token_limit'] as int?,
        shareBp: j['revenue_share_bp'] as int? ?? 0,
        used: j['tokens_used_month'] as int? ?? 0,
        charge: j['charge_cny_fen'] as int? ?? 0,
        pending: j['pending_cny_fen'] as int? ?? 0,
        paid: j['paid_cny_fen'] as int? ?? 0,
      );
  final String id;
  final String provider;
  final String label;
  final String ownerEmail;
  final List<String> models;
  final int? limit;
  final int shareBp;
  final int used;
  final int charge;
  final int pending;
  final int paid;
}

class ContributionUser {
  const ContributionUser({required this.email, required this.requests, required this.charged, required this.charge, required this.share});
  factory ContributionUser.fromJson(Map<String, dynamic> j) => ContributionUser(
        email: j['email'] as String? ?? '',
        requests: j['requests'] as int? ?? 0,
        charged: j['charged_tokens'] as int? ?? 0,
        charge: j['charge_cny_fen'] as int? ?? 0,
        share: j['revenue_share_cny_fen'] as int? ?? 0,
      );
  final String email;
  final int requests;
  final int charged;
  final int charge;
  final int share;
}

class Contributions {
  const Contributions({required this.keys, required this.users});
  factory Contributions.fromJson(Map<String, dynamic> j) => Contributions(
        keys: [for (final k in (j['keys'] as List? ?? const [])) ContributionKey.fromJson((k as Map).cast<String, dynamic>())],
        users: [for (final u in (j['users'] as List? ?? const [])) ContributionUser.fromJson((u as Map).cast<String, dynamic>())],
      );
  final List<ContributionKey> keys;
  final List<ContributionUser> users;
}

class RevenueSummary {
  const RevenueSummary({required this.ownerId, required this.email, required this.month, required this.pending, required this.paid});
  factory RevenueSummary.fromJson(Map<String, dynamic> j) => RevenueSummary(
        ownerId: j['owner_id'] as String? ?? '',
        email: j['owner_email'] as String? ?? '',
        month: j['billing_month'] as String? ?? '',
        pending: j['pending_cny_fen'] as int? ?? 0,
        paid: j['paid_cny_fen'] as int? ?? 0,
      );
  final String ownerId;
  final String email;
  final String month;
  final int pending;
  final int paid;
}

class PaymentOrder {
  const PaymentOrder({required this.id, required this.userId, required this.email, required this.amount, required this.status, required this.createdAt});
  factory PaymentOrder.fromJson(Map<String, dynamic> j) => PaymentOrder(
        id: j['id'] as String,
        userId: j['user_id'] as String,
        email: j['user_email'] as String? ?? '',
        amount: j['amount_cny_fen'] as int? ?? 0,
        status: j['status'] as String? ?? 'pending',
        createdAt: DateTime.tryParse(j['created_at'] as String? ?? '') ?? DateTime.fromMillisecondsSinceEpoch(0),
      );
  final String id;
  final String userId;
  final String email;
  final int amount;
  final String status;
  final DateTime createdAt;
}
