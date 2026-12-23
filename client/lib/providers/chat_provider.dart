import 'dart:async';
import 'dart:typed_data';

import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:http/http.dart' as http;
import 'package:uuid/uuid.dart';

import '../models/chat_message.dart';
import '../models/conversation.dart';
import '../services/gateway_service.dart';
import '../services/local_tool_executor.dart';
import '../services/supabase_service.dart';
import 'auth_provider.dart';

/// 已选择但尚未上传的文件。
class PendingFile {
  const PendingFile(this.name, this.bytes);
  final String name;
  final Uint8List bytes;

  String get kind => name.toLowerCase().endsWith('.pdf') ? 'pdf' : 'image';
}

class Draft {
  const Draft(this.text, this.files);
  final String text;
  final List<PendingFile> files;
}

/// 等待用户确认的写文件操作。
class ToolConfirmation {
  ToolConfirmation(this.call);
  final ToolCall call;
  final _answer = Completer<bool>();

  Future<bool> get result => _answer.future;

  void answer(bool ok) {
    if (!_answer.isCompleted) _answer.complete(ok);
  }
}

class ChatState {
  const ChatState({
    this.conversations = const [],
    this.current,
    this.messages = const [],
    this.busyIn,
    this.streamText = '',
    this.model,
    this.workspace,
    this.notice,
    this.restored,
    this.confirmation,
  });

  final List<Conversation> conversations;
  final Conversation? current;
  final List<ChatMessage> messages;

  /// 正在生成的会话 ID；为空表示空闲。
  final String? busyIn;
  final String streamText;
  final String? model;
  final String? workspace;
  final String? notice;

  /// 服务端撤回了输入，界面应把它放回输入框。
  final Draft? restored;
  final ToolConfirmation? confirmation;

  bool get busy => busyIn != null;
  bool get streamingHere => busyIn != null && busyIn == current?.id;

  static const _keep = Object();

  ChatState copyWith({
    List<Conversation>? conversations,
    Object? current = _keep,
    List<ChatMessage>? messages,
    Object? busyIn = _keep,
    String? streamText,
    String? model,
    Object? workspace = _keep,
    Object? notice = _keep,
    Object? restored = _keep,
    Object? confirmation = _keep,
  }) =>
      ChatState(
        conversations: conversations ?? this.conversations,
        current: identical(current, _keep) ? this.current : current as Conversation?,
        messages: messages ?? this.messages,
        busyIn: identical(busyIn, _keep) ? this.busyIn : busyIn as String?,
        streamText: streamText ?? this.streamText,
        model: model ?? this.model,
        workspace: identical(workspace, _keep) ? this.workspace : workspace as String?,
        notice: identical(notice, _keep) ? this.notice : notice as String?,
        restored: identical(restored, _keep) ? this.restored : restored as Draft?,
        confirmation: identical(confirmation, _keep) ? this.confirmation : confirmation as ToolConfirmation?,
      );
}

final chatProvider = NotifierProvider<ChatController, ChatState>(ChatController.new);

class ChatController extends Notifier<ChatState> {
  SupabaseService get _db => ref.read(supabaseServiceProvider);
  GatewayService get _gateway => ref.read(gatewayProvider);

  String? _requestId;
  bool _stopped = false;
  int _epoch = 0; // 切换账号后，旧账号未完成的异步任务不得再写入状态

  @override
  ChatState build() {
    final uid = ref.watch(userIdProvider).valueOrNull;
    _epoch++;
    _requestId = null;
    if (uid != null) Future.microtask(refreshConversations);
    return const ChatState();
  }

  Future<void> refreshConversations() async {
    final epoch = _epoch;
    try {
      final list = await _db.conversations();
      if (epoch != _epoch) return;
      final id = state.current?.id;
      state = state.copyWith(
        conversations: list,
        current: list.where((c) => c.id == id).firstOrNull ?? state.current,
      );
    } catch (e) {
      if (epoch == _epoch) _notify('加载会话失败：$e');
    }
  }

  void _notify(String text) => state = state.copyWith(notice: text);
  void clearNotice() => state = state.copyWith(notice: null);
  void clearRestored() => state = state.copyWith(restored: null);
  void setWorkspace(String? path) => state = state.copyWith(workspace: path);

  void newConversation() => state = state.copyWith(current: null, messages: const []);

  Future<void> open(Conversation c) async {
    state = state.copyWith(current: c, messages: const [], model: c.model);
    await _reload(c.id);
  }

  Future<void> _reload(String id) async {
    final epoch = _epoch;
    try {
      final list = await _db.messages(id);
      if (epoch == _epoch && state.current?.id == id) state = state.copyWith(messages: list);
    } catch (e) {
      if (epoch == _epoch) _notify('加载消息失败：$e');
    }
  }

  /// 切换模型只更新会话字段，历史与界面不变。
  Future<void> selectModel(String model) async {
    state = state.copyWith(model: model);
    final c = state.current;
    if (c == null) return;
    try {
      await _db.updateConversation(c.id, {'model': model});
    } catch (e) {
      _notify('切换模型失败：$e');
    }
  }

  Future<void> rename(Conversation c, String title) async {
    try {
      await _db.updateConversation(c.id, {'title': title});
      await refreshConversations();
    } catch (e) {
      _notify('重命名失败：$e');
    }
  }

  Future<void> delete(Conversation c) async {
    if (state.busyIn == c.id) {
      _notify('正在生成，请先停止');
      return;
    }
    try {
      await _db.deleteConversation(c.id);
      if (state.current?.id == c.id) newConversation();
      state = state.copyWith(conversations: [
        for (final x in state.conversations)
          if (x.id != c.id) x,
      ]);
    } catch (e) {
      _notify('删除失败：$e');
    }
  }

  Future<void> send(String model, String text, List<PendingFile> files, {required bool useTools}) async {
    if (state.busy) return;
    final epoch = _epoch;
    _stopped = false;
    state = state.copyWith(busyIn: state.current?.id ?? '', streamText: '', notice: null);
    var restore = true; // 首轮请求被接受之前失败，都应把输入还给用户
    try {
      var conv = state.current;
      if (conv == null) {
        conv = await _db.createConversation(model);
        if (epoch != _epoch) return;
        state = state.copyWith(current: conv, conversations: [conv, ...state.conversations], busyIn: conv.id);
      }
      final id = conv.id;
      final attachments = <Attachment>[];
      for (final f in files) {
        attachments.add(await _db.upload(id, f.name, f.bytes));
      }
      if (epoch != _epoch) return;
      if (state.current?.id == id) {
        state = state.copyWith(
          messages: [...state.messages, ChatMessage(role: 'user', text: text, attachments: attachments)],
        );
      }
      final root = useTools ? state.workspace : null;
      final executor = root == null ? null : LocalToolExecutor(root);
      restore = await _loop(
          epoch,
          id,
          {
            'conversation_id': id,
            'model': model,
            'text': text,
            'attachments': [for (final a in attachments) a.toJson()],
            if (executor != null) 'tools': LocalToolExecutor.toolNames,
          },
          executor);
    } on GatewayException catch (e) {
      if (epoch == _epoch) _notify(e.message);
    } catch (e) {
      if (epoch == _epoch) _notify('发送失败：$e');
    } finally {
      if (epoch == _epoch) {
        final id = state.busyIn;
        if (id != null && id.isNotEmpty) await _reload(id);
        if (epoch == _epoch) {
          state = state.copyWith(
            busyIn: null,
            streamText: '',
            confirmation: null,
            restored: restore ? Draft(text, files) : null,
          );
          await refreshConversations();
        }
      }
    }
  }

  /// 执行一轮生成；若模型请求工具则执行后继续。返回 true 表示用户输入应恢复到输入框。
  Future<bool> _loop(int epoch, String convId, Map<String, dynamic> body, LocalToolExecutor? executor) async {
    var first = true;
    while (true) {
      final requestId = const Uuid().v4();
      _requestId = requestId;
      final calls = <ToolCall>[];
      Map<String, dynamic>? done;
      var accepted = false;
      try {
        await for (final e in _gateway.chat({...body, 'request_id': requestId})) {
          if (epoch != _epoch) return false;
          accepted = true;
          switch (e.name) {
            case 'start':
              if (_stopped) unawaited(stop()); // 点停止时请求可能还没送达
            case 'delta':
              state = state.copyWith(streamText: state.streamText + (e.data['text'] as String));
            case 'tool_call':
              calls.add(ToolCall.fromJson(e.data));
            case 'done':
              done = e.data;
            case 'error':
              _notify(e.data['message'] as String? ?? '未知错误');
              return first && e.data['rolled_back'] == true;
          }
        }
      } on GatewayException catch (e) {
        if (first) rethrow;
        if (epoch == _epoch) _notify(e.message); // 原始提问已保存，不需要恢复输入
        return false;
      } on http.ClientException {
        // 请求还没被接受时按普通失败处理；已接受则服务端会继续生成
        if (!accepted && first) rethrow;
      } finally {
        _requestId = null;
      }
      if (epoch != _epoch) return false;
      if (done == null) {
        await _waitForServer(epoch, convId);
        return false;
      }
      final reason = done['stop_reason'];
      if (reason == 'max_tokens') _notify('回复达到长度上限，已截断');
      if (reason == 'content_filter') _notify('内容被模型服务的安全策略拦截');
      if (reason != 'tool_use' || executor == null || _stopped) {
        return first && done['rolled_back'] == true;
      }

      // 必须等 done 之后再执行：此时工具调用已落库，会话锁也已释放
      await _reload(convId);
      if (epoch != _epoch) return false;
      state = state.copyWith(streamText: '');
      final results = <ToolResult>[];
      for (final call in calls) {
        final r = await _execute(epoch, executor, call);
        if (epoch != _epoch || _stopped) return false;
        results.add(r);
      }
      first = false;
      body = {
        'conversation_id': convId,
        'model': body['model'],
        'tools': LocalToolExecutor.toolNames,
        'tool_results': [for (final r in results) r.toJson()],
      };
    }
  }

  Future<ToolResult> _execute(int epoch, LocalToolExecutor executor, ToolCall call) async {
    ToolResult result(String content, {bool error = false}) =>
        ToolResult(toolCallId: call.id, name: call.name, content: content, isError: error);
    if (call.name == 'write_local_file') {
      final c = ToolConfirmation(call);
      state = state.copyWith(confirmation: c);
      final ok = await c.result;
      if (epoch != _epoch) return result('已取消', error: true);
      state = state.copyWith(confirmation: null);
      if (!ok) return result('用户拒绝了写入', error: true);
    }
    try {
      return result(await executor.execute(call.name, call.arguments));
    } catch (e) {
      return result('$e', error: true);
    }
  }

  /// 连接中断但服务端仍在生成：轮询直到结束，再由调用方重新加载消息。
  Future<void> _waitForServer(int epoch, String convId) async {
    _notify('连接中断，正在等待服务端完成…');
    for (var i = 0; i < 200; i++) {
      await Future<void>.delayed(const Duration(seconds: 3));
      if (epoch != _epoch || _stopped) return;
      try {
        if (!await _db.isGenerating(convId)) return;
      } catch (_) {
        // 网络尚未恢复，继续等待
      }
    }
    if (epoch == _epoch) _notify('等待超时，请稍后重新打开该会话');
  }

  Future<void> stop() async {
    _stopped = true;
    state.confirmation?.answer(false);
    final id = _requestId;
    if (id == null) return;
    try {
      await _gateway.cancel(id);
    } on GatewayException catch (e) {
      if (e.code != 'not_running') _notify(e.message);
    } catch (e) {
      _notify('停止失败：$e');
    }
  }
}
