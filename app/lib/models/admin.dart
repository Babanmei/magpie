class Profile {
  const Profile({
    required this.id,
    required this.email,
    required this.displayName,
    required this.role,
    required this.isActive,
    required this.limit,
    required this.used,
    this.balanceFen = 0,
    this.isOwner = false,
  });

  factory Profile.fromJson(Map<String, dynamic> j) => Profile(
        id: j['id'] as String,
        email: j['email'] as String,
        displayName: j['display_name'] as String,
        role: j['role'] as String,
        isActive: j['is_active'] as bool,
        limit: j['monthly_token_limit'] as int,
        used: j['tokens_used_month'] as int,
        balanceFen: j['balance_cny_fen'] as int? ?? 0,
        isOwner: j['is_owner'] as bool? ?? false,
      );

  final String id;
  final String email;
  final String displayName;
  final String role;
  final bool isActive;
  final int limit;
  final int used;
  final int balanceFen;
  final bool isOwner;

  bool get isAdmin => isActive && role == 'admin';
}

/// Key 池条目；服务端不会返回明文或密文，只有末 4 位。
class ProviderKeyInfo {
  const ProviderKeyInfo({
    required this.id,
    required this.provider,
    required this.label,
    required this.hint,
    required this.status,
    required this.priority,
    required this.weight,
    this.cooldownUntil,
    this.lastError,
    this.ownerId = '',
    this.ownerEmail = '',
    this.allowedModels = const [],
    this.monthlyTokenLimit,
    this.revenueShareBp = 0,
    this.tokensUsed = 0,
    this.chargeCnyFen = 0,
  });

  factory ProviderKeyInfo.fromJson(Map<String, dynamic> j) => ProviderKeyInfo(
        id: j['id'] as String,
        provider: j['provider'] as String,
        label: j['label'] as String,
        hint: j['key_hint'] as String,
        status: j['status'] as String,
        priority: j['priority'] as int,
        weight: j['weight'] as int,
        cooldownUntil: DateTime.tryParse(j['cooldown_until'] as String? ?? ''),
        lastError: j['last_error'] as String?,
        ownerId: j['owner_id'] as String? ?? '',
        ownerEmail: j['owner_email'] as String? ?? '',
        allowedModels: [for (final m in (j['allowed_models'] as List? ?? const [])) m.toString()],
        monthlyTokenLimit: j['monthly_token_limit'] as int?,
        revenueShareBp: j['revenue_share_bp'] as int? ?? 0,
        tokensUsed: j['tokens_used_month'] as int? ?? 0,
        chargeCnyFen: j['charge_cny_fen'] as int? ?? 0,
      );

  final String id;
  final String provider;
  final String label;
  final String hint;
  final String status;
  final int priority;
  final int weight;
  final DateTime? cooldownUntil;
  final String? lastError;
  final String ownerId;
  final String ownerEmail;
  final List<String> allowedModels;
  final int? monthlyTokenLimit;
  final int revenueShareBp;
  final int tokensUsed;
  final int chargeCnyFen;

  bool get isCooling => cooldownUntil?.isAfter(DateTime.now()) ?? false;
}
