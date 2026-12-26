import 'dart:io';
import 'dart:typed_data';

import 'package:flutter/material.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:magpie/models/admin.dart';
import 'package:magpie/models/ai_model.dart';
import 'package:magpie/models/chat_message.dart';
import 'package:magpie/models/conversation.dart';
import 'package:magpie/providers/auth_provider.dart';
import 'package:magpie/providers/chat_provider.dart';
import 'package:magpie/screens/chat_screen.dart';
import 'package:magpie/services/gateway_service.dart';
import 'package:magpie/services/sse.dart';
import 'package:magpie/services/supabase_service.dart';

class FakeDb implements SupabaseService {
  List<Conversation> convs = [];
  List<ChatMessage> saved = [];

  @override
  Future<List<Conversation>> conversations() async => convs;
  @override
  Future<Conversation> createConversation(String model) async {
    final c = Conversation(id: 'c1', title: '新对话', model: model);
    convs = [c];
    return c;
  }

  @override
  Future<List<ChatMessage>> messages(String id) async => saved;
  @override
  dynamic noSuchMethod(Invocation i) => super.noSuchMethod(i);
}

class FakeGateway implements GatewayService {
  FakeGateway(this.reply);
  final Stream<SseEvent> Function(Map<String, dynamic> body) reply;
  final bodies = <Map<String, dynamic>>[];
  FakeDb? db;

  @override
  Future<List<Conversation>> conversations() async => db!.conversations();
  @override
  Future<Conversation> createConversation(String model) => db!.createConversation(model);
  @override
  Future<List<ChatMessage>> messages(String id) => db!.messages(id);
  @override
  Future<void> updateConversation(String id, Map<String, dynamic> values) async {}
  @override
  Future<void> deleteConversation(String id) async {}
  @override
  Future<bool> isGenerating(String id) async => false;
  @override
  Future<Attachment> upload(String id, String name, Uint8List bytes) =>
      throw UnimplementedError();

  @override
  Stream<SseEvent> chat(Map<String, dynamic> body) {
    bodies.add(body);
    return reply(body);
  }

  @override
  Future<List<AiModel>> models() async => const [
        AiModel(
          id: 'm1',
          provider: 'openai',
          displayName: '模型一',
          supportsImage: true,
          supportsPdf: false,
          supportsTools: true,
          creditMultiplier: 1,
        ),
      ];
  @override
  dynamic noSuchMethod(Invocation i) => super.noSuchMethod(i);
}

const profile = Profile(id: 'u', email: 'a@b.c', displayName: 'a', role: 'member', isActive: true, limit: 1, used: 0);

void main() {
  late FakeDb db;

  Future<FakeGateway> pump(WidgetTester t, Stream<SseEvent> Function(Map<String, dynamic>) reply) async {
    db = FakeDb();
    final gw = FakeGateway(reply);
    gw.db = db;
    await t.pumpWidget(ProviderScope(
      overrides: [
        supabaseServiceProvider.overrideWithValue(db),
        gatewayProvider.overrideWithValue(gw),
        userIdProvider.overrideWith((_) => Stream.value('u')),
        profileProvider.overrideWith((_) async => profile),
      ],
      child: const MaterialApp(home: ChatScreen(profile: profile)),
    ));
    await t.pumpAndSettle();
    return gw;
  }

  Future<void> send(WidgetTester t, String text) async {
    await t.enterText(find.byType(TextField), text);
    await t.tap(find.byTooltip('发送'));
    await t.pumpAndSettle(const Duration(milliseconds: 50));
  }

  testWidgets('发送消息并显示落库后的回复', (t) async {
    final gw = await pump(t, (_) async* {
      yield const SseEvent('start', {});
      yield const SseEvent('delta', {'text': '回复内容'});
      db.saved = const [
        ChatMessage(role: 'user', text: '你好'),
        ChatMessage(role: 'assistant', text: '回复内容', model: 'm1'),
      ];
      yield const SseEvent('done', {'stop_reason': 'end_turn'});
    });
    await send(t, '你好');
    expect(gw.bodies.single['text'], '你好');
    expect(gw.bodies.single['model'], 'm1');
    expect(gw.bodies.single.containsKey('tools'), isFalse);
    expect(find.text('回复内容', findRichText: true), findsOneWidget);
    expect(find.byTooltip('发送'), findsOneWidget);
  });

  testWidgets('服务端撤回输入时恢复到输入框并提示原因', (t) async {
    await pump(t, (_) async* {
      yield const SseEvent('error', {'code': 'no_available_key', 'message': '模型繁忙', 'rolled_back': true});
    });
    await send(t, '别丢掉我');
    expect(find.text('模型繁忙'), findsOneWidget);
    expect(t.widget<TextField>(find.byType(TextField)).controller!.text, '别丢掉我');
  });

  testWidgets('额度不足等 HTTP 错误同样恢复输入', (t) async {
    await pump(t, (_) => Stream.error(const GatewayException('quota_exceeded', '本月额度已用完')));
    await send(t, 'x');
    expect(find.text('本月额度已用完'), findsOneWidget);
    expect(t.widget<TextField>(find.byType(TextField)).controller!.text, 'x');
  });

  testWidgets('写文件需要确认，拒绝后不落盘并把结果回传给模型', (t) async {
    final dir = Directory.systemTemp.createTempSync('magpie');
    addTearDown(() => dir.deleteSync(recursive: true));
    final gw = await pump(t, (body) async* {
      if (body.containsKey('tool_results')) {
        yield const SseEvent('done', {'stop_reason': 'end_turn'});
      } else {
        yield const SseEvent('tool_call', {
          'id': 'call_1',
          'name': 'write_local_file',
          'arguments': {'path': 'a.txt', 'content': '危险内容'},
        });
        yield const SseEvent('done', {'stop_reason': 'tool_use'});
      }
    });
    final container = ProviderScope.containerOf(t.element(find.byType(ChatScreen)));
    container.read(chatProvider.notifier).setWorkspace(dir.path);
    await t.pump();
    await t.enterText(find.byType(TextField), '改文件');
    await t.tap(find.byTooltip('发送'));
    // 生成中有持续动画，不能用 pumpAndSettle
    for (var i = 0; i < 10; i++) {
      await t.pump(const Duration(milliseconds: 100));
    }
    expect(find.text('危险内容'), findsOneWidget);
    expect(gw.bodies, hasLength(1));
    await t.tap(find.text('拒绝'));
    await t.pumpAndSettle();
    expect(gw.bodies, hasLength(2));
    final result = (gw.bodies[1]['tool_results'] as List).single as Map;
    expect(result['tool_call_id'], 'call_1');
    expect(result['is_error'], isTrue);
    expect(dir.listSync(), isEmpty);
  });
}
