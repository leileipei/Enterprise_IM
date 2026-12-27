import 'dart:async';

import 'package:enterprise_im/core/protocol/api_client.dart';
import 'package:enterprise_im/core/protocol/models.dart';
import 'package:enterprise_im/core/sync/sync_engine.dart';
import 'package:enterprise_im/features/conversations/conversation_view.dart';
import 'package:enterprise_im/platform/app_activity.dart';
import 'package:flutter_test/flutter_test.dart';

import 'auth_test.dart' as oidc;
import 'message_send_test.dart' as sending;
import 'message_view_test.dart' show OfflineSocket, metadata, page;
import 'navigation_test.dart' as nav;
import 'sync_test.dart' as disk;

void main() {
  test(
    'a due retained body wins over later deadlines until withdrawn',
    () async {
      final (_, store) = await disk.storage();
      final first =
          (disk.syncPage()['messages'] as List).single as Map<String, Object?>;
      var elapsed = Duration.zero;
      final engine = SyncEngine(
        ApiClient(
          Uri.parse('https://im.example'),
          disk.ScriptedTransport(
            (r) => disk.response(
              r.method == 'GET'
                  ? {
                      ...disk.syncPage(),
                      'messages': [
                        {
                          ...first,
                          'cache_until': disk.server
                              .add(const Duration(seconds: 1))
                              .toIso8601String(),
                        },
                        {...first, 'seq': '2'},
                      ],
                      'next_after_seq': '2',
                    }
                  : disk.state(scanned: 2),
            ),
          ),
        ),
        store,
        now: () => elapsed,
      );
      addTearDown(engine.stop);
      final result = await engine.syncConversation(disk.context());
      elapsed = const Duration(seconds: 1);
      expect(result.messages.first.redacted, isTrue);
      expect(result.messages.last.redacted, isFalse);
      expect(result.nextRetainedExpiry((_) => true), Duration.zero);
      expect(
        result.nextRetainedExpiry((seq) => seq.toString() == '2'),
        const Duration(seconds: 299),
      );
      expect(result.nextRetainedExpiry((_) => false), isNull);
    },
  );

  test('expiry during a view update cannot lose the history replay', () async {
    final afters = <String>[];
    final owner = await nav.owner((request, _) async {
      if (request.uri.path.endsWith('/tickets')) {
        throw const ApiFailure('unavailable');
      }
      if (request.uri.path.endsWith('/sync')) {
        final after = request.uri.queryParameters['after_seq']!;
        afters.add(after);
        if (after == '1') return oidc.response(page(empty: true));
        return oidc.response(page(cacheSeconds: afters.length == 1 ? 1 : 300));
      }
      if (request.uri.path.endsWith('/delivered')) {
        return oidc.response(disk.state());
      }
      return metadata(request);
    });
    addTearDown(owner.logout);
    final (roles, context) = await sending.admission(owner);
    addTearDown(roles.close);
    final activity = AppActivity()
      ..update(foreground: true, focused: true, activeConversation: nav.dm);
    addTearDown(activity.dispose);

    // Cross the one-second deadline between two consecutive clock reads.
    var elapsed = Duration.zero;
    var crossing = false;
    final view = ConversationView(
      roles,
      activity,
      connector: OfflineSocket(),
      monotonicNow: () {
        final sample = elapsed;
        if (crossing) elapsed = const Duration(seconds: 1);
        return sample;
      },
    );
    addTearDown(view.close);
    await view.select(context, ConversationSummary.fromJson(nav.direct()));
    expect(view.messages.single.text, '真实授权正文');
    final restored = Completer<void>();
    var withdrawn = false;
    view.addListener(() {
      if (view.messages.isEmpty) return;
      final message = view.messages.single;
      if (message.redacted) withdrawn = true;
      if (withdrawn && !message.redacted && !restored.isCompleted) {
        restored.complete();
      }
    });
    elapsed = const Duration(microseconds: 999999);
    crossing = true;
    activity.update(
      foreground: true,
      focused: false,
      activeConversation: nav.dm,
    );
    expect(view.messages.single.redacted, isTrue);
    await restored.future.timeout(const Duration(seconds: 3));
    expect(afters, ['0', '1', '0']);
    expect(view.messages.single.text, '真实授权正文');
  });
}
