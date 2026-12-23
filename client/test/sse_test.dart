import 'dart:convert';

import 'package:flutter_test/flutter_test.dart';
import 'package:http/http.dart' as http;
import 'package:http/testing.dart';
import 'package:magpie/services/gateway_service.dart';
import 'package:magpie/services/sse.dart';

void main() {
  test('逐字节到达、含心跳与中文时仍能正确解析', () async {
    const raw = 'event: start\ndata: {"request_id":"r"}\n\n: ping\n\n'
        'event: delta\ndata: {"text":"你好\\n"}\n\nevent: done\ndata: {"stop_reason":"end_turn"}\n\n';
    final bytes = Stream.fromIterable([
      for (final b in utf8.encode(raw)) [b],
    ]);
    final events = await parseSse(bytes).toList();
    expect(events.map((e) => e.name), ['start', 'delta', 'done']);
    expect(events[1].data['text'], '你好\n');
  });

  test('网关错误转为可读异常，并携带 token', () async {
    String? auth;
    final g = GatewayService(
      baseUrl: 'http://gw',
      token: () async => 'jwt',
      client: MockClient((r) async {
        auth = r.headers['Authorization'];
        return http.Response.bytes(utf8.encode('{"code":"quota_exceeded","message":"本月额度已用完"}'), 429);
      }),
    );
    await expectLater(
      g.models(),
      throwsA(isA<GatewayException>()
          .having((e) => e.code, 'code', 'quota_exceeded')
          .having((e) => e.message, 'message', '本月额度已用完')),
    );
    expect(auth, 'Bearer jwt');
  });
}
