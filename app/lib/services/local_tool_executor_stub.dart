/// Web 端不支持访问本地目录。
class LocalToolExecutor {
  LocalToolExecutor(this.root);
  final String root;

  static bool get isSupported => false;
  static const toolNames = <String>[];

  Future<String> execute(String name, Map<String, dynamic> args) => throw UnsupportedError('当前平台不支持本地工具');
}
