class Attachment {
  const Attachment({required this.path, required this.mimeType, required this.name, required this.kind});

  factory Attachment.fromJson(Map<String, dynamic> j) => Attachment(
        path: j['path'] as String,
        mimeType: j['mime_type'] as String,
        name: j['name'] as String? ?? '',
        kind: j['kind'] as String? ?? 'image',
      );

  final String path;
  final String mimeType;
  final String name;
  final String kind;

  Map<String, dynamic> toJson() => {'path': path, 'mime_type': mimeType, 'name': name, 'kind': kind};
}

class ToolCall {
  const ToolCall({required this.id, required this.name, required this.arguments});

  factory ToolCall.fromJson(Map<String, dynamic> j) => ToolCall(
        id: j['id'] as String,
        name: j['name'] as String,
        arguments: (j['arguments'] as Map?)?.cast<String, dynamic>() ?? const {},
      );

  final String id;
  final String name;
  final Map<String, dynamic> arguments;

  String get path => arguments['path']?.toString() ?? '';
}

class ToolResult {
  const ToolResult({required this.toolCallId, required this.name, required this.content, this.isError = false});

  factory ToolResult.fromJson(Map<String, dynamic> j) => ToolResult(
        toolCallId: j['tool_call_id'] as String,
        name: j['name'] as String? ?? '',
        content: j['content'] as String? ?? '',
        isError: j['is_error'] as bool? ?? false,
      );

  final String toolCallId;
  final String name;
  final String content;
  final bool isError;

  Map<String, dynamic> toJson() =>
      {'tool_call_id': toolCallId, 'name': name, 'content': content, 'is_error': isError};
}

class ChatMessage {
  const ChatMessage({
    required this.role,
    this.text = '',
    this.model,
    this.status = 'completed',
    this.attachments = const [],
    this.toolCalls = const [],
    this.toolResults = const [],
  });

  factory ChatMessage.fromJson(Map<String, dynamic> j) {
    List<T> list<T>(String key, T Function(Map<String, dynamic>) f) =>
        [for (final e in (j[key] as List? ?? const [])) f((e as Map).cast<String, dynamic>())];
    return ChatMessage(
      role: j['role'] as String,
      text: j['content_text'] as String? ?? '',
      model: j['model'] as String?,
      status: j['status'] as String? ?? 'completed',
      attachments: list('attachments', Attachment.fromJson),
      toolCalls: list('tool_calls', ToolCall.fromJson),
      toolResults: list('tool_results', ToolResult.fromJson),
    );
  }

  final String role;
  final String text;
  final String? model;
  final String status;
  final List<Attachment> attachments;
  final List<ToolCall> toolCalls;
  final List<ToolResult> toolResults;
}
