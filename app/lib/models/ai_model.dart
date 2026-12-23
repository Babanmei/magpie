/// 对应 GET /v1/models。
class AiModel {
  const AiModel({
    required this.id,
    required this.provider,
    required this.displayName,
    required this.supportsImage,
    required this.supportsPdf,
    required this.supportsTools,
    required this.creditMultiplier,
  });

  factory AiModel.fromJson(Map<String, dynamic> j) => AiModel(
        id: j['model'] as String,
        provider: j['provider'] as String,
        displayName: j['display_name'] as String,
        supportsImage: j['supports_image'] as bool,
        supportsPdf: j['supports_pdf'] as bool,
        supportsTools: j['supports_tools'] as bool,
        creditMultiplier: (j['credit_multiplier'] as num).toDouble(),
      );

  final String id;
  final String provider;
  final String displayName;
  final bool supportsImage;
  final bool supportsPdf;
  final bool supportsTools;
  final double creditMultiplier;

  bool supports(String kind) => kind == 'pdf' ? supportsPdf : supportsImage;

  List<String> get allowedExtensions => [
        if (supportsImage) ...['png', 'jpg', 'jpeg', 'webp'],
        if (supportsPdf) 'pdf',
      ];
}
