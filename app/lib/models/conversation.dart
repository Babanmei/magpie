class Conversation {
  const Conversation({required this.id, required this.title, required this.model});

  factory Conversation.fromJson(Map<String, dynamic> j) =>
      Conversation(id: j['id'] as String, title: j['title'] as String, model: j['model'] as String);

  final String id;
  final String title;
  final String model;
}
