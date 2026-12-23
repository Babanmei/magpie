/// 编译期配置，通过 --dart-define-from-file=env.json 注入。
class Env {
  static const supabaseUrl = String.fromEnvironment('SUPABASE_URL');
  static const supabaseAnonKey = String.fromEnvironment('SUPABASE_ANON_KEY');
  static const gatewayUrl = String.fromEnvironment('GATEWAY_URL');

  static bool get isComplete =>
      supabaseUrl.isNotEmpty && supabaseAnonKey.isNotEmpty && gatewayUrl.isNotEmpty;
}
