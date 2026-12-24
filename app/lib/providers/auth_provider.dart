import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:supabase_flutter/supabase_flutter.dart';

import '../config/env.dart';
import '../models/admin.dart';
import '../services/gateway_service.dart';
import '../services/supabase_service.dart';

final supabaseServiceProvider = Provider((_) => SupabaseService(Supabase.instance.client));

final gatewayProvider = Provider((ref) {
  final g = GatewayService(baseUrl: Env.gatewayUrl, token: ref.watch(supabaseServiceProvider).accessToken);
  ref.onDispose(g.close);
  return g;
});

/// 管理员是否开放注册；读取失败按未开放处理，数据库会做最终校验。
final publicSignupProvider = FutureProvider.autoDispose<bool>((ref) => ref.read(gatewayProvider).publicSignup());

/// 当前登录用户 ID。只在用户变化时通知，token 刷新不会触发界面重建。
final userIdProvider = StreamProvider<String?>((_) =>
    Supabase.instance.client.auth.onAuthStateChange.map((s) => s.session?.user.id).distinct());

final profileProvider = FutureProvider<Profile?>((ref) async {
  final uid = await ref.watch(userIdProvider.future);
  return uid == null ? null : ref.read(supabaseServiceProvider).profile();
});
