import 'dart:async';

import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:enterprise_im/core/storage/encrypted_store.dart';
import 'package:enterprise_im/features/files/file_transfer.dart';
import 'package:enterprise_im/features/files/file_upload_panel.dart';
import 'auth_test.dart' as oidc;
import 'navigation_test.dart' as nav;
import 'message_send_test.dart' as sending;
import 'file_transfer_test.dart' as files;
import 'login_session_test.dart' show pumpUntil;

void main() {
  testWidgets(
    'attachment panel waits for ready and sends caption through original file workflow',
    (tester) async {
      var state = 'allocated';
      final owner = (await tester.runAsync(
        () => nav.owner(
          (r, _) async => oidc.response(
            r.uri.path.endsWith('/messages')
                ? sending.ack()
                : files.status(state),
          ),
        ),
      ))!;
      final (roles, ctx) = (await tester.runAsync(
        () => sending.admission(owner),
      ))!;
      final sender = (await tester.runAsync(
        () => sending.controller(roles, ctx),
      ))!;
      final transfer = FileTransfer(roles, sender, wire: files.UploadWire());
      addTearDown(() async {
        await tester.pumpWidget(const SizedBox());
        await tester.runAsync(transfer.close);
        roles.close();
        await tester.runAsync(owner.logout);
      });
      await tester.pumpWidget(
        MaterialApp(
          home: Scaffold(
            body: FileUploadPanel(
              transfer: transfer,
              context: ctx,
              enabled: true,
              pick: () async => files.selection(),
              bind: transfer.bindToMessage,
              onChanged: () async {},
            ),
          ),
        ),
      );
      await pumpUntil(
        tester,
        () => find.byType(LinearProgressIndicator).evaluate().isEmpty,
      );
      await tester.pumpAndSettle();
      await tester.tap(find.text('选择附件'));
      await pumpUntil(
        tester,
        () =>
            find.text('等待扫描').evaluate().isNotEmpty &&
            find.byType(LinearProgressIndicator).evaluate().isEmpty,
      );
      await tester.pumpAndSettle();
      expect(
        tester
            .widget<FilledButton>(find.widgetWithText(FilledButton, '发送附件'))
            .onPressed,
        isNull,
      );
      state = 'ready';
      await tester.tap(find.text('查询扫描状态'));
      await pumpUntil(
        tester,
        () => find.text('扫描通过，可发送').evaluate().isNotEmpty,
      );
      await tester.pumpAndSettle();
      await tester.enterText(find.byType(TextField), '附件说明');
      await tester.tap(find.text('发送附件'));
      await pumpUntil(tester, () => find.text('附件已发送').evaluate().isNotEmpty);
      expect(
        await tester.runAsync(() => owner.current!.store.pendingUpload()),
        isNull,
      );
    },
  );
  testWidgets(
    'picker result returned to a disposed panel continues through the transfer',
    (tester) async {
      var state = 'allocated';
      final owner = (await tester.runAsync(
        () => nav.owner(
          (r, _) async => oidc.response(
            r.uri.path.endsWith('/messages')
                ? sending.ack()
                : files.status(state),
          ),
        ),
      ))!;
      final (roles, ctx) = (await tester.runAsync(
        () => sending.admission(owner),
      ))!;
      final sender = (await tester.runAsync(
        () => sending.controller(roles, ctx),
      ))!;
      final wire = files.UploadWire();
      final transfer = FileTransfer(roles, sender, wire: wire);
      final unmount = Completer<void>();
      addTearDown(() async {
        await tester.pumpWidget(const SizedBox());
        await tester.runAsync(transfer.close);
        roles.close();
        await tester.runAsync(owner.logout);
      });
      Widget panel() => FileUploadPanel(
        transfer: transfer,
        context: ctx,
        enabled: true,
        pick: () async {
          // The chooser takes the app to the background; the test body swaps
          // the tree (disposing the panel) before the choice comes back.
          await unmount.future;
          return files.selection();
        },
        bind: transfer.bindToMessage,
        onChanged: () async {},
      );
      await tester.pumpWidget(
        MaterialApp(home: Scaffold(body: panel())),
      );
      await pumpUntil(
        tester,
        () => find.byType(LinearProgressIndicator).evaluate().isEmpty,
      );
      await tester.pumpAndSettle();
      await tester.tap(find.text('选择附件'));
      await tester.pumpWidget(const MaterialApp(home: Scaffold()));
      unmount.complete();
      await pumpUntil(tester, () => wire.uploads == 1);
      // The recreated panel observes the in-flight state without an error.
      await tester.pumpWidget(
        MaterialApp(home: Scaffold(body: panel())),
      );
      await pumpUntil(
        tester,
        () => find.text('等待扫描').evaluate().isNotEmpty,
      );
      // No pumpAndSettle here: the in-flight upload keeps the progress
      // animation running, so settle would time out. The assertions read the
      // frame pumpUntil just produced.
      expect(find.textContaining('未确认'), findsNothing);
      expect(
        await tester.runAsync(() => owner.current!.store.pendingUpload()),
        isNotNull,
      );
    },
  );
  testWidgets(
    'panel refresh hitting a closed store is contained and clears busy',
    (tester) async {
      var state = 'allocated';
      final owner = (await tester.runAsync(
        () => nav.owner(
          (r, _) async => oidc.response(
            r.uri.path.endsWith('/messages')
                ? sending.ack()
                : files.status(state),
          ),
        ),
      ))!;
      final (roles, ctx) = (await tester.runAsync(
        () => sending.admission(owner),
      ))!;
      final sender = (await tester.runAsync(
        () => sending.controller(roles, ctx),
      ))!;
      final transfer = FileTransfer(roles, sender, wire: files.UploadWire());
      addTearDown(() async {
        await tester.pumpWidget(const SizedBox());
        await tester.runAsync(transfer.close);
        roles.close();
        await tester.runAsync(owner.logout);
      });
      var refreshes = 0;
      await tester.pumpWidget(
        MaterialApp(
          home: Scaffold(
            body: FileUploadPanel(
              transfer: transfer,
              context: ctx,
              enabled: true,
              bind: transfer.bindToMessage,
              onChanged: () async {
                refreshes++;
                // H1: the conversation store closed during teardown and
                // reloadPending throws StoreFailure; the panel must contain
                // it instead of leaking an uncaught error.
                throw const StoreFailure();
              },
            ),
          ),
        ),
      );
      await pumpUntil(
        tester,
        () => find.byType(LinearProgressIndicator).evaluate().isEmpty,
      );
      await tester.pumpAndSettle();
      expect(refreshes, 1);
      expect(tester.takeException(), isNull);
      expect(
        tester
            .widget<TextButton>(find.widgetWithText(TextButton, '选择附件'))
            .onPressed,
        isNotNull,
      );
    },
  );
  testWidgets(
    'panel operation hitting a closed store surfaces a notice, not silence',
    (tester) async {
      var state = 'allocated';
      final owner = (await tester.runAsync(
        () => nav.owner(
          (r, _) async => oidc.response(
            r.uri.path.endsWith('/messages')
                ? sending.ack()
                : files.status(state),
          ),
        ),
      ))!;
      final (roles, ctx) = (await tester.runAsync(
        () => sending.admission(owner),
      ))!;
      final sender = (await tester.runAsync(
        () => sending.controller(roles, ctx),
      ))!;
      final transfer = FileTransfer(roles, sender, wire: files.UploadWire());
      addTearDown(() async {
        await tester.pumpWidget(const SizedBox());
        await tester.runAsync(transfer.close);
        roles.close();
        await tester.runAsync(owner.logout);
      });
      final diagnostics = <String>[];
      EncryptedStore.onDiagnostic = diagnostics.add;
      addTearDown(() => EncryptedStore.onDiagnostic = null);
      // The store closes the way a logout/teardown does it: before the
      // panel's restore run reaches the store. The containment in the
      // refresh callback must not extend here — the operation-level
      // StoreFailure has to surface to the user as a notice.
      await tester.runAsync(() => owner.current!.store.close());
      await tester.pumpWidget(
        MaterialApp(
          home: Scaffold(
            body: FileUploadPanel(
              transfer: transfer,
              context: ctx,
              enabled: true,
              bind: transfer.bindToMessage,
              onChanged: () async {},
            ),
          ),
        ),
      );
      await pumpUntil(
        tester,
        () => find.byType(LinearProgressIndicator).evaluate().isEmpty,
      );
      await tester.pumpAndSettle();
      expect(find.textContaining('未确认'), findsOneWidget);
      expect(tester.takeException(), isNull);
      expect(
        diagnostics.any(
          (m) => m.startsWith('request refused') && m.contains('state=closed'),
        ),
        isTrue,
      );
    },
  );
}
