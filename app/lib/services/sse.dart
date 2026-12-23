import 'dart:convert';

class SseEvent {
  const SseEvent(this.name, this.data);
  final String name;
  final Map<String, dynamic> data;
}

/// 解析网关的统一 SSE 流。以空行为事件边界，忽略以冒号开头的心跳。
Stream<SseEvent> parseSse(Stream<List<int>> bytes) async* {
  var name = '';
  final data = StringBuffer();
  await for (final line in bytes.transform(utf8.decoder).transform(const LineSplitter())) {
    if (line.isEmpty) {
      if (data.isNotEmpty) {
        yield SseEvent(name, (jsonDecode(data.toString()) as Map).cast<String, dynamic>());
      }
      name = '';
      data.clear();
    } else if (line.startsWith('event:')) {
      name = line.substring(6).trim();
    } else if (line.startsWith('data:')) {
      if (data.isNotEmpty) data.write('\n');
      data.write(line.substring(5).trimLeft());
    }
  }
}
