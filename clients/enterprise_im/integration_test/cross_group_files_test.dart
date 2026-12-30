// One real account/device per installed OS process. Runtime credentials are
// injected into this disposable application's private Documents, never assets.
import 'dart:convert';

import 'package:enterprise_im/platform/native_storage.dart';
import 'package:cryptography/cryptography.dart';
import 'package:enterprise_im/core/protocol/client_id.dart';
import 'package:enterprise_im/features/groups/group_controller.dart';
import 'package:enterprise_im/features/devices/device_controller.dart';
import 'package:enterprise_im/features/files/file_download.dart';
import 'package:enterprise_im/platform/file_picker.dart';

import 'dart:io';

import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:integration_test/integration_test.dart';
import 'package:path_provider/path_provider.dart';
import 'package:enterprise_im/core/auth/account_reference.dart';
import 'package:enterprise_im/core/auth/client_session.dart';
import 'package:enterprise_im/core/auth/native_auth.dart';
import 'package:enterprise_im/core/auth/session_store.dart';
import 'package:enterprise_im/core/protocol/api_client.dart';
import 'package:enterprise_im/core/protocol/seq.dart';
import 'package:enterprise_im/core/protocol/models.dart';
import 'package:enterprise_im/core/storage/secure_vault.dart';
import 'package:enterprise_im/core/sync/client_context.dart';
import 'package:enterprise_im/features/memberships/membership_controller.dart';
import 'package:enterprise_im/features/conversations/conversation_list.dart';
import 'package:enterprise_im/features/conversations/conversation_view.dart';
import 'package:enterprise_im/platform/mobile_activity.dart';
import 'package:enterprise_im/ui/message_page.dart';

import 'owned_backend_fixture.dart';
import 'files_and_devices_test.dart' show FixtureTrust, NoInteractiveBrowser;

void main() {
  IntegrationTestWidgetsFlutterBinding.ensureInitialized();
  testWidgets('independent native group files device actor', (tester) async {
    expect(Platform.isAndroid || Platform.isIOS, isTrue);
    final documents = (await tester.runAsync(
      getApplicationDocumentsDirectory,
    ))!;
    final input = File('${documents.path}/cross-input.json');
    final command = File('${documents.path}/cross-command.json');
    final state = File('${documents.path}/cross-state.json');
    Future<void> pause() async {
      await tester.runAsync(
        () => Future<void>.delayed(const Duration(milliseconds: 60)),
      );
      await tester.pump(const Duration(milliseconds: 80));
      expect(tester.takeException(), isNull);
    }

    final configDeadline = Stopwatch()..start();
    while (!(await tester.runAsync(input.exists))!) {
      if (configDeadline.elapsed > const Duration(seconds: 120))
        throw StateError('owned bootstrap missing');
      await pause();
    }
    final config = jsonDecode(
      (await tester.runAsync(input.readAsString))!,
    ) as Map<String, dynamic>;
    expect(config['platform'], Platform.operatingSystem);
    final trust = ownedBackendTrust(config, host: false);
    await HttpOverrides.runWithHttpOverrides(() async {
      final origin = Uri.parse(config['origin'] as String);
      final role = config['role'] as String, nonce = config['nonce'] as String;
      final vault = OsSecureVault(), adapter = mobileActivityAdapter();
      ClientSession? owner;
      MembershipController? membership;
      ApiClient? api;
      ConversationView? view;
      ConversationSummary? summary;
      ClientContext? context;
      Directory? storage;
      String? device;
      String? group;
      String? fileId;
      String? lastProof;
      FileDownload? downloads;
      var last = 0;
      final recovery = File('${documents.path}/cross-recovery.json');
      final restarting = config['restart'] == true;
      String? privatePath;
      Future<bool> cachePresent() async {
        if (privatePath == null || !await Directory(privatePath!).exists())
          return false;
        return Directory(privatePath!)
            .list(recursive: true)
            .any((p) => p is File && p.path.endsWith('/content'));
      }

      var mounted = false;
      var cleaned = false;
      final details = <String, Object?>{};
      Future<void> until(bool Function() fn, String name) async {
        final watch = Stopwatch()..start();
        while (!fn()) {
          if (watch.elapsed > const Duration(seconds: 80))
            throw StateError('actor condition: $name');
          await pause();
        }
      }

      Future<void> snapshot(String status) async {
        if (owner?.current != null)
          details['cursor'] = (await tester.runAsync(
            () => owner!.current!.store.committedCursor(
              group ?? config['conversation'] as String,
            ),
          ))?.toString();
        if (view != null) {
          details['view_failure_code'] = view!.failure?.code;
          details['view_failure_status'] = view!.failure?.status;
          details['view_context_active'] = view!.context != null;
          details['redacted_seqs'] = view!.messages
              .where((m) => m.redacted)
              .map((m) => m.seq.toString())
              .toList();
          details['seqs'] = view!.messages
              .map((m) => m.seq.toString())
              .toList();
          details['read_seqs'] = view!.receipts.locallyReadSeqs
              .map((s) => s.toString())
              .toList();
          details['summaries'] = {
            for (final entry in view!.summaries.entries)
              entry.key.toString(): entry.value.status,
          };
        }
        final output = {
          'role': role,
          'platform': Platform.operatingSystem,
          'nonce': nonce,
          'pid': pid,
          'user': config['user'],
          'device_id': device,
          'id': last,
          'status': status,
          'details': details,
          'cleanup': cleaned,
        };
        await tester.runAsync(() async {
          final temp = File('${state.path}.new');
          await temp.writeAsString(jsonEncode(output), flush: true);
          await temp.rename(state.path);
        });
      }

      Future<void> openView() async {
        if (view != null) return;
        await tester.runAsync(() async {
          final list = ConversationList(membership!);
          expect(group, isNotNull);
          final page = await list.load('group');
          list.close();
          summary = page.items.singleWhere((c) => c.id == group);
          final ready = membership!.current!;
          context = ClientContext(
            session: ready.client.session,
            actingMembershipId: ready.membership.id,
            device: ready.device,
            generation: ready.client.store.generation,
            conversationId: summary!.id,
          );
          view = ConversationView(membership!, adapter.activity);
          await view!.select(context!, summary!);
        });
        await until(() => view!.canSend, 'conversation admitted');
      }

      Future<void> mount() async {
        await openView();
        if (mounted) return;
        await tester.pumpWidget(
          MaterialApp(
            home: Scaffold(
              body: MessagePage(
                view: view!,
                conversation: summary!,
                onBack: () {},
                // Live frames execute outside the surrounding test zone.
                // Keep the actual UI-owned transport bound to this fixture CA.
                createDownloads: () => HttpOverrides.runWithHttpOverrides(
                  () => downloads = FileDownload(
                    membership!,
                    privateRoot: Directory(privatePath!),
                  ),
                  FixtureTrust(trust),
                ),
              ),
            ),
          ),
        );
        mounted = true;
        await until(
          () => find
              .byKey(const ValueKey('message-editor'))
              .evaluate()
              .isNotEmpty,
          'editor visible',
        );
      }

      Future<void> cleanup() async {
        if (view != null) await tester.runAsync(view!.close);
        if (downloads != null) await tester.runAsync(downloads!.close);
        await tester.pumpWidget(const SizedBox.shrink());
        membership?.close();
        if (owner != null) await tester.runAsync(owner!.logout);
        final ns = await accountNamespace(
          origin,
          config['tenant'] as String,
          config['user'] as String,
        );
        for (final key in ['session', 'key', 'refresh', 'device']) {
          expect(await tester.runAsync(() => vault.read(ns, key)), isNull);
        }
        expect(
          await tester.runAsync(
            () => vault.read(bootstrapNamespace, 'account'),
          ),
          isNull,
        );
        api?.close();
        adapter.dispose();
        if (storage != null) {
          await tester.runAsync(() => storage!.delete(recursive: true));
          expect(await tester.runAsync(storage!.exists), isFalse);
        }
        await tester.runAsync(() async {
          if (await input.exists()) await input.delete();
          if (await command.exists()) await command.delete();
          if (await recovery.exists()) await recovery.delete();
        });
        cleaned = true;
      }

      try {
        expect(
          await tester.runAsync(
            () => vault.read(bootstrapNamespace, 'account'),
          ),
          restarting ? isNotNull : isNull,
        );
        await tester.pumpWidget(
          MaterialApp(home: Scaffold(body: Text('独立进程 $role'))),
        );
        await until(
          () => adapter.activity.foreground && adapter.activity.focused,
          'actual native active scene',
        );
        await tester.runAsync(() async {
          if (restarting) {
            expect(config.containsKey('refresh'), isFalse);
            final saved = jsonDecode(
              await recovery.readAsString(),
            ) as Map<String, dynamic>;
            expect(saved['nonce'], nonce);
            final root = await nativeStorageRoot();
            final name = saved['storage'] as String;
            expect(
              RegExp(r'^im-native-backend-[a-zA-Z0-9]+$').hasMatch(name),
              isTrue,
            );
            storage = Directory('${root.path}/$name');
            expect(
              await FileSystemEntity.type(storage!.path, followLinks: false),
              FileSystemEntityType.directory,
            );
            group = saved['group'] as String;
            device = saved['device'] as String;
          } else {
            storage = await createOwnedNativeStorage(host: false);
          }
          final ns = await accountNamespace(
            origin,
            config['tenant'] as String,
            config['user'] as String,
          );
          privatePath = '${storage!.path}/$ns.attachments';
          api = ApiClient(origin, HttpApiTransport());
          final auth = NativeAuth(
            api!,
            callbackFactory: (_, __) => throw StateError('owned refresh only'),
            browser: NoInteractiveBrowser(),
          );
          final store = SessionStore(vault, directory: storage!);
          owner = ClientSession(
            auth,
            store,
            platform: Platform.operatingSystem,
          );
          final account = AccountReference(
            origin: origin,
            tenantId: config['tenant'] as String,
            userId: config['user'] as String,
          );
          if (!restarting) {
            final seed = await auth.restore(
              account,
              Platform.operatingSystem,
              config['refresh'] as String,
            );
            await store.open(seed);
            await store.saveCredentials(
              seed,
              refreshToken: auth.refreshCredential,
            );
            await store.close();
            await auth.cancel();
          }
          if (!restarting) {
            await owner!.restore(account);
            membership = MembershipController(owner!);
            await membership!.load();
            await membership!.select(config['membership'] as String);
            device = membership!.current!.device.deviceId;
          } else {
            expect(await vault.read(ns, 'session'), isNotNull);
            expect(await owner!.accounts.load(), isNotNull);
            expect(owner!.current, isNull);
            details.addAll({
              'preauth_hidden': true,
              'vault_reused': true,
              'storage': storage!.uri.pathSegments
                  .where((s) => s.isNotEmpty)
                  .last,
              'cached_before_restore': await cachePresent(),
            });
          }
        });
        await snapshot('ok');
        final lifetime = Stopwatch()..start();
        while (lifetime.elapsed < const Duration(minutes: 15)) {
          if (!(await tester.runAsync(command.exists))!) {
            await pause();
            continue;
          }
          final cmd = jsonDecode(
            (await tester.runAsync(command.readAsString))!,
          ) as Map<String, dynamic>;
          if (cmd['id'] == last) {
            await pause();
            continue;
          }
          expect(cmd['id'], last + 1);
          last = cmd['id'] as int;
          details.clear();
          switch (cmd['action']) {
            case 'restore':
              expect(restarting, isTrue);
              expect(owner!.current, isNull);
              final savedDevice = device;
              await tester.runAsync(() async {
                final account = await owner!.accounts.load();
                expect(account, isNotNull);
                await owner!.restore(account!);
                expect(await cachePresent(), isFalse);
                final cursor = await owner!.current!.store.committedCursor(
                  group!,
                );
                expect(cursor?.toString(), '3');
                details['restored_cursor'] = cursor?.toString();
                membership = MembershipController(owner!);
                await membership!.load();
                await membership!.select(config['membership'] as String);
                device = membership!.current!.device.deviceId;
                expect(device, savedDevice);
                details.addAll({
                  'cache_erased': true,
                  'vault_reused': true,
                  'storage': storage!.uri.pathSegments
                      .where((s) => s.isNotEmpty)
                      .last,
                });
              });
              expect(membership!.current, isNotNull);
              expect(device, savedDevice);
            case 'prepare_restart':
              expect(await tester.runAsync(cachePresent), isTrue);
              details.addAll({
                'storage': storage!.uri.pathSegments
                    .where((s) => s.isNotEmpty)
                    .last,
                'cached_before_stop': true,
              });
            case 'file_denied':
              final rejected = await tester.runAsync(() async {
                final current = membership!.current!;
                try {
                  await api!.json(
                    'GET',
                    '/api/v1/files/${cmd['file_id']}/content',
                    bearer: current.client.session.accessToken,
                    actingMembershipId: current.membership.id,
                    device: current.device,
                  );
                  return null;
                } on ApiFailure catch (e) {
                  return {'status': e.status, 'code': e.code};
                }
              });
              expect(rejected, {'status': 404, 'code': 'not_found'});
              expect(await tester.runAsync(cachePresent), isFalse);
              details['file_denial'] = rejected;
            case 'reject_body_extension':
              final denied = await tester.runAsync(() async {
                final current = membership!.current!;
                final before = await api!.json(
                  'GET',
                  '/api/v1/admin/retention-policy',
                  bearer: current.client.session.accessToken,
                  actingMembershipId: current.membership.id,
                );
                try {
                  await api!.json(
                    'PUT',
                    '/api/v1/admin/retention-policy',
                    bearer: current.client.session.accessToken,
                    actingMembershipId: current.membership.id,
                    body: {
                      'message_body_days': 30,
                      'expected_version': before['version'],
                      'approval_reference': 'CAB-NATIVE-REJECT-RESURRECTION',
                    },
                  );
                  return null;
                } on ApiFailure catch (e) {
                  return {'status': e.status, 'code': e.code};
                }
              });
              expect(denied, {'status': 409, 'code': 'conflict'});
              details['body_extension_denial'] = denied;
            case 'policy':
              await tester.runAsync(() async {
                final current = membership!.current!;
                final message = await api!.json(
                  'GET',
                  '/api/v1/admin/retention-policy',
                  bearer: current.client.session.accessToken,
                  actingMembershipId: current.membership.id,
                );
                final file = await api!.json(
                  'GET',
                  '/api/v1/admin/file-retention-policy',
                  bearer: current.client.session.accessToken,
                  actingMembershipId: current.membership.id,
                );
                final m = cmd['file_only'] == true
                    ? message
                    : await api!.json(
                        'PUT',
                        '/api/v1/admin/retention-policy',
                        bearer: current.client.session.accessToken,
                        actingMembershipId: current.membership.id,
                        body: {
                          'message_body_days':
                              cmd['message_days'] ?? cmd['days'],
                          'expected_version': message['version'],
                          'approval_reference':
                              'CAB-NATIVE-RETENTION-${cmd['version']}',
                        },
                      );
                final f = await api!.json(
                  'PUT',
                  '/api/v1/admin/file-retention-policy',
                  bearer: current.client.session.accessToken,
                  actingMembershipId: current.membership.id,
                  body: {
                    'file_retention_days': '${cmd['days']}',
                    'expected_version': file['version'],
                    'cleanup_enabled': false,
                    'approval_reference':
                        'CAB-NATIVE-RETENTION-${cmd['version']}',
                  },
                );
                details.addAll({
                  'message_days': m['message_body_days'],
                  'file_days': f['file_retention_days'],
                  'message_version': m['version'],
                  'file_version': f['version'],
                  'cleanup_enabled': f['cleanup_enabled'],
                  'existing_files':
                      f['current_policy_applies_to_existing_files'],
                });
              });
              expect(
                details['message_version'],
                cmd['message_version'] ?? cmd['version'],
              );
            case 'retention_view':
              await mount();
              final hidden = cmd['hidden'] == true;
              await tester.runAsync(() => view!.coordinator.start(context!));
              bool authorizedRows() => ['1', '2', '3'].every(
                (n) => view!.messages.any(
                  (m) => m.seq == Seq.parse(n) && m.redacted == hidden,
                ),
              );
              // A queued read from the earlier body grant can receive404 after
              // shortening. Production correctly stops that view and clears it.
              await until(
                () =>
                    authorizedRows() ||
                    (view!.context == null && view!.failure?.status == 404),
                'current rows or fail-closed old read',
              );
              if (view!.context == null) {
                expect(view!.failure?.status, 404);
                expect(view!.messages, isEmpty);
                final erased = Stopwatch()..start();
                while ((await tester.runAsync(cachePresent))!) {
                  if (erased.elapsed > const Duration(seconds: 10))
                    throw StateError('stopped view artifact remains');
                  await pause();
                }
                details['old_view_withdrawal'] = 'terminal404';
                details['old_view_cache_erased'] = true;
                // Follow real back/reselect semantics with a new controller.
                await tester.pumpWidget(const SizedBox.shrink());
                await tester.runAsync(view!.close);
                if (downloads != null) await tester.runAsync(downloads!.close);
                view = null;
                downloads = null;
                mounted = false;
                summary = null;
                context = null;
                await mount();
                await until(authorizedRows, 'fresh view current policy');
              } else {
                details['old_view_withdrawal'] = 'fresh_policy_rows';
              }
              if (hidden) {
                await until(
                  () =>
                      find.textContaining('独立群消息一').evaluate().isEmpty &&
                      find.textContaining('跨组织群回复二').evaluate().isEmpty &&
                      find.textContaining('跨端附件校验').evaluate().isEmpty,
                  'retention UI body withheld',
                );
                final wait = Stopwatch()..start();
                while ((await tester.runAsync(cachePresent))!) {
                  if (wait.elapsed > const Duration(seconds: 10))
                    throw StateError('retention artifact remains');
                  await pause();
                }
              }
              expect(view!.context, isNotNull);
              expect(view!.canSend, isTrue);
              details.addAll({
                'hidden': hidden,
                'cache_absent': !(await tester.runAsync(cachePresent))!,
              });
            case 'create_group':
              final groups = GroupController(membership!);
              final result = await tester.runAsync(
                () => groups.create('跨组织独立进程群', [
                  cmd['bob_membership'] as String,
                ]),
              );
              groups.close();
              expect(result!.conversationId, isNotNull);
              group = result.conversationId;
              details['group_id'] = group;
            case 'select_group':
              group = cmd['group_id'] as String;
              await tester.runAsync(
                () => recovery.writeAsString(
                  jsonEncode({
                    'storage': storage!.uri.pathSegments
                        .where((s) => s.isNotEmpty)
                        .last,
                    'group': group,
                    'device': device,
                    'nonce': nonce,
                  }),
                  flush: true,
                ),
              );
              await openView();
              final groups = GroupController(membership!);
              final access = await tester.runAsync(
                () => groups.membership(group!),
              );
              expect(access!.role, role == 'alice' ? 'owner' : 'member');
              details['group_id'] = group;
              details['group_role'] = access.role;
              if (role == 'alice') {
                final roster = await tester.runAsync(
                  () => groups.roster(group!),
                );
                expect(roster!.members.length, 2);
                final organizations = roster.members
                    .map((m) => m.organization)
                    .toSet();
                expect(organizations.length, 2);
                details['organizations'] = organizations.toList();
              } else {
                final denial = await tester.runAsync(() async {
                  try {
                    await groups.roster(group!);
                    return null;
                  } on ApiFailure catch (e) {
                    return e;
                  }
                });
                expect(denial?.status, 403);
                expect(denial?.code, 'group_permission_denied');
                details['roster_denial'] = {
                  'status': denial!.status,
                  'code': denial.code,
                };
              }
              groups.close();
              expect(view!.receipts.locallyReadSeqs, isEmpty);
            case 'combined_send':
              await mount();
              await until(() => view!.canSend, 'initial group send');
              await tester.enterText(
                find.byKey(const ValueKey('message-editor')),
                '独立群消息一',
              );
              await tester.pump();
              await tester.tap(find.widgetWithText(FilledButton, '发送'));
              await until(
                () =>
                    !view!.sending &&
                    view!.pending.length == 1 &&
                    view!.failure != null,
                'committed group ACK lost',
              );
              expect(view!.failure!.code, 'unavailable');
              expect(view!.sender.lastACK, isNull);
              final original = view!.pending.single.clientMsgId;
              final pending = await tester.runAsync(
                () => owner!.current!.store.pendingSends(),
              );
              expect(pending!.single.clientMsgId, original);
              await tester.tap(find.text('重试原消息'));
              await until(
                () =>
                    !view!.sending &&
                    view!.pending.isEmpty &&
                    view!.sender.lastACK?.seq == Seq.parse('1'),
                'group retry ACK',
              );
              final ack = view!.sender.lastACK!;
              expect(ack.duplicate, isTrue);
              final saved = await tester.runAsync(
                () => owner!.current!.store.sendConfirmation(original),
              );
              expect(saved!.ack.messageId, ack.messageId);
              expect(saved.ack.duplicate, isTrue);
              details.addAll({
                'pending_id': original,
                'message_id': ack.messageId,
                'duplicate': true,
                'pending_after': view!.pending.length,
                'confirmation_saved': true,
              });
            case 'combined_offline':
              final failure = await tester.runAsync(() async {
                try {
                  await api!.json(
                    'GET',
                    '/api/v1/conversations/$group/sync?after_seq=2&limit=100',
                    timeout: const Duration(seconds: 5),
                    bearer: context!.session.accessToken,
                    actingMembershipId: context!.actingMembershipId,
                    device: context!.device,
                  );
                  return null;
                } on ApiFailure catch (e) {
                  return e;
                }
              });
              expect(['unavailable', 'timeout'], contains(failure!.code));
              expect(failure.status, isNull);
              details['offline_error'] = failure.code;
            case 'combined_revoke':
              await until(
                () =>
                    view!.failure?.status == 401 &&
                    view!.failure?.code == 'invalid_device' &&
                    view!.context == null &&
                    !view!.channel.connected,
                'combined invalid device',
              );
              expect(view!.canSend, isFalse);
              expect(view!.messages, isEmpty);
              expect(view!.receipts.locallyReadSeqs, isEmpty);
              expect(
                await tester.runAsync(
                  () => owner!.current!.store.committedCursor(group!),
                ),
                isNull,
              );
              details['revoked_and_cleared'] = true;
            case 'combined_transfer':
              final groups = GroupController(membership!);
              final roster = await tester.runAsync(() => groups.roster(group!));
              final source = roster!.members.singleWhere(
                (m) => m.role == 'owner',
              );
              final target = roster.members.singleWhere(
                (m) => m.role == 'member',
              );
              await tester.runAsync(
                () => groups.transfer(
                  group!,
                  source.intervalId,
                  target.intervalId,
                ),
              );
              final access = await tester.runAsync(
                () => groups.membership(group!),
              );
              expect(access!.role, 'member');
              final denial = await tester.runAsync(() async {
                try {
                  await groups.roster(group!);
                  return null;
                } on ApiFailure catch (e) {
                  return e;
                }
              });
              expect(denial!.status, 403);
              expect(denial.code, 'group_permission_denied');
              details.addAll({
                'group_role': access.role,
                'roster_denied': denial.status,
              });
              groups.close();
            case 'combined_owner':
              final groups = GroupController(membership!);
              final access = await tester.runAsync(
                () => groups.membership(group!),
              );
              expect(access!.role, 'owner');
              final roster = await tester.runAsync(() => groups.roster(group!));
              expect(roster!.members.length, 2);
              details.addAll({
                'group_role': access.role,
                'roster_count': roster.members.length,
              });
              groups.close();
            case 'send':
              await mount();
              await until(() => view!.canSend, 'send admitted');
              await tester.enterText(
                find.byKey(const ValueKey('message-editor')),
                cmd['text'] as String,
              );
              await tester.pump();
              await tester.tap(find.widgetWithText(FilledButton, '发送'));
              await until(
                () =>
                    !view!.sending &&
                    view!.sender.lastACK?.seq ==
                        Seq.parse(cmd['seq'] as String) &&
                    view!.pending.isEmpty,
                'server ACK',
              );
              expect(view!.sender.lastACK!.duplicate, isFalse);
              details['ack'] = view!.sender.lastACK!.seq.toString();
            case 'read':
              await mount();
              final wanted = (cmd['seqs'] as List).cast<String>();
              await until(
                () => wanted.every(
                  (s) => view!.receipts.locallyReadSeqs.contains(Seq.parse(s)),
                ),
                'actual visible read ACK',
              );
            case 'summary':
              final seq = Seq.parse(cmd['seq'] as String);
              await until(
                () => view!.summaries[seq]?.status == cmd['status'],
                'sender receipt converged',
              );
              expect(mounted, isTrue);
              final receipt = view!.summaries[seq]!;
              expect(receipt.summaryAvailable, isTrue);
              expect(receipt.visibleRecipientCount, 1);
              expect(receipt.visibleDeliveredCount, 1);
              expect(receipt.visibleReadCount, 1);
              const label = '可见接收者：已送达 1/1 · 已读 1/1';
              await until(
                () =>
                    find
                        .descendant(
                          of: find.byKey(ValueKey('message-$seq')),
                          matching: find.text(label),
                        )
                        .evaluate()
                        .length ==
                    1,
                'exact group message visible read badge',
              );
              details['visible_read_seq'] = seq.toString();
              details['visible_read_label'] = label;
            case 'file_send':
              await mount();
              final bytes = utf8.encode(cmd['contents'] as String);
              await tester.runAsync(
                () => view!.files.reserveAndUpload(
                  context!,
                  SelectedFile(
                    name: '跨端附件.txt',
                    mediaType: 'text/plain',
                    size: bytes.length,
                    open: () => Stream.value(bytes),
                  ),
                ),
              );
              final scanned = Stopwatch()..start();
              while (view!.files.current?.state != 'ready') {
                if (scanned.elapsed > const Duration(seconds: 90))
                  throw StateError('real scanner deadline');
                await tester.runAsync(view!.files.poll);
                await pause();
              }
              fileId = view!.files.current!.id;
              await tester.runAsync(() => view!.bindFile('跨端附件校验'));
              await until(
                () =>
                    !view!.sending &&
                    view!.sender.lastACK?.seq == Seq.parse('3') &&
                    view!.pending.isEmpty,
                'file server ACK',
              );
              details['file_id'] = fileId;
              details['ack'] = view!.sender.lastACK!.seq.toString();
            case 'download':
              await mount();
              await until(
                () => view!.messages.any(
                  (m) => m.seq == Seq.parse('3') && m.messageType == 'file',
                ),
                'file card',
              );
              final message = view!.messages.singleWhere(
                (m) => m.seq == Seq.parse('3'),
              );
              fileId = message.attachment!['file_id'] as String;
              expect(
                view!.fileAuthorizationRemaining(message),
                greaterThan(const Duration(seconds: 120)),
              );
              final data = await tester.runAsync(() async {
                try {
                  await downloads!.downloadAuthorized(
                    context!,
                    message,
                    authorizationRemaining: () =>
                        view!.fileAuthorizationRemaining(message),
                  );
                  final files = await Directory(privatePath!)
                      .list(recursive: true)
                      .where((p) => p is File && p.path.endsWith('/content'))
                      .cast<File>()
                      .toList();
                  expect(files.length, 1);
                  return await files.single.readAsBytes();
                } catch (error, stack) {
                  details['download_failure_type'] = error.runtimeType
                      .toString();
                  details['download_failure_stack'] = stack.toString();
                  if (error is ApiFailure) {
                    details['download_failure_code'] = error.code;
                    details['download_failure_status'] = error.status;
                  }
                  rethrow;
                }
              });
              expect(data, utf8.encode(cmd['contents'] as String));
              final hash = await tester.runAsync(() => Sha256().hash(data!));
              details['sha256'] = hash!.bytes
                  .map((b) => b.toRadixString(16).padLeft(2, '0'))
                  .join();
              details['size'] = data!.length;
              details['device_id'] = device;
              details['file_id'] = fileId;
              final proofPage = await tester.runAsync(
                () => api!.json(
                  'GET',
                  '/api/v1/conversations/$group/sync?after_seq=0&limit=100',
                  bearer: context!.session.accessToken,
                  actingMembershipId: context!.actingMembershipId,
                  device: context!.device,
                ),
              );
              lastProof = proofPage!['sync_proof'] as String;
              details['cache_lease_remaining_ms'] = view!
                  .fileAuthorizationRemaining(message)
                  .inMilliseconds;
            case 'cache_present':
              final present = await tester.runAsync(
                () =>
                    Directory(privatePath!)
                        .list(recursive: true)
                        .any((p) => p is File && p.path.endsWith('/content')),
              );
              expect(present, isTrue);
              details['private_artifact_present'] = true;
            case 'revoke_other':
              final devices = DeviceController(owner!, memberships: membership);
              final result = await tester.runAsync(
                () => devices.revoke(cmd['device_id'] as String),
              );
              devices.close();
              expect(result!.stoppedOwnClient, isFalse);
              expect(view!.canSend, isTrue);
              details['revoked_device_id'] = cmd['device_id'];
            case 'terminal':
              // Let the actual production coordinator observe the remote revoke.
              await until(
                () =>
                    view!.failure?.status == 401 &&
                    view!.failure?.code == 'invalid_device' &&
                    view!.context == null &&
                    !view!.channel.connected,
                'remote invalid_device401',
              );
              expect(view!.canSend, isFalse);
              expect(view!.messages, isEmpty);
              expect(view!.receipts.locallyReadSeqs, isEmpty);
              final rejected = <String>[];
              await tester.runAsync(() async {
                final checks = <String, (String, String, Map<String, Object?>?)>{
                  'sync': (
                    'GET',
                    '/api/v1/conversations/$group/sync?after_seq=0&limit=100',
                    null,
                  ),
                  'delivered': (
                    'PUT',
                    '/api/v1/conversations/$group/delivered',
                    {'sync_proof': lastProof!},
                  ),
                  'read': (
                    'PUT',
                    '/api/v1/conversations/$group/read',
                    {
                      'seqs': ['1'],
                    },
                  ),
                  'messages': (
                    'POST',
                    '/api/v1/groups/$group/messages',
                    {
                      'client_msg_id': ClientMessageId.create(
                        membership!.current!.clock,
                      ),
                      'message_type': 'text',
                      'text': '撤销后禁止提交',
                    },
                  ),
                  'download': ('GET', '/api/v1/files/$fileId/content', null),
                  'renew': ('POST', '/api/v1/devices/$device/renew', null),
                };
                for (final entry in checks.entries) {
                  ApiFailure? denied;
                  try {
                    await api!.json(
                      entry.value.$1,
                      entry.value.$2,
                      body: entry.value.$3,
                      bearer: context!.session.accessToken,
                      actingMembershipId: context!.actingMembershipId,
                      device: context!.device,
                    );
                  } on ApiFailure catch (e) {
                    denied = e;
                  }
                  details['rejection_${entry.key}'] = {
                    'status': denied?.status,
                    'code': denied?.code,
                  };
                  expect(denied?.status, 401);
                  expect(denied?.code, 'invalid_device');
                  rejected.add(entry.key);
                }
                expect(
                  await owner!.current!.store.committedCursor(group!),
                  isNull,
                );
                expect(await owner!.current!.store.pendingReceipts(), isEmpty);
                expect(await owner!.current!.store.pendingSends(), isEmpty);
              });
              expect(rejected, [
                'sync',
                'delivered',
                'read',
                'messages',
                'download',
                'renew',
              ]);
              await until(
                () => find.textContaining('独立群消息一').evaluate().isEmpty,
                'UI body removed',
              );
              final erased = await tester.runAsync(() async {
                final dir = Directory(privatePath!);
                if (!await dir.exists()) return true;
                return !(await dir.list(recursive: true).any((p) => p is File));
              });
              expect(erased, isTrue);
              details.addAll({
                'rejected': rejected,
                'terminal': true,
                'private_artifacts_absent': erased,
                'received_cleared': true,
                'can_send': view!.canSend,
              });
            case 'terminal_stable':
              expect(view!.context, isNull);
              expect(view!.messages, isEmpty);
              expect(view!.canSend, isFalse);
              expect(
                await tester.runAsync(
                  () => owner!.current!.store.committedCursor(group!),
                ),
                isNull,
              );
              details['terminal_still_stopped'] = true;
            case 'received_read':
              await until(
                () =>
                    view!.messages.any(
                      (m) => m.seq == Seq.parse(cmd['seq'] as String),
                    ) &&
                    view!.receipts.locallyReadSeqs.contains(
                      Seq.parse(cmd['seq'] as String),
                    ),
                'other native process reply read',
              );
            case 'done':
              await cleanup();
              expect(owner!.current, isNull);
              details['logged_out_and_vault_empty'] = true;
              await snapshot('done');
              return;
            default:
              throw StateError('unknown owned command');
          }
          await snapshot('ok');
        }
        throw StateError('cross actor lifetime exceeded');
      } catch (error, stack) {
        details['failure_stack'] = stack.toString();
        details['failure_type'] = error.runtimeType.toString();
        try {
          await snapshot('failed');
        } catch (_) {}
        rethrow;
      } finally {
        if (!cleaned) await cleanup();
      }
    }, FixtureTrust(trust));
  }, timeout: const Timeout(Duration(minutes: 18)));
}
