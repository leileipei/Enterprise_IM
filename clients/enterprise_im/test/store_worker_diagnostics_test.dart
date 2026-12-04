import 'dart:io';
import 'dart:isolate';
import 'package:flutter_test/flutter_test.dart';
import 'package:enterprise_im/core/storage/encrypted_store.dart';
import 'package:enterprise_im/core/storage/records.dart';
import 'package:enterprise_im/core/storage/storage_diagnostics.dart';

// Every non-close request fails with a detailed worker error reply.
Future<void> detailedErrorWorker(List<Object?> args) async {
  final commands = ReceivePort();
  (args[0]! as SendPort).send(commands.sendPort);
  await for (final raw in commands) {
    final request = raw as List<Object?>;
    final id = request[0]! as int;
    if (request[1] == 'close' || request[1] == 'erase') {
      (args[1]! as SendPort).send([id, true, null]);
      break;
    }
    (args[1]! as SendPort).send([id, false, 'StateError(conflict)']);
  }
  commands.close();
}

// Legacy wire format: error replies carry no detail at all.
Future<void> legacyNullDetailWorker(List<Object?> args) async {
  final commands = ReceivePort();
  (args[0]! as SendPort).send(commands.sendPort);
  await for (final raw in commands) {
    final request = raw as List<Object?>;
    final id = request[0]! as int;
    if (request[1] == 'close' || request[1] == 'erase') {
      (args[1]! as SendPort).send([id, true, null]);
      break;
    }
    (args[1]! as SendPort).send([id, false, null]);
  }
  commands.close();
}

// Reports a startup fatal and stays alive until killed: the startup message
// and an exit notification ride different ports, and an immediate exit would
// race the startup message in the main isolate.
Future<void> fatalStartupWorker(List<Object?> args) async {
  (args[0]! as SendPort).send(['fatal', 'SqliteException']);
  await Future<void>.delayed(const Duration(seconds: 30));
}

// Exits without replying once the first request arrives.
Future<void> exitOnFirstRequestWorker(List<Object?> args) async {
  final commands = ReceivePort();
  (args[0]! as SendPort).send(commands.sendPort);
  await commands.first;
  commands.close();
  Isolate.exit();
}

void main() {
  late List<String> diagnostics;
  setUp(() {
    diagnostics = <String>[];
    EncryptedStore.onDiagnostic = diagnostics.add;
  });
  tearDown(() {
    EncryptedStore.onDiagnostic = null;
  });

  test('sanitizeStoreError allows only the fixed StateError vocabulary', () {
    expect(sanitizeStoreError(StateError('conflict')), 'StateError(conflict)');
    expect(sanitizeStoreError(StateError('stale')), 'StateError(stale)');
    expect(
      sanitizeStoreError(StateError('gap or scope')),
      'StateError(gap or scope)',
    );
    final quoted = sanitizeStoreError(
      StateError('quoted "secret plaintext" fragment'),
    );
    expect(quoted, 'StateError');
    expect(quoted, isNot(contains('secret')));
    expect(
      sanitizeStoreError(Exception('token=abc123')),
      isNot(contains('token')),
    );
    expect(
      sanitizeStoreError(ArgumentError('bad')),
      isNot(contains('bad')),
    );
    expect(sanitizeStoreError(null), 'Null');
  });

  test(
    'worker error detail reaches diagnostics; StoreFailure semantics unchanged',
    () async {
      final root = await Directory.systemTemp.createTemp(
        'im-diag-test-',
      );
      addTearDown(() => root.delete(recursive: true));
      final store = await EncryptedStore.open(
        'b' * 64,
        List<int>.filled(32, 6),
        directory: root,
        generation: 1,
        workerEntryPoint: detailedErrorWorker,
      );
      addTearDown(store.close);
      await expectLater(
        store.pendingSends(),
        throwsA(isA<StoreFailure>()),
      );
      expect(diagnostics, hasLength(1));
      expect(diagnostics.single, contains('op=pending'));
      expect(diagnostics.single, contains('StateError(conflict)'));
    },
  );

  test('legacy null-detail error reply still fails closed and logs none', () async {
    final root = await Directory.systemTemp.createTemp('im-diag-test-');
    addTearDown(() => root.delete(recursive: true));
    final store = await EncryptedStore.open(
      'c' * 64,
      List<int>.filled(32, 7),
      directory: root,
      generation: 1,
      workerEntryPoint: legacyNullDetailWorker,
    );
    addTearDown(store.close);
    await expectLater(store.pendingSends(), throwsA(isA<StoreFailure>()));
    expect(diagnostics, hasLength(1));
    expect(diagnostics.single, contains('op=pending'));
    expect(diagnostics.single, contains('detail=none'));
  });

  test(
    'real worker conflict yields the sanitized StateError detail end to end',
    () async {
      final root = await Directory.systemTemp.createTemp('im-diag-test-');
      addTearDown(() => root.delete(recursive: true));
      final store = await EncryptedStore.open(
        'd' * 64,
        List<int>.filled(32, 8),
        directory: root,
        generation: 1,
      );
      addTearDown(store.closeAndErase);
      const deviceId = 'aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa';
      await store.putPendingDeviceRevocation(
        PendingDeviceRevocation(deviceId: deviceId, wasCurrent: false),
      );
      // The success path is silent.
      expect(diagnostics, isEmpty);
      await expectLater(
        store.putPendingDeviceRevocation(
          PendingDeviceRevocation(deviceId: deviceId, wasCurrent: true),
        ),
        throwsA(isA<StoreFailure>()),
      );
      expect(diagnostics, hasLength(1));
      expect(diagnostics.single, contains('op=put_device_revocation'));
      expect(diagnostics.single, contains('StateError(conflict)'));
    },
  );

  test('calls on a closed store are diagnosed as closed', () async {
    final root = await Directory.systemTemp.createTemp('im-diag-test-');
    addTearDown(() => root.delete(recursive: true));
    final store = await EncryptedStore.open(
      'e' * 64,
      List<int>.filled(32, 9),
      directory: root,
      generation: 1,
    );
    await store.close();
    diagnostics.clear();
    await expectLater(store.pendingSends(), throwsA(isA<StoreFailure>()));
    expect(diagnostics, hasLength(1));
    expect(diagnostics.single, contains('op=pending'));
    expect(diagnostics.single, contains('state=closed'));
  });

  test('worker exit is diagnosed with the dropped pending operations', () async {
    final root = await Directory.systemTemp.createTemp('im-diag-test-');
    addTearDown(() => root.delete(recursive: true));
    final store = await EncryptedStore.open(
      'f' * 64,
      List<int>.filled(32, 10),
      directory: root,
      generation: 1,
      workerEntryPoint: exitOnFirstRequestWorker,
    );
    await expectLater(
      store
          .pendingSends()
          .timeout(const Duration(seconds: 2)),
      throwsA(isA<StoreFailure>()),
    );
    expect(
      diagnostics.any(
        (message) =>
            message.contains('worker failure') && message.contains('pending'),
      ),
      isTrue,
    );
    await store.closeAndErase().timeout(const Duration(seconds: 2));
    expect(root.listSync(), isEmpty);
  });

  test('worker startup failure is diagnosed and releases the path', () async {
    final root = await Directory.systemTemp.createTemp('im-diag-test-');
    addTearDown(() => root.delete(recursive: true));
    await expectLater(
      EncryptedStore.open(
        'a' * 64,
        List<int>.filled(32, 5),
        directory: root,
        generation: 1,
        workerEntryPoint: fatalStartupWorker,
      ),
      throwsA(isA<StoreFailure>()),
    );
    expect(
      diagnostics.any(
        (message) =>
            message.contains('startup failed') &&
            message.contains('SqliteException'),
      ),
      isTrue,
    );
    final restarted = await EncryptedStore.open(
      'a' * 64,
      List<int>.filled(32, 7),
      directory: root,
      generation: 2,
    );
    await restarted.closeAndErase();
    expect(root.listSync(), isEmpty);
  });
}