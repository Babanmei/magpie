import 'package:supabase_flutter/supabase_flutter.dart';

/// Supabase 只用于登录和 Token 刷新。档案、聊天内容、附件和钱包全部经网关访问，
/// 不直接操作已 revoke 的会话、消息、Storage 或业务表。
class SupabaseService {
  SupabaseService(this._db);
  final SupabaseClient _db;

  Future<String> accessToken() async {
    var session = _db.auth.currentSession;
    if (session != null && session.isExpired) {
      session = (await _db.auth.refreshSession()).session;
    }
    if (session == null) throw const AuthException('登录已失效，请重新登录');
    return session.accessToken;
  }

  Future<void> signIn(String email, String password) =>
      _db.auth.signInWithPassword(email: email, password: password);
  Future<void> signUp(String email, String password) => _db.auth.signUp(email: email, password: password);
  Future<void> signOut() => _db.auth.signOut();
}
