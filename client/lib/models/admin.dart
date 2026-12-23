class Profile {
  const Profile({
    required this.id,
    required this.email,
    required this.displayName,
    required this.role,
    required this.isActive,
    required this.limit,
    required this.used,
  });

  factory Profile.fromJson(Map<String, dynamic> j) => Profile(
        id: j['id'] as String,
        email: j['email'] as String,
        displayName: j['display_name'] as String,
        role: j['role'] as String,
        isActive: j['is_active'] as bool,
        limit: j['monthly_token_limit'] as int,
        used: j['tokens_used_month'] as int,
      );

  final String id;
  final String email;
  final String displayName;
  final String role;
  final bool isActive;
  final int limit;
  final int used;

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

  bool get isCooling => cooldownUntil?.isAfter(DateTime.now()) ?? false;
}
