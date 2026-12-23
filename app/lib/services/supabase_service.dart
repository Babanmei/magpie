import 'dart:typed_data';

import 'package:supabase_flutter/supabase_flutter.dart';
import 'package:uuid/uuid.dart';

import '../models/admin.dart';
import '../models/chat_message.dart';
import '../models/conversation.dart';

const _bucket = 'chat-attachments';

const mimeByExtension = {
  'png': 'image/png',
  'jpg': 'image/jpeg',
  'jpeg': 'image/jpeg',
  'webp': 'image/webp',
  'pdf': 'application/pdf',
};

/// 直连 Supabase 的部分：登录、会话、读取消息、上传附件，全部受 RLS 约束。
class SupabaseService {
  SupabaseService(this._db);
  final SupabaseClient _db;

  String get userId => _db.auth.currentUser!.id;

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

  Future<Profile> profile() async =>
      Profile.fromJson(await _db.from('profiles').select().eq('id', userId).single());

  Future<List<Conversation>> conversations() async => [
        for (final j in await _db.from('conversations').select().order('updated_at', ascending: false).limit(200))
          Conversation.fromJson(j),
      ];

  Future<Conversation> createConversation(String model) async => Conversation.fromJson(
      await _db.from('conversations').insert({'user_id': userId, 'model': model}).select().single());

  Future<void> updateConversation(String id, Map<String, dynamic> values) =>
      _db.from('conversations').update(values).eq('id', id);

  /// 先删附件再删会话：反过来会丢失路径，留下无人引用的文件。
  Future<void> deleteConversation(String id) async {
    final folder = '$userId/$id';
    while (true) {
      final files = await _db.storage.from(_bucket).list(path: folder);
      if (files.isEmpty) break;
      final removed = await _db.storage.from(_bucket).remove([for (final f in files) '$folder/${f.name}']);
      if (removed.isEmpty) break;
    }
    await _db.from('conversations').delete().eq('id', id);
  }

  Future<List<ChatMessage>> messages(String conversationId) async {
    // 只取最近 500 条，按 seq 排序（created_at 可能相同）
    final rows = await _db
        .from('messages')
        .select()
        .eq('conversation_id', conversationId)
        .order('seq', ascending: false)
        .limit(500);
    return [for (final j in rows.reversed) ChatMessage.fromJson(j)];
  }

  Future<bool> isGenerating(String conversationId) async {
    final rows = await _db
        .from('chat_requests')
        .select('id')
        .eq('conversation_id', conversationId)
        .eq('status', 'running')
        .gt('expires_at', DateTime.now().toUtc().toIso8601String());
    return rows.isNotEmpty;
  }

  Future<Attachment> upload(String conversationId, String name, Uint8List bytes) async {
    final ext = name.contains('.') ? name.split('.').last.toLowerCase() : '';
    final mime = mimeByExtension[ext];
    if (mime == null) throw Exception('不支持的文件类型: $name');
    // 对象名用 UUID：避免中文或特殊字符，也不会覆盖同名文件
    final path = '$userId/$conversationId/${const Uuid().v4()}.$ext';
    await _db.storage.from(_bucket).uploadBinary(path, bytes, fileOptions: FileOptions(contentType: mime));
    return Attachment(path: path, mimeType: mime, name: name, kind: ext == 'pdf' ? 'pdf' : 'image');
  }
}
