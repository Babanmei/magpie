import 'dart:convert';
import 'dart:typed_data';

import 'package:http/http.dart' as http;

import '../models/admin.dart';
import '../models/ai_model.dart';
import '../models/chat_message.dart';
import '../models/conversation.dart';
import '../models/usage_summary.dart';
import 'sse.dart';

class GatewayException implements Exception {
  const GatewayException(this.code, this.message);
  final String code;
  final String message;

  @override
  String toString() => message;
}

class GatewayService {
  GatewayService({required this.baseUrl, required this.token, http.Client? client})
      : _client = client ?? http.Client();

  final String baseUrl;

  /// 每次请求时取最新 token，避免长时间停留后使用过期凭证。
  final Future<String> Function() token;
  final http.Client _client;

  void close() => _client.close();

  /// 是否开放注册。登录前调用，不带凭证。
  Future<bool> publicSignup() async {
    final res = await _client.get(Uri.parse('$baseUrl/site/config'));
    return res.statusCode == 200 && (jsonDecode(res.body) as Map<String, dynamic>)['public_signup'] == true;
  }

  Future<http.StreamedResponse> _sendRequest(http.Request req) async {
    final res = await _client.send(req);
    if (res.statusCode ~/ 100 == 2) return res;
    final text = await res.stream.bytesToString();
    var error = GatewayException('http_${res.statusCode}', '网关返回错误 ${res.statusCode}');
    try {
      final j = jsonDecode(text) as Map<String, dynamic>;
      error = GatewayException(j['code'] as String, j['message'] as String);
    } catch (_) {
      // 反向代理返回的非 JSON 错误页，保留默认说明
    }
    throw error;
  }

  Future<http.StreamedResponse> _send(String method, String path, [Object? body]) async {
    final req = http.Request(method, Uri.parse('$baseUrl$path'));
    req.headers['Authorization'] = 'Bearer ${await token()}';
    if (body != null) {
      req.headers['Content-Type'] = 'application/json';
      req.body = jsonEncode(body);
    }
    return _sendRequest(req);
  }

  Future<Map<String, dynamic>> _json(String method, String path, [Object? body]) async {
    final text = await (await _send(method, path, body)).stream.bytesToString();
    return text.isEmpty ? {} : jsonDecode(text) as Map<String, dynamic>;
  }

  Stream<SseEvent> chat(Map<String, dynamic> body) async* {
    final res = await _send('POST', '/v1/chat/stream', body);
    yield* parseSse(res.stream);
  }

  Future<void> cancel(String requestId) => _json('POST', '/v1/chat/requests/$requestId/cancel');

  Future<List<AiModel>> models() async => [
        for (final m in (await _json('GET', '/v1/models'))['models'] as List)
          AiModel.fromJson(m as Map<String, dynamic>),
      ];

  Future<MyUsage> myUsage() async => MyUsage.fromJson(await _json('GET', '/v1/me/usage'));
  Future<Profile> me() async => Profile.fromJson(await _json('GET', '/v1/me'));

  // ---- 加密会话：全部通过网关，不在 Supabase 直连 ----

  Future<List<Conversation>> conversations() async => [
        for (final c in (await _json('GET', '/v1/conversations'))['conversations'] as List)
          Conversation.fromJson((c as Map).cast<String, dynamic>()),
      ];

  Future<Conversation> createConversation(String model) async => Conversation.fromJson(
      await _json('POST', '/v1/conversations', {'model': model}));

  Future<void> updateConversation(String id, Map<String, dynamic> values) =>
      _json('PATCH', '/v1/conversations/$id', values);

  Future<void> deleteConversation(String id) => _json('DELETE', '/v1/conversations/$id');

  Future<List<ChatMessage>> messages(String conversationId) async => [
        for (final m in (await _json('GET', '/v1/conversations/$conversationId/messages'))['messages'] as List)
          ChatMessage.fromJson((m as Map).cast<String, dynamic>()),
      ];

  Future<bool> isGenerating(String conversationId) async =>
      (await _json('GET', '/v1/conversations/$conversationId/running'))['running'] == true;

  Future<Attachment> upload(String conversationId, String name, Uint8List bytes) async {
    final ext = name.contains('.') ? name.split('.').last.toLowerCase() : '';
    const mimeByExtension = {
      'png': 'image/png', 'jpg': 'image/jpeg', 'jpeg': 'image/jpeg', 'webp': 'image/webp', 'pdf': 'application/pdf',
    };
    final mime = mimeByExtension[ext];
    if (mime == null) throw Exception('不支持的文件类型: $name');
    final uri = Uri.parse('$baseUrl/v1/conversations/$conversationId/attachments').replace(
      queryParameters: {'name': name, 'mime_type': mime},
    );
    final req = http.Request('POST', uri);
    req.headers['Authorization'] = 'Bearer ${await token()}';
    req.headers['Content-Type'] = mime;
    req.bodyBytes = bytes;
    final text = await (await _sendRequest(req)).stream.bytesToString();
    final j = jsonDecode(text) as Map<String, dynamic>;
    final attachment = (j['attachment'] as Map).cast<String, dynamic>();
    return Attachment.fromJson(attachment);
  }

  // ---- 人民币钱包与贡献 Key ----

  Future<Map<String, dynamic>> wallet() => _json('GET', '/v1/me/wallet');
  Future<Map<String, dynamic>> myContributions() => _json('GET', '/v1/me/contributions');

  // ---- 管理员 ----

  Future<TeamUsage> teamUsage(String month) async =>
      TeamUsage.fromJson(await _json('GET', '/v1/admin/usage?month=$month'));

  Future<List<ProviderKeyInfo>> keys() async => [
        for (final k in (await _json('GET', '/v1/admin/keys'))['keys'] as List)
          ProviderKeyInfo.fromJson(k as Map<String, dynamic>),
      ];

  Future<void> createKey(Map<String, dynamic> body) => _json('POST', '/v1/admin/keys', body);
  Future<void> patchKey(String id, Map<String, dynamic> body) => _json('PATCH', '/v1/admin/keys/$id', body);
  Future<void> deleteKey(String id) => _json('DELETE', '/v1/admin/keys/$id');

  Future<List<Profile>> users() async => [
        for (final u in (await _json('GET', '/v1/admin/users'))['users'] as List)
          Profile.fromJson(u as Map<String, dynamic>),
      ];
  Future<void> patchUser(String id, Map<String, dynamic> body) => _json('PATCH', '/v1/admin/users/$id', body);

  Future<Map<String, dynamic>> adminContributions({String ownerId = ''}) =>
      _json('GET', '/v1/admin/contributions${ownerId.isEmpty ? '' : '?owner_id=$ownerId'}');
  Future<Map<String, dynamic>> adminRevenue() => _json('GET', '/v1/admin/revenue');
  Future<Map<String, dynamic>> payments() => _json('GET', '/v1/admin/payments');
  Future<Map<String, dynamic>> createPayment(String userId, int amountFen) =>
      _json('POST', '/v1/admin/payments', {'user_id': userId, 'amount_cny_fen': amountFen});
  Future<Map<String, dynamic>> completePayment(String id) => _json('POST', '/v1/admin/payments/$id/complete');
  Future<Map<String, dynamic>> cancelPayment(String id) => _json('POST', '/v1/admin/payments/$id/cancel');
  Future<Map<String, dynamic>> settleRevenue(String ownerId, String month) =>
      _json('POST', '/v1/admin/revenue/settle', {'owner_id': ownerId, 'billing_month': month});
}
