import 'package:flutter/material.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:supabase_flutter/supabase_flutter.dart';

import 'config/env.dart';
import 'providers/auth_provider.dart';
import 'screens/chat_screen.dart';
import 'screens/login_screen.dart';

Future<void> main() async {
  WidgetsFlutterBinding.ensureInitialized();
  if (Env.isComplete) {
    await Supabase.initialize(url: Env.supabaseUrl, anonKey: Env.supabaseAnonKey);
  }
  runApp(const ProviderScope(child: MagpieApp()));
}

class MagpieApp extends StatelessWidget {
  const MagpieApp({super.key});

  @override
  Widget build(BuildContext context) {
    ThemeData theme(Brightness b) =>
        ThemeData(colorScheme: ColorScheme.fromSeed(seedColor: const Color(0xFF2F5D62), brightness: b));
    return MaterialApp(
      title: 'Magpie',
      theme: theme(Brightness.light),
      darkTheme: theme(Brightness.dark),
      home: Env.isComplete
          ? const _Gate()
          : const Message('缺少配置。请复制 env.example.json 为 env.json 并填写，然后使用 --dart-define-from-file=env.json 运行。'),
    );
  }
}

class _Gate extends ConsumerWidget {
  const _Gate();

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final db = ref.read(supabaseServiceProvider);
    final signOut = TextButton(onPressed: db.signOut, child: const Text('退出登录'));
    final retry = FilledButton(onPressed: () => ref.invalidate(profileProvider), child: const Text('刷新'));
    return ref.watch(profileProvider).when(
          loading: () => const Scaffold(body: Center(child: CircularProgressIndicator())),
          error: (e, _) => Message('加载账号信息失败：$e', actions: [retry, signOut]),
          data: (p) {
            if (p == null) return const LoginScreen();
            if (!p.isActive) return Message('${p.email} 尚未开通，请联系管理员。', actions: [retry, signOut]);
            return ChatScreen(key: ValueKey(p.id), profile: p);
          },
        );
  }
}

class Message extends StatelessWidget {
  const Message(this.text, {super.key, this.actions = const []});
  final String text;
  final List<Widget> actions;

  @override
  Widget build(BuildContext context) => Scaffold(
        body: Center(
          child: Padding(
            padding: const EdgeInsets.all(24),
            child: Column(mainAxisSize: MainAxisSize.min, children: [
              Text(text, textAlign: TextAlign.center),
              const SizedBox(height: 16),
              Wrap(spacing: 8, children: actions),
            ]),
          ),
        ),
      );
}
