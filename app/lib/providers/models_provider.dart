import 'package:flutter_riverpod/flutter_riverpod.dart';

import '../models/ai_model.dart';
import 'auth_provider.dart';

final modelsProvider = FutureProvider<List<AiModel>>((ref) async {
  ref.watch(profileProvider);
  return ref.read(gatewayProvider).models();
});
